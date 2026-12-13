package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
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
