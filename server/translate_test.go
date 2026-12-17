package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/mmcdole/gofeed/v2"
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
	for _, test := range []struct {
		confidence float64
		want       string
	}{
		{100, "en"},
		// 判定できないとき、LibreTranslate は en を confidence 0 で返す
		{0, ""},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(translateResponse{
				TranslatedText:   "訳",
				DetectedLanguage: &detectedLanguage{Language: "en", Confidence: test.confidence},
			})
		}))
		got, err := translate(context.Background(), server.URL, "", "auto", "ja", "text", "hello")
		server.Close()
		if err != nil {
			t.Fatalf("translate failed: %s", err)
		}
		if got.language != test.want {
			t.Errorf("confidence %v: got the detected language %q, want %q", test.confidence, got.language, test.want)
		}
	}
}

// echoServer は受け取った文に印を付けて訳文として返し、受け取った要求を順に残す。source が
// "auto" の要求には、本文（format が "html"）なら bodyLanguage、タイトルなら titleLanguage を
// 判定した言語として返す。空なら、判定できなかったとして en を confidence 0 で返す。status が
// 200 でなければ、本文の要求にだけ status を返す。
func echoServer(t *testing.T, bodyLanguage, titleLanguage string, status int) (*httptest.Server, *[]translateRequest) {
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
			language := titleLanguage
			if request.Format == "html" {
				language = bodyLanguage
			}
			response.DetectedLanguage = &detectedLanguage{Language: language, Confidence: 100}
			if language == "" {
				response.DetectedLanguage = &detectedLanguage{Language: "en", Confidence: 0}
			}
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
		// bodyLanguage と titleLanguage はサービスが判定する言語。空は判定できないこと
		bodyLanguage, titleLanguage string
		status                      int
		title, body                 string
		wantTitle                   string
		wantBody                    string
		wantRequests                []string
	}{
		{
			name:         "言語を書いた外国語のフィードは、その言語で両方を訳す",
			feedLanguage: "en-us", status: http.StatusOK,
			title: "Title", body: "<p>Text</p>",
			wantTitle: "translated: Title", wantBody: "translated: <p>Text</p>",
			wantRequests: []string{"<p>Text</p>/en", "Title/en"},
		},
		{
			name:         "言語の無いフィードは、本文で判定した言語でタイトルを訳す",
			bodyLanguage: "en", titleLanguage: "en", status: http.StatusOK,
			title: "Title", body: "<p>Text</p>",
			wantTitle: "translated: Title", wantBody: "translated: <p>Text</p>",
			wantRequests: []string{"<p>Text</p>/auto", "Title/en"},
		},
		{
			// 漢字の多い短い見出しは、それだけでは英語と判定され、訳されて壊れる
			name:         "言語の無いフィードの本文が訳す先の言語なら、タイトルも本文も訳さない",
			bodyLanguage: "ja", titleLanguage: "en", status: http.StatusOK,
			title: "羽田航空機衝突事故 運安委検証結果", body: "<p>運輸安全委員会が当時の状況を再現しました。</p>",
			wantTitle: "羽田航空機衝突事故 運安委検証結果", wantBody: "<p>運輸安全委員会が当時の状況を再現しました。</p>",
			wantRequests: []string{"<p>運輸安全委員会が当時の状況を再現しました。</p>/auto"},
		},
		{
			// 要約がタイトルの繰り返しの項目には、訳す本文が残らない
			name:          "本文が空なら、タイトルの言語はサービスが判定する",
			titleLanguage: "en", status: http.StatusOK,
			title: "Title", body: "",
			wantTitle: "translated: Title", wantBody: "",
			wantRequests: []string{"Title/auto"},
		},
		{
			name:         "本文を訳せなければ、本文は元のままにし、タイトルの言語はサービスが判定する",
			bodyLanguage: "en", titleLanguage: "en", status: http.StatusInternalServerError,
			title: "Title", body: "<p>Text</p>",
			wantTitle: "translated: Title", wantBody: "<p>Text</p>",
			wantRequests: []string{"<p>Text</p>/auto", "Title/auto"},
		},
		{
			// 画像だけの本文は言語を判定できない。en と判定されたものとして日本語の見出しを
			// 訳すと「結果 は は は」のように壊れる
			name:          "本文で判定できなければ、本文は元のままにし、タイトルで判定する",
			titleLanguage: "ja", status: http.StatusOK,
			title: "羽田航空機衝突事故 運安委検証結果", body: `<p><img src="https://example.com/photo.jpg" /></p>`,
			wantTitle: "羽田航空機衝突事故 運安委検証結果", wantBody: `<p><img src="https://example.com/photo.jpg" /></p>`,
			wantRequests: []string{`<p><img src="https://example.com/photo.jpg" /></p>/auto`, "羽田航空機衝突事故 運安委検証結果/auto"},
		},
		{
			name:          "本文で判定できず、タイトルが外国語なら、タイトルだけ訳す",
			titleLanguage: "en", status: http.StatusOK,
			title: "Title", body: `<p><img src="https://example.com/photo.jpg" /></p>`,
			wantTitle: "translated: Title", wantBody: `<p><img src="https://example.com/photo.jpg" /></p>`,
			wantRequests: []string{`<p><img src="https://example.com/photo.jpg" /></p>/auto`, "Title/auto"},
		},
		{
			name:   "本文でもタイトルでも判定できなければ、どちらも元のまま",
			status: http.StatusOK,
			title:  "Rust 2.0", body: `<a href="https://example.com/article">https://example.com/article</a>`,
			wantTitle: "Rust 2.0", wantBody: `<a href="https://example.com/article">https://example.com/article</a>`,
			wantRequests: []string{`<a href="https://example.com/article">https://example.com/article</a>/auto`, "Rust 2.0/auto"},
		},
		{
			name:          "本文が空で、タイトルが訳す先の言語なら、タイトルは元のまま",
			titleLanguage: "ja", status: http.StatusOK,
			title: "羽田航空機衝突事故 運安委検証結果", body: "",
			wantTitle: "羽田航空機衝突事故 運安委検証結果", wantBody: "",
			wantRequests: []string{"羽田航空機衝突事故 運安委検証結果/auto"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, received := echoServer(t, test.bodyLanguage, test.titleLanguage, test.status)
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
