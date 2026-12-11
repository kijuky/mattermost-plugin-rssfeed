package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mmcdole/gofeed"
)

const rss1Feed = `<?xml version="1.0" encoding="UTF-8"?>
<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns="http://purl.org/rss/1.0/">
<channel rdf:about="https://example.com/"><title>Example</title><link>https://example.com/</link></channel>
<item rdf:about="https://example.com/2"><title>Second</title><link>https://example.com/2</link></item>
<item rdf:about="https://example.com/1"><title>First</title><link>https://example.com/1</link></item>
</rdf:RDF>`

func TestNewItemsWithoutGUID(t *testing.T) {
	feed, err := gofeed.NewParser().ParseString(rss1Feed)
	if err != nil {
		t.Fatal(err)
	}
	old := &gofeed.Feed{Items: feed.Items[1:]}

	items := newItems(old, feed)
	if len(items) != 1 || items[0].Title != "Second" {
		t.Fatalf("expected only the second item, got %v", items)
	}
	if items := newItems(feed, feed); len(items) != 0 {
		t.Fatalf("expected no new items, got %v", items)
	}
}

func TestNewItemsPrefersGUID(t *testing.T) {
	old := &gofeed.Feed{Items: []*gofeed.Item{{GUID: "a", Link: "https://example.com/old"}}}
	moved := &gofeed.Feed{Items: []*gofeed.Item{{GUID: "a", Link: "https://example.com/new"}}}

	if items := newItems(old, moved); len(items) != 0 {
		t.Fatalf("expected no new items, got %v", items)
	}
}

func TestFetchFeed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/feed":
			w.Write([]byte(rss1Feed))
		case "/html":
			w.Write([]byte("<html><body>not a feed</body></html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	feed, source, err := fetchFeed(context.Background(), server.URL+"/feed")
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Items) != 2 || source != rss1Feed {
		t.Fatalf("unexpected feed: %v", feed)
	}

	for _, path := range []string{"/html", "/missing"} {
		if _, _, err := fetchFeed(context.Background(), server.URL+path); err == nil {
			t.Errorf("expected an error for %s", path)
		}
	}
}
