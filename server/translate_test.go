package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
		// feeds without a language declaration are always translated, so the
		// service can detect the language itself
		{"", "ja", true},
	} {
		if got := needsTranslation(test.feed, test.target); got != test.want {
			t.Errorf("needsTranslation(%q, %q) = %t, want %t", test.feed, test.target, got, test.want)
		}
	}
}

// translateServer answers requests the way LibreTranslate does, and records what it received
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
	if got != " translated" {
		t.Errorf("got %q, want %q", got, " translated")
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

// echoServer answers every translation with the text it received, and counts the requests
func echoServer(t *testing.T) (*httptest.Server, *int) {
	t.Helper()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var received translateRequest
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("failed to decode the request: %s", err)
		}
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(translateResponse{TranslatedText: "translated: " + received.Q})
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

func TestTranslateItem(t *testing.T) {
	server, requests := echoServer(t)
	p := &RSSFeedPlugin{}
	p.setConfiguration(&configuration{TranslateEndpoint: server.URL, TranslateTarget: "ja"})
	feed := &gofeed.Feed{}

	title, body := p.translateItem(context.Background(), feed, "Title", "<p>Text</p>")
	if title != "translated: Title" || body != "translated: <p>Text</p>" {
		t.Errorf("got %q, %q; want both parts translated", title, body)
	}
	if *requests != 2 {
		t.Errorf("the service was asked %d times, want 2", *requests)
	}

	// An item whose summary repeats its title has no body left to translate
	title, body = p.translateItem(context.Background(), feed, "Title", "")
	if title != "translated: Title" || body != "" {
		t.Errorf("got %q, %q; want only the title translated", title, body)
	}
	if *requests != 3 {
		t.Errorf("the service was asked %d times, want 3", *requests)
	}
}
