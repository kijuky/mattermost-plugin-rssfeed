package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mmcdole/gofeed/v2"
)

// 項目は日時の順ではなく、順位の順に並ぶ
const rss1Feed = `<?xml version="1.0" encoding="UTF-8"?>
<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns="http://purl.org/rss/1.0/" xmlns:dc="http://purl.org/dc/elements/1.1/">
<channel rdf:about="https://example.com/"><title>Example</title><link>https://example.com/</link></channel>
<item rdf:about="https://example.com/2"><title>Second</title><link>https://example.com/2</link><dc:date>2026-01-02T00:00:00Z</dc:date></item>
<item rdf:about="https://example.com/3"><title>Third</title><link>https://example.com/3</link><dc:date>2026-01-03T00:00:00Z</dc:date></item>
<item rdf:about="https://example.com/1"><title>First</title><link>https://example.com/1</link><dc:date>2026-01-01T00:00:00Z</dc:date></item>
</rdf:RDF>`

func parse(t *testing.T, source string) *gofeed.Feed {
	t.Helper()
	feed, err := gofeed.ParseString(source)
	if err != nil {
		t.Fatal(err)
	}
	return feed
}

// itemsOf は、フィードの項目をプラグインが扱うポインタの並びにして返す。
func itemsOf(feed *gofeed.Feed) []*gofeed.Item {
	items := []*gofeed.Item{}
	for i := range feed.Items {
		items = append(items, &feed.Items[i])
	}
	return items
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
	old := &gofeed.Feed{Items: []gofeed.Item{{ID: "a", Link: "https://example.com/old"}}}
	moved := &gofeed.Feed{Items: []gofeed.Item{{ID: "a", Link: "https://example.com/new", Title: "Moved"}}}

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

func TestMarkPosted(t *testing.T) {
	seen := []string{"guid:old"}

	// seen に入るのは投稿できたキーだけ。投稿に失敗した項目は試し直す
	got := markPosted(seen, []string{"guid:a"}, nil)
	if len(got) != 2 || got[0] != "guid:a" || got[1] != "guid:old" {
		t.Errorf("expected the posted key and the old key, got %v", got)
	}

	// 既読のキーを 2 度足さない
	if got := markPosted([]string{"guid:a"}, []string{"guid:a"}, nil); len(got) != 1 {
		t.Errorf("expected one key, got %v", got)
	}

	// キーの数には上限がある
	seen = []string{}
	for i := 0; i < maxSeen*2; i++ {
		seen = append(seen, fmt.Sprintf("guid:%d", i))
	}
	if got := len(markPosted(seen, []string{"guid:new"}, nil)); got != maxSeen+1 {
		t.Errorf("unexpected number of keys: %d", got)
	}
}

func TestMarkPostedKeepsAllSeenItemsStillInLargeFeed(t *testing.T) {
	feed := &gofeed.Feed{}
	seen := make([]string, 0, maxSeen*2)
	for i := 0; i < maxSeen*2; i++ {
		guid := fmt.Sprintf("id:%d", i)
		seen = append(seen, "guid:"+guid)
		feed.Items = append(feed.Items, gofeed.Item{ID: guid})
	}
	feed.Items = append([]gofeed.Item{{ID: "new"}}, feed.Items...)

	got := markPosted(seen, []string{"guid:new"}, feed)
	if len(got) != len(feed.Items) {
		t.Fatalf("got %d seen keys, want all %d current feed items", len(got), len(feed.Items))
	}
	if items := newItems(got, feed); len(items) != 0 {
		t.Errorf("%d already-handled items became new again", len(items))
	}
}

func TestChronological(t *testing.T) {
	if got := titles(chronological(itemsOf(parse(t, rss1Feed)))); got != "First,Second,Third" {
		t.Errorf("expected date order, got %q", got)
	}

	undated := []*gofeed.Item{{Title: "New"}, {Title: "Old"}}
	if got := titles(chronological(undated)); got != "Old,New" {
		t.Errorf("expected reversed feed order, got %q", got)
	}
}

func TestItemDate(t *testing.T) {
	jst := time.FixedZone("JST", 9*60*60)
	published := time.Date(2026, 12, 13, 9, 5, 0, 0, jst)
	updated := time.Date(2026, 12, 14, 10, 0, 0, 0, jst)
	dateOnly := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		item *gofeed.Item
		want string
	}{
		{"published wins over updated", &gofeed.Item{
			PublishedRaw: "Sun, 13 Dec 2026 09:05:00 +0900",
			Published:    published,
			Updated:      updated,
		}, "2026-12-13 00:05 Z"},
		{"updated when not published", &gofeed.Item{
			UpdatedRaw: "Sun, 13 Dec 2026 09:05:00 +0900",
			Updated:    published,
		}, "2026-12-13 00:05 Z"},
		{"date only", &gofeed.Item{
			PublishedRaw: "2026-12-13",
			Published:    dateOnly,
		}, ""},
		{"no date", &gofeed.Item{}, ""},
	}
	for _, c := range cases {
		if got := itemDate(c.item, ""); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if got := itemDate(&gofeed.Item{PublishedRaw: "2026-12-13", Published: dateOnly}, "Sun, 13 Dec 2026 09:05:00 GMT"); got != "2026-12-13 09:05 Z" {
		t.Errorf("date from response header = %q", got)
	}
	if got := itemDate(&gofeed.Item{}, "Sun, 13 Dec 2026 09:05:00 GMT"); got != "2026-12-13 09:05 Z" {
		t.Errorf("date from response header without feed date = %q", got)
	}
	if got := itemDate(&gofeed.Item{PublishedRaw: "2026-12-13", Published: dateOnly}, ""); got != "" {
		t.Errorf("date-only feed without an HTTP Date header = %q, want no timestamp", got)
	}
}

func TestItemDateFromFeed(t *testing.T) {
	source := `<rss version="2.0"><channel><title>Example</title>
<item><title>Item</title><link>https://example.com/1</link><pubDate>Sun, 13 Dec 2026 09:05:00 +0900</pubDate></item>
</channel></rss>`

	if got := itemDate(itemsOf(parse(t, source))[0], ""); got != "2026-12-13 00:05 Z" {
		t.Errorf("unexpected date %q", got)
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

func TestFeedURLAllowed(t *testing.T) {
	tests := []struct {
		name      string
		url       string
		allowHTTP bool
		wantErr   bool
	}{
		{"https is accepted", "https://example.com/feed.xml", false, false},
		{"http is refused by default", "http://example.com/feed.xml", false, true},
		{"http is accepted when allowed", "http://example.com/feed.xml", true, false},
		{"the scheme is not case sensitive", "HTTP://example.com/feed.xml", false, true},
		{"an invalid URL is refused", "http://[::1", false, true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := feedURLAllowed(test.url, test.allowHTTP)
			if (err != nil) != test.wantErr {
				t.Errorf("feedURLAllowed(%q, %v) error = %v, wantErr %v", test.url, test.allowHTTP, err, test.wantErr)
			}
		})
	}
}

func TestFetchFeed(t *testing.T) {
	var gotUserAgent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUserAgent = r.Header.Get("User-Agent")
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

	feed, err := fetchFeed(context.Background(), server.URL+"/feed", true, userAgent())
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Items) != 3 {
		t.Fatalf("unexpected feed: %v", feed)
	}
	if gotUserAgent != userAgent() {
		t.Errorf("User-Agent = %q, want %q", gotUserAgent, userAgent())
	}

	for _, path := range []string{"/html", "/missing"} {
		if _, err := fetchFeed(context.Background(), server.URL+path, true, userAgent()); err == nil {
			t.Errorf("expected an error for %s", path)
		}
	}
}

func TestFetchUserAgent(t *testing.T) {
	cases := map[string]string{
		"":                userAgent(),
		"   ":             userAgent(),
		"test-agent/1.0":  "test-agent/1.0",
		"  Mozilla/5.0  ": "Mozilla/5.0",
	}
	for source, want := range cases {
		c := &configuration{UserAgent: source}
		if got := c.fetchUserAgent(); got != want {
			t.Errorf("%q: got %q, want %q", source, got, want)
		}
	}
}

// 設定の UserAgent が、フィードと記事ページの両方の要求でプラグインの名前に替わる。
func TestFetchUserAgentOverride(t *testing.T) {
	var gotFeedAgent, gotPageAgent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/feed":
			gotFeedAgent = r.Header.Get("User-Agent")
			w.Write([]byte(rss1Feed))
		case "/article":
			gotPageAgent = r.Header.Get("User-Agent")
			w.Write([]byte(`<html><head><meta property="og:image" content="https://example.com/og.png"></head></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	config := &configuration{UserAgent: "test-agent/1.0"}
	if _, err := fetchFeed(context.Background(), server.URL+"/feed", true, config.fetchUserAgent()); err != nil {
		t.Fatal(err)
	}
	if gotFeedAgent != "test-agent/1.0" {
		t.Errorf("feed User-Agent = %q, want %q", gotFeedAgent, "test-agent/1.0")
	}

	// テストのサーバーはループバックで待ち受け、本番のクライアントはそこへ接続しないので、
	// クライアントだけ普通のものに替える
	fetcher := newArticleFetcher(config)
	fetcher.client = http.DefaultClient
	fetcher.allowHTTP = true
	if _, err := fetcher.fetch(context.Background(), server.URL+"/article", 1); err != nil {
		t.Fatal(err)
	}
	if gotPageAgent != "test-agent/1.0" {
		t.Errorf("article page User-Agent = %q, want %q", gotPageAgent, "test-agent/1.0")
	}
}

func TestFetchFeedRefusesHTTP(t *testing.T) {
	var hits int
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Write([]byte(rss1Feed))
	}))
	defer server.Close()

	if _, err := fetchFeed(context.Background(), server.URL+"/feed", false, userAgent()); err == nil {
		t.Error("expected an error when the feed URL is http and http is not allowed")
	}
	if hits != 0 {
		t.Errorf("expected no request to the http feed, got %d", hits)
	}

	feed, err := fetchFeed(context.Background(), server.URL+"/feed", true, userAgent())
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Items) != 3 {
		t.Fatalf("unexpected feed: %v", feed)
	}
}

func TestFetchFeedRedirectsToHTTP(t *testing.T) {
	var feedHits int
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, server.URL+"/feed", http.StatusFound)
		case "/feed":
			feedHits++
			w.Write([]byte(rss1Feed))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	// リダイレクト先は http のテストサーバーなので https の URL からは試せない。確かめたい
	// のは、http へのリダイレクトをたどらないこと
	if _, err := fetchFeed(context.Background(), server.URL+"/redirect", false, userAgent()); err == nil {
		t.Error("expected an error when a feed redirects to http and http is not allowed")
	}
	if feedHits != 0 {
		t.Errorf("expected no request to the http target, got %d", feedHits)
	}

	feed, err := fetchFeed(context.Background(), server.URL+"/redirect", true, userAgent())
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Items) != 3 {
		t.Fatalf("unexpected feed: %v", feed)
	}
}

// 項目の相対リンクは応答の URL で解決しない。解決すると既読のキーが変わり、投稿し直してしまう。
func TestFetchFeedKeepsRelativeLinks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<rss version="2.0"><channel><title>Example</title><link>/</link>
<item><title>Item</title><link>/articles/1</link></item>
</channel></rss>`))
	}))
	defer server.Close()

	feed, err := fetchFeed(context.Background(), server.URL+"/feed", true, userAgent())
	if err != nil {
		t.Fatal(err)
	}
	if got := itemKey(&feed.Items[0]); got != "link:/articles/1" {
		t.Errorf("itemKey = %q, want link:/articles/1", got)
	}
}
