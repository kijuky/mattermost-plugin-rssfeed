package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mmcdole/gofeed"
)

// The items are ranked rather than sorted by date
const rss1Feed = `<?xml version="1.0" encoding="UTF-8"?>
<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns="http://purl.org/rss/1.0/" xmlns:dc="http://purl.org/dc/elements/1.1/">
<channel rdf:about="https://example.com/"><title>Example</title><link>https://example.com/</link></channel>
<item rdf:about="https://example.com/2"><title>Second</title><link>https://example.com/2</link><dc:date>2026-01-02T00:00:00Z</dc:date></item>
<item rdf:about="https://example.com/3"><title>Third</title><link>https://example.com/3</link><dc:date>2026-01-03T00:00:00Z</dc:date></item>
<item rdf:about="https://example.com/1"><title>First</title><link>https://example.com/1</link><dc:date>2026-01-01T00:00:00Z</dc:date></item>
</rdf:RDF>`

func parse(t *testing.T, source string) *gofeed.Feed {
	t.Helper()
	feed, err := gofeed.NewParser().ParseString(source)
	if err != nil {
		t.Fatal(err)
	}
	return feed
}

func titles(items []*gofeed.Item) string {
	result := []string{}
	for _, item := range items {
		result = append(result, item.Title)
	}
	return strings.Join(result, ",")
}

func TestNewItemsWithoutGUID(t *testing.T) {
	feed := parse(t, rss1Feed)
	seen := mergeSeen(nil, &gofeed.Feed{Items: feed.Items[1:]})

	if got := titles(newItems(seen, feed)); got != "Second" {
		t.Errorf("expected only the second item, got %q", got)
	}
	if got := titles(newItems(mergeSeen(nil, feed), feed)); got != "" {
		t.Errorf("expected no new items, got %q", got)
	}
}

func TestNewItemsPrefersGUID(t *testing.T) {
	old := &gofeed.Feed{Items: []*gofeed.Item{{GUID: "a", Link: "https://example.com/old"}}}
	moved := &gofeed.Feed{Items: []*gofeed.Item{{GUID: "a", Link: "https://example.com/new", Title: "Moved"}}}

	if got := titles(newItems(mergeSeen(nil, old), moved)); got != "" {
		t.Errorf("expected no new items, got %q", got)
	}
}

func TestNewItemsIgnoresReturningItems(t *testing.T) {
	feed := parse(t, rss1Feed)
	seen := mergeSeen(nil, feed)
	seen = mergeSeen(seen, &gofeed.Feed{Items: feed.Items[:1]})

	if got := titles(newItems(seen, feed)); got != "" {
		t.Errorf("expected no new items, got %q", got)
	}
}

func TestMergeSeenIsBounded(t *testing.T) {
	seen := []string{}
	for i := 0; i < maxSeen*2; i++ {
		seen = append(seen, fmt.Sprintf("guid:%d", i))
	}
	feed := parse(t, rss1Feed)

	if got := len(mergeSeen(seen, feed)); got != len(feed.Items)+maxSeen {
		t.Errorf("unexpected number of keys: %d", got)
	}
}

func TestChronological(t *testing.T) {
	if got := titles(chronological(parse(t, rss1Feed).Items)); got != "First,Second,Third" {
		t.Errorf("expected date order, got %q", got)
	}

	undated := []*gofeed.Item{{Title: "New"}, {Title: "Old"}}
	if got := titles(chronological(undated)); got != "Old,New" {
		t.Errorf("expected reversed feed order, got %q", got)
	}
}

func TestSeenKeysFromSavedXML(t *testing.T) {
	seen, err := (&Subscription{XML: rss1Feed}).seenKeys()
	if err != nil {
		t.Fatal(err)
	}
	if got := titles(newItems(seen, parse(t, rss1Feed))); got != "" {
		t.Errorf("expected no new items, got %q", got)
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

	feed, err := fetchFeed(context.Background(), server.URL+"/feed")
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Items) != 3 {
		t.Fatalf("unexpected feed: %v", feed)
	}

	for _, path := range []string{"/html", "/missing"} {
		if _, err := fetchFeed(context.Background(), server.URL+path); err == nil {
			t.Errorf("expected an error for %s", path)
		}
	}
}
