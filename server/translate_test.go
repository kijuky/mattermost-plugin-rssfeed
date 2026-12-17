package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/mmcdole/gofeed"
)

func TestPrimaryLanguage(t *testing.T) {
	for _, test := range []struct {
		input string
		want  string
	}{
		{"en-us", "en"},
		{"EN", "en"},
		{" ja ", "ja"},
		{"", ""},
	} {
		if got := primaryLanguage(test.input); got != test.want {
			t.Errorf("primaryLanguage(%q) = %q, want %q", test.input, got, test.want)
		}
	}
}

func TestNeedsTranslation(t *testing.T) {
	for _, test := range []struct {
		feed   string
		target string
		want   bool
	}{
		{"en", "ja", true},
		{"en-us", "ja", true},
		{"ja", "ja", false},
		{"ja-JP", "ja", false},
		// 言語を書いていないフィードは常に訳し、言語の判定はサービスに任せる
		{"", "ja", true},
	} {
		if got := needsTranslation(test.feed, test.target); got != test.want {
			t.Errorf("needsTranslation(%q, %q) = %t, want %t", test.feed, test.target, got, test.want)
		}
	}
}

// translateServer は LibreTranslate と同じように答え、受け取った要求を残す。
func translateServer(t *testing.T, status int) (*httptest.Server, *translateRequest) {
	t.Helper()
	var received translateRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/translate" {
			t.Errorf("got %s %s, want POST /translate", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("failed to decode the request: %s", err)
		}
		w.WriteHeader(status)
		if status == http.StatusOK {
			json.NewEncoder(w).Encode(translateResponse{TranslatedText: " translated"})
		}
	}))
	t.Cleanup(server.Close)
	return server, &received
}

func TestTranslate(t *testing.T) {
	server, received := translateServer(t, http.StatusOK)

	got, err := translate(context.Background(), server.URL+"/translate", "secret", "en", "ja", "text", "hello")
	if err != nil {
		t.Fatalf("translate failed: %s", err)
	}
	if got.text != " translated" {
		t.Errorf("got %q, want %q", got.text, " translated")
	}

	want := translateRequest{Q: "hello", Source: "en", Target: "ja", Format: "text", APIKey: "secret"}
	if *received != want {
		t.Errorf("server received %+v, want %+v", *received, want)
	}
}

func TestTranslateError(t *testing.T) {
	server, _ := translateServer(t, http.StatusInternalServerError)

	if _, err := translate(context.Background(), server.URL+"/translate", "", "en", "ja", "text", "hello"); err == nil {
		t.Error("translate succeeded, want an error on a failed response")
	}
}

func TestTranslateDetectedLanguage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(translateResponse{
			TranslatedText:   "訳",
			DetectedLanguage: &detectedLanguage{Language: "en", Confidence: 100},
		})
	}))
	t.Cleanup(server.Close)

	got, err := translate(context.Background(), server.URL, "", "auto", "ja", "text", "hello")
	if err != nil {
		t.Fatalf("translate failed: %s", err)
	}
	if got.language != "en" {
		t.Errorf("got the detected language %q, want %q", got.language, "en")
	}
}

// echoServer は受け取った文に印を付けて訳文として返し、受け取った要求を順に残す。source が
// "auto" の要求には、detected を判定した言語として返す。status が 200 でなければ、本文
// （format が "html"）の要求にだけ status を返す。
func echoServer(t *testing.T, detected string, status int) (*httptest.Server, *[]translateRequest) {
	t.Helper()
	var received []translateRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request translateRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("failed to decode the request: %s", err)
		}
		received = append(received, request)
		if request.Format == "html" && status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		response := translateResponse{TranslatedText: "translated: " + request.Q}
		if request.Source == "auto" {
			response.DetectedLanguage = &detectedLanguage{Language: detected, Confidence: 100}
		}
		json.NewEncoder(w).Encode(response)
	}))
	t.Cleanup(server.Close)
	return server, &received
}

// sources は要求の原文（q）と言語（source）を並べる。
func sources(requests []translateRequest) []string {
	got := []string{}
	for _, request := range requests {
		got = append(got, request.Q+"/"+request.Source)
	}
	return got
}

func TestTranslateItem(t *testing.T) {
	for _, test := range []struct {
		name         string
		feedLanguage string
		detected     string
		status       int
		title, body  string
		wantTitle    string
		wantBody     string
		wantRequests []string
	}{
		{
			name:         "言語を書いた外国語のフィードは、その言語で両方を訳す",
			feedLanguage: "en-us", status: http.StatusOK,
			title: "Title", body: "<p>Text</p>",
			wantTitle: "translated: Title", wantBody: "translated: <p>Text</p>",
			wantRequests: []string{"<p>Text</p>/en", "Title/en"},
		},
		{
			name:     "言語の無いフィードは、本文で判定した言語でタイトルを訳す",
			detected: "en", status: http.StatusOK,
			title: "Title", body: "<p>Text</p>",
			wantTitle: "translated: Title", wantBody: "translated: <p>Text</p>",
			wantRequests: []string{"<p>Text</p>/auto", "Title/en"},
		},
		{
			// 漢字の多い短い見出しは、それだけでは英語と判定され、訳されて壊れる
			name:     "言語の無いフィードの本文が訳す先の言語なら、タイトルも本文も訳さない",
			detected: "ja", status: http.StatusOK,
			title: "羽田航空機衝突事故 運安委検証結果", body: "<p>運輸安全委員会が当時の状況を再現しました。</p>",
			wantTitle: "羽田航空機衝突事故 運安委検証結果", wantBody: "<p>運輸安全委員会が当時の状況を再現しました。</p>",
			wantRequests: []string{"<p>運輸安全委員会が当時の状況を再現しました。</p>/auto"},
		},
		{
			// 要約がタイトルの繰り返しの項目には、訳す本文が残らない
			name:     "本文が空なら、タイトルの言語はサービスが判定する",
			detected: "en", status: http.StatusOK,
			title: "Title", body: "",
			wantTitle: "translated: Title", wantBody: "",
			wantRequests: []string{"Title/auto"},
		},
		{
			name:     "本文を訳せなければ、本文は元のままにし、タイトルの言語はサービスが判定する",
			detected: "en", status: http.StatusInternalServerError,
			title: "Title", body: "<p>Text</p>",
			wantTitle: "translated: Title", wantBody: "<p>Text</p>",
			wantRequests: []string{"<p>Text</p>/auto", "Title/auto"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, received := echoServer(t, test.detected, test.status)
			p := &RSSFeedPlugin{}
			p.SetAPI(&fakeKV{})
			config := &configuration{TranslateEndpoint: server.URL, TranslateTarget: "ja"}
			feed := &gofeed.Feed{Language: test.feedLanguage}

			title, body := p.translateItem(context.Background(), config, feed, test.title, test.body)
			if title != test.wantTitle || body != test.wantBody {
				t.Errorf("got %q, %q; want %q, %q", title, body, test.wantTitle, test.wantBody)
			}
			if got := sources(*received); !slices.Equal(got, test.wantRequests) {
				t.Errorf("the service received %q, want %q", got, test.wantRequests)
			}
		})
	}
}
