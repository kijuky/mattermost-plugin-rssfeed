package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
	feed, err := newFeedParser().ParseString(source)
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

func TestMarkPosted(t *testing.T) {
	seen := []string{"guid:old"}

	// Only the posted keys join seen, so an item whose post failed is tried again.
	got := markPosted(seen, []string{"guid:a"}, nil)
	if len(got) != 2 || got[0] != "guid:a" || got[1] != "guid:old" {
		t.Errorf("expected the posted key and the old key, got %v", got)
	}

	// A key that is already seen is not added twice.
	if got := markPosted([]string{"guid:a"}, []string{"guid:a"}, nil); len(got) != 1 {
		t.Errorf("expected one key, got %v", got)
	}

	// The number of keys stays bounded, like mergeSeen.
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
		feed.Items = append(feed.Items, &gofeed.Item{GUID: guid})
	}
	newItem := &gofeed.Item{GUID: "new"}
	feed.Items = append([]*gofeed.Item{newItem}, feed.Items...)

	got := markPosted(seen, []string{"guid:new"}, feed)
	if len(got) != len(feed.Items) {
		t.Fatalf("got %d seen keys, want all %d current feed items", len(got), len(feed.Items))
	}
	if items := newItems(got, feed); len(items) != 0 {
		t.Errorf("%d already-handled items became new again", len(items))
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
			Published:       "Sun, 13 Dec 2026 09:05:00 +0900",
			PublishedParsed: &published,
			UpdatedParsed:   &updated,
		}, "2026-12-13 00:05 Z"},
		{"updated when not published", &gofeed.Item{
			Updated:       "Sun, 13 Dec 2026 09:05:00 +0900",
			UpdatedParsed: &published,
		}, "2026-12-13 00:05 Z"},
		{"date only", &gofeed.Item{
			Published:       "2026-12-13",
			PublishedParsed: &dateOnly,
		}, ""},
		{"no date", &gofeed.Item{}, ""},
	}
	for _, c := range cases {
		if got := itemDate(c.item); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if got := itemDateWithResponseDate(&gofeed.Item{Published: "2026-12-13", PublishedParsed: &dateOnly}, "Sun, 13 Dec 2026 09:05:00 GMT"); got != "2026-12-13 09:05 Z" {
		t.Errorf("date from response header = %q", got)
	}
	if got := itemDateWithResponseDate(&gofeed.Item{}, "Sun, 13 Dec 2026 09:05:00 GMT"); got != "2026-12-13 09:05 Z" {
		t.Errorf("date from response header without feed date = %q", got)
	}
	if got := itemDateWithResponseDate(&gofeed.Item{Published: "2026-12-13", PublishedParsed: &dateOnly}, ""); got != "" {
		t.Errorf("date-only feed without an HTTP Date header = %q, want no timestamp", got)
	}
}

func TestItemDateFromFeed(t *testing.T) {
	source := `<rss version="2.0"><channel><title>Example</title>
<item><title>Item</title><link>https://example.com/1</link><pubDate>Sun, 13 Dec 2026 09:05:00 +0900</pubDate></item>
</channel></rss>`

	if got := itemDate(parse(t, source).Items[0]); got != "2026-12-13 00:05 Z" {
		t.Errorf("unexpected date %q", got)
	}
}

func TestFetchArticleDateHeader(t *testing.T) {
	want := "Sun, 13 Dec 2026 09:05:00 GMT"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Date", want)
	}))
	defer server.Close()

	got, err := fetchArticleDateHeader(context.Background(), server.URL, server.Client(), userAgent())
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("Date header = %q, want %q", got, want)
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

func TestThumbnailURL(t *testing.T) {
	feeds := map[string]string{
		"media:thumbnail": `<rss version="2.0" xmlns:media="http://search.yahoo.com/mrss/"><channel><title>Example</title>
<item><title>Item</title><link>https://example.com/1</link><media:thumbnail url="https://example.com/thumb.png"/></item>
</channel></rss>`,
		"media:group": `<feed xmlns="http://www.w3.org/2005/Atom" xmlns:media="http://search.yahoo.com/mrss/"><title>Example</title>
<entry><id>1</id><title>Item</title><media:group><media:thumbnail url="https://example.com/thumb.png" width="480" height="360"/></media:group></entry>
</feed>`,
		"hatena:imageurl": `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns="http://purl.org/rss/1.0/" xmlns:hatena="http://www.hatena.ne.jp/info/xmlns#">
<channel rdf:about="https://example.com/"><title>Example</title><link>https://example.com/</link></channel>
<item rdf:about="https://example.com/1"><title>Item</title><link>https://example.com/1</link><hatena:imageurl>https://example.com/thumb.png</hatena:imageurl></item>
</rdf:RDF>`,
		"image element under another prefix": `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns="http://purl.org/rss/1.0/" xmlns:other="http://www.hatena.ne.jp/info/xmlns#">
<channel rdf:about="https://example.com/"><title>Example</title><link>https://example.com/</link></channel>
<item rdf:about="https://example.com/1"><title>Item</title><link>https://example.com/1</link><other:imageurl>https://example.com/thumb.png</other:imageurl></item>
</rdf:RDF>`,
		"enclosure": `<rss version="2.0"><channel><title>Example</title>
<item><title>Item</title><link>https://example.com/1</link><enclosure url="https://example.com/thumb.png" type="image/png" length="0"/></item>
</channel></rss>`,
	}

	for name, source := range feeds {
		if got := thumbnailURL(parse(t, source).Items[0], "https://example.com/feed.xml"); got != "https://example.com/thumb.png" {
			t.Errorf("%s: unexpected thumbnail %q", name, got)
		}
	}

	if got := thumbnailURL(parse(t, rss1Feed).Items[0], "https://example.com/feed.xml"); got != "" {
		t.Errorf("expected no thumbnail, got %q", got)
	}

	// an extension element that does not name an image holds something else, even when its
	// text looks like an image URL
	noImage := `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns="http://purl.org/rss/1.0/" xmlns:other="http://example.com/ext#">
<channel rdf:about="https://example.com/"><title>Example</title><link>https://example.com/</link></channel>
<item rdf:about="https://example.com/1"><title>Item</title><link>https://example.com/1</link><other:link>https://example.com/thumb.png</other:link></item>
</rdf:RDF>`
	if got := thumbnailURL(parse(t, noImage).Items[0], "https://example.com/feed.xml"); got != "" {
		t.Errorf("expected no thumbnail, got %q", got)
	}
}

func TestUpgradeHTTPToHTTPS(t *testing.T) {
	cases := []struct {
		name      string
		link      string
		allowHTTP bool
		want      string
	}{
		{"http upgraded when http is off", "http://www.asahi.com/articles/1.html", false, "https://www.asahi.com/articles/1.html"},
		{"https left alone when http is off", "https://example.com/1.html", false, "https://example.com/1.html"},
		{"http left alone when http is allowed", "http://www.asahi.com/articles/1.html", true, "http://www.asahi.com/articles/1.html"},
		{"scheme case is normalized", "HTTP://example.com/1.html", false, "https://example.com/1.html"},
		{"query and fragment kept", "http://example.com/1.html?a=1#x", false, "https://example.com/1.html?a=1#x"},
		{"empty link kept", "", false, ""},
		{"non http scheme kept", "ftp://example.com/1.html", false, "ftp://example.com/1.html"},
	}
	for _, tc := range cases {
		if got := upgradeHTTPToHTTPS(tc.link, tc.allowHTTP); got != tc.want {
			t.Errorf("%s: upgradeHTTPToHTTPS(%q, %v) = %q, want %q", tc.name, tc.link, tc.allowHTTP, got, tc.want)
		}
	}
}

func TestArticleLink(t *testing.T) {
	cases := []struct {
		name      string
		feedURL   string
		link      string
		allowHTTP bool
		want      string
	}{
		{"relative path resolved against the feed", "https://www.mod.go.jp/rss/news.rdf", "/j/press/news/a.html", false, "https://www.mod.go.jp/j/press/news/a.html"},
		{"relative path of a nested feed", "https://example.com/rss/top.rdf", "../news/a.html", false, "https://example.com/news/a.html"},
		{"protocol-relative link takes the feed scheme", "https://example.com/feed.xml", "//cdn.example.com/a.html", false, "https://cdn.example.com/a.html"},
		{"relative http link upgraded to https", "http://example.com/feed.xml", "/a.html", false, "https://example.com/a.html"},
		{"absolute https link unchanged", "https://example.com/feed.xml", "https://other.example.com/a.html", false, "https://other.example.com/a.html"},
		{"absolute http link upgraded when http is off", "https://example.com/feed.xml", "http://example.com/a.html", false, "https://example.com/a.html"},
		{"absolute http link kept when http is allowed", "https://example.com/feed.xml", "http://example.com/a.html", true, "http://example.com/a.html"},
		{"empty link kept", "https://example.com/feed.xml", "", false, ""},
		{"relative link without a feed URL kept as-is", "", "/a.html", false, "/a.html"},
	}
	for _, tc := range cases {
		if got := articleLink(tc.feedURL, tc.link, tc.allowHTTP); got != tc.want {
			t.Errorf("%s: articleLink(%q, %q, %v) = %q, want %q", tc.name, tc.feedURL, tc.link, tc.allowHTTP, got, tc.want)
		}
	}
}

func TestBodyImageURL(t *testing.T) {
	// The image may live in the content or in the description, and may be a path on the
	// feed's own site; Mattermost cannot tell where such a path lives, so it must come out
	// absolute against the feed URL
	cases := []struct {
		name    string
		source  string
		feedURL string
		want    string
	}{
		{
			"path in the content",
			`<feed xmlns="http://www.w3.org/2005/Atom"><title>Example</title>
<entry><id>1</id><title>Item</title><summary>Summary</summary><content type="html"><img src="/blog/images/2026/11/calendar.jpg" /></content></entry>
</feed>`,
			"https://example.com/blog/atom.xml",
			"https://example.com/blog/images/2026/11/calendar.jpg",
		},
		{
			"path relative to the feed",
			`<feed xmlns="http://www.w3.org/2005/Atom"><title>Example</title>
<entry><id>1</id><title>Item</title><summary>Summary</summary><content type="html"><img src="images/thumb.png" /></content></entry>
</feed>`,
			"https://example.com/blog/atom.xml",
			"https://example.com/blog/images/thumb.png",
		},
		{
			// gofeed does not look for images in Atom entries, which often carry them in
			// the content, so the description is checked as well
			"absolute image in the description",
			`<feed xmlns="http://www.w3.org/2005/Atom"><title>Example</title>
<entry><id>1</id><title>Item</title><summary><![CDATA[<img src="https://example.com/desc.png" />]]></summary></entry>
</feed>`,
			"https://example.com/feed.xml",
			"https://example.com/desc.png",
		},
	}
	for _, c := range cases {
		if got := bodyImageURL(parse(t, c.source).Items[0], c.feedURL); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}

	if got := bodyImageURL(parse(t, rss1Feed).Items[0], "https://example.com/feed.xml"); got != "" {
		t.Errorf("expected no image, got %q", got)
	}
}

func TestFetchOGImage(t *testing.T) {
	shortRetryDelay(t)
	var gotUserAgent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUserAgent = r.Header.Get("User-Agent")
		switch r.URL.Path {
		case "/article":
			w.Write([]byte(`<html><head><meta property="og:title" content="Item">` +
				`<meta property="og:image" content="https://example.com/og.png"></head><body>text</body></html>`))
		case "/relative":
			w.Write([]byte(`<html><head><meta name="og:image" content="/img/og.png"></head></html>`))
		case "/plain":
			w.Write([]byte(`<html><head><title>Item</title></head><body>text</body></html>`))
		case "/truncated":
			// Announce a body longer than what is sent, then hang up mid-head, so the
			// client sees a successful response whose body is cut short.
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("test server does not support hijacking")
				return
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				t.Errorf("hijack failed: %s", err)
				return
			}
			conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 200\r\n\r\n<html><head>"))
			conn.Close()
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cases := map[string]struct {
		image   string
		wantErr bool
	}{
		"/article":   {image: "https://example.com/og.png"},
		"/relative":  {image: server.URL + "/img/og.png"},
		"/plain":     {},
		"/missing":   {wantErr: true}, // 404 is a failure, not a page without an image
		"/truncated": {wantErr: true}, // a body cut short before the metadata is a failure
	}
	for path, tc := range cases {
		// The test server listens on a loopback address, which the og:image client refuses,
		// so the extraction is tested through fetchOGImageFrom with a plain client.
		got, err := fetchOGImageFrom(context.Background(), server.URL+path, http.DefaultClient, userAgent())
		if got != tc.image {
			t.Errorf("%s: got image %q, want %q", path, got, tc.image)
		}
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: error = %v, want error: %v", path, err, tc.wantErr)
		}
	}
	if gotUserAgent != userAgent() {
		t.Errorf("User-Agent = %q, want %q", gotUserAgent, userAgent())
	}
}

// errBody hands out the data it holds and then fails, standing in for a response body cut
// short on the wire.
type errBody struct{ data string }

func (b *errBody) Read(p []byte) (int, error) {
	if b.data != "" {
		n := copy(p, b.data)
		b.data = b.data[n:]
		return n, nil
	}
	return 0, errors.New("connection reset")
}

func TestArticleMetadataInPage(t *testing.T) {
	plain := `<html><head><title>Item</title></head><body>text</body></html>`
	if image, icon, err := articleMetadataInPage(strings.NewReader(plain), "https://example.com/a"); image != "" || icon != "" || err != nil {
		t.Errorf("plain page: image %q, icon %q, error %v; want all empty", image, icon, err)
	}
	if _, _, err := articleMetadataInPage(&errBody{data: "<html><head>"}, "https://example.com/a"); err == nil {
		t.Error("body cut short before the metadata: want an error, got none")
	}
	image, _, err := articleMetadataInPage(&errBody{data: `<html><head><meta property="og:image" content="https://example.com/og.png">`}, "https://example.com/a")
	if err != nil || image != "https://example.com/og.png" {
		t.Errorf("body cut short after the image: image %q, error %v; want the image and no error", image, err)
	}
}

// A body cut short before the metadata is retried like a 429 or a 5xx, and whatever the page
// carried before the cut (here the icon) is kept instead of falling back to the feed's own.
func TestPostImageAndIconKeepsIconWhenBodyCutShort(t *testing.T) {
	shortRetryDelay(t)
	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("test server does not support hijacking")
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Errorf("hijack failed: %s", err)
			return
		}
		conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 300\r\n\r\n" +
			`<html><head><link rel="icon" href="/icon.png">`))
		conn.Close()
	}))
	defer server.Close()

	item := &gofeed.Item{Link: server.URL + "/article"}
	image, icon, err := postImageAndIcon(context.Background(), item, "https://example.com/feed.xml", "https://example.com/feed.xml", true, http.DefaultClient, userAgent())
	if err == nil {
		t.Error("a body cut short before the metadata: want an error, got none")
	}
	if image != "" {
		t.Errorf("image = %q, want none", image)
	}
	if icon != server.URL+"/icon.png" {
		t.Errorf("icon = %q, want the icon read before the cut", icon)
	}
	if hits != ogImageAttempts {
		t.Errorf("hits = %d, want %d retries of the cut body", hits, ogImageAttempts)
	}
}

// An attempt cut short before the deadline keeps its icon: the pause before the next attempt
// ends with the context, and the deadline must not drop the icon read so far.
func TestFetchArticleMetadataKeepsIconWhenContextEnds(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("test server does not support hijacking")
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Errorf("hijack failed: %s", err)
			return
		}
		conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 300\r\n\r\n" +
			`<html><head><link rel="icon" href="/icon.png">`))
		conn.Close()
	}))
	defer server.Close()

	// The retry delay is left at its default here: the first attempt reads the icon and
	// fails, and the pause before the second attempt must end with the context.
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()

	image, icon, err := fetchArticleMetadataFrom(ctx, server.URL+"/article", http.DefaultClient, true, userAgent())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want the deadline", err)
	}
	if image != "" {
		t.Errorf("image = %q, want none", image)
	}
	if icon != server.URL+"/icon.png" {
		t.Errorf("icon = %q, want the icon read before the deadline", icon)
	}
}

func TestFetchOGImageRetriesRateLimits(t *testing.T) {
	shortRetryDelay(t)

	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		switch hits {
		case 1, 2:
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			w.Write([]byte(`<html><head><meta property="og:image" content="https://example.com/og.png"></head></html>`))
		}
	}))
	defer server.Close()

	got, err := fetchOGImageFrom(context.Background(), server.URL, http.DefaultClient, userAgent())
	if err != nil {
		t.Fatalf("fetchOGImageFrom failed: %s", err)
	}
	if got != "https://example.com/og.png" {
		t.Errorf("got %q, want the image of the page after the rate limits passed", got)
	}
	if hits != 3 {
		t.Errorf("hits = %d, want 3", hits)
	}
}

func TestFetchOGImageGivesUpAfterAttempts(t *testing.T) {
	shortRetryDelay(t)

	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	defer server.Close()

	if got, err := fetchOGImageFrom(context.Background(), server.URL, http.DefaultClient, userAgent()); err == nil {
		t.Errorf("expected an error from the server failures, got image %q", got)
	}
	if hits != ogImageAttempts {
		t.Errorf("hits = %d, want %d", hits, ogImageAttempts)
	}
}

func TestOgImageBackoffDoubles(t *testing.T) {
	shortRetryDelay(t)

	for attempt, want := range []time.Duration{ogImageRetryDelay, 2 * ogImageRetryDelay, 4 * ogImageRetryDelay, 8 * ogImageRetryDelay} {
		if got := ogImageBackoff(attempt + 1); got != want {
			t.Errorf("ogImageBackoff(%d) = %s, want %s", attempt+1, got, want)
		}
	}
}

// TestFetchOGImageWaitsLongerBetweenRetries checks that the pauses actually grow, because a
// rate-limit window that is longer than the first pause must outlast the early retries.
func TestFetchOGImageWaitsLongerBetweenRetries(t *testing.T) {
	old := ogImageRetryDelay
	ogImageRetryDelay = 10 * time.Millisecond
	t.Cleanup(func() { ogImageRetryDelay = old })

	var hits int
	var stamps []time.Time
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		stamps = append(stamps, time.Now())
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	defer server.Close()

	if _, err := fetchOGImageFrom(context.Background(), server.URL, http.DefaultClient, userAgent()); err == nil {
		t.Fatal("expected an error from the server failures")
	}
	if hits != ogImageAttempts {
		t.Fatalf("hits = %d, want %d", hits, ogImageAttempts)
	}
	for i := 1; i < len(stamps); i++ {
		// The gap before attempt i+1 holds the pause ogImageBackoff(i) plus the failed request.
		if gap := stamps[i].Sub(stamps[i-1]); gap < ogImageBackoff(i) {
			t.Errorf("gap before attempt %d = %s, want at least %s", i+1, gap, ogImageBackoff(i))
		}
	}
}

// TestRetriesMakeEveryAttemptWithinTimeout checks that the pauses between the attempts leave
// room for all of them inside ogImageTimeout. The delay and the deadline are both cut to a
// tenth of their defaults, so the ratio between them is the same as in production: 0.7s of
// pauses within a 1s deadline. Pauses one step too long (0.2s, 0.4s, 0.8s) end the fetch at
// the deadline before the last attempt.
func TestRetriesMakeEveryAttemptWithinTimeout(t *testing.T) {
	old := ogImageRetryDelay
	ogImageRetryDelay = time.Second / 10
	t.Cleanup(func() { ogImageRetryDelay = old })

	fetches := map[string]func(ctx context.Context, pageURL string) error{
		"og:image": func(ctx context.Context, pageURL string) error {
			_, err := fetchOGImageFrom(ctx, pageURL, http.DefaultClient, userAgent())
			return err
		},
		"article metadata": func(ctx context.Context, pageURL string) error {
			_, _, err := fetchArticleMetadataFrom(ctx, pageURL, http.DefaultClient, true, userAgent())
			return err
		},
		"Date header": func(ctx context.Context, pageURL string) error {
			_, err := fetchArticleDateHeader(ctx, pageURL, http.DefaultClient, userAgent())
			return err
		},
	}
	for name, fetch := range fetches {
		t.Run(name, func(t *testing.T) {
			var hits int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits++
				http.Error(w, "boom", http.StatusBadGateway)
			}))
			defer server.Close()

			ctx, cancel := context.WithTimeout(context.Background(), ogImageTimeout/10)
			defer cancel()
			if err := fetch(ctx, server.URL); err == nil {
				t.Fatal("expected an error from the server failures")
			}
			if hits != ogImageAttempts {
				t.Errorf("hits = %d, want all %d attempts before the deadline", hits, ogImageAttempts)
			}
		})
	}
}

func TestFetchOGImageDoesNotRetryOtherStatuses(t *testing.T) {
	shortRetryDelay(t)

	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Error(w, "no", http.StatusForbidden)
	}))
	defer server.Close()

	if got, err := fetchOGImageFrom(context.Background(), server.URL, http.DefaultClient, userAgent()); err == nil {
		t.Errorf("expected an error, got image %q", got)
	}
	if hits != 1 {
		t.Errorf("hits = %d, want 1: a status that is neither 429 nor 5xx is not fetched again", hits)
	}
}

func TestFetchOGImageStopsRetryingWhenContextEnds(t *testing.T) {
	// The retry delay is left at its default here on purpose: the pause must end with the
	// context, not run to its full length.
	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	if _, err := fetchOGImageFrom(ctx, server.URL, http.DefaultClient, userAgent()); err == nil {
		t.Error("expected the cancelled fetch to fail, got no error")
	}
	if elapsed := time.Since(start); elapsed >= ogImageRetryDelay {
		t.Errorf("fetch took %s, want it to stop with the context well before the %s retry delay", elapsed, ogImageRetryDelay)
	}
	if hits != 1 {
		t.Errorf("hits = %d, want 1: a cancelled fetch is not made again", hits)
	}
}

// shortRetryDelay makes the pause between attempts short, so the retry tests do not wait on it
func shortRetryDelay(t *testing.T) {
	t.Helper()
	old := ogImageRetryDelay
	ogImageRetryDelay = time.Millisecond
	t.Cleanup(func() { ogImageRetryDelay = old })
}

func TestPostImageRefusesInternalAddresses(t *testing.T) {
	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Write([]byte(`<html><head><meta property="og:image" content="https://example.com/og.png"></head></html>`))
	}))
	defer server.Close()

	// The item's link points at a loopback address, the way an item's link could point into
	// the server's own network. The guarded client must refuse to connect to it.
	item := &gofeed.Item{Link: server.URL}
	got, err := postImage(context.Background(), item, "https://example.com/feed.xml", ogImageClient(), userAgent())
	if got != "" {
		t.Errorf("postImage = %q, want no image from an internal address", got)
	}
	if err == nil {
		t.Errorf("expected an error from the refused address")
	}
	if hits != 0 {
		t.Errorf("expected no request to the internal address, got %d", hits)
	}
}

func TestPostImage(t *testing.T) {
	var articleHits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/article" {
			http.NotFound(w, r)
			return
		}
		articleHits++
		w.Write([]byte(`<html><head><meta property="og:image" content="https://example.com/og.png"></head></html>`))
	}))
	defer server.Close()

	feedURL := "https://example.com/feed.xml"
	// The article page is reached with a plain client, because the production client refuses
	// the loopback address the test server listens on (see TestFetchOGImage).
	itemWithLink := func(path, body string) *gofeed.Item {
		source := `<rss version="2.0"><channel><title>Example</title>
<item><title>Item</title><link>` + server.URL + path + `</link>` + body + `</item>
</channel></rss>`
		return parse(t, source).Items[0]
	}
	descriptionWithImage := `<description><![CDATA[<p><img src="https://example.com/desc.png" width="60" height="60" align="left" />Text</p>]]></description>`
	enclosure := `<enclosure url="https://example.com/enclosure.png" type="image/png" length="0"/>`

	cases := []struct {
		name     string
		item     *gofeed.Item
		want     string
		wantHits int
		wantErr  bool
	}{
		{
			"the feed image is preferred over the article and body images",
			itemWithLink("/article", descriptionWithImage+enclosure), "https://example.com/enclosure.png", 0, false,
		},
		{
			"the feed's image comes before the article page",
			itemWithLink("/article", enclosure), "https://example.com/enclosure.png", 0, false,
		},
		{
			// The article page's og:image comes before the image in the item's HTML, because
			// feeds often put author avatars and site icons in it before the article's picture.
			"the og:image comes before the image in the item",
			itemWithLink("/article", descriptionWithImage), "https://example.com/og.png", 1, false,
		},
		{
			"the article page's og:image is used when the feed and the item name none",
			itemWithLink("/article", ""), "https://example.com/og.png", 1, false,
		},
		{
			// The image in the item's HTML is the last resort, used when the article page
			// cannot be read; the error still comes back, so the caller can log it.
			"the image in the item is the last resort",
			itemWithLink("/missing", descriptionWithImage), "https://example.com/desc.png", 0, true,
		},
		{
			// Without a link there is no article page to read, so the image in the item's
			// HTML is the only one left to pick.
			"the image in the item is used without a link",
			parse(t, `<rss version="2.0"><channel><title>Example</title>
<item><title>Item</title>`+descriptionWithImage+`</item>
</channel></rss>`).Items[0], "https://example.com/desc.png", 0, false,
		},
	}
	for _, c := range cases {
		articleHits = 0
		got, err := postImage(context.Background(), c.item, feedURL, http.DefaultClient, userAgent())
		if (err != nil) != c.wantErr {
			t.Errorf("%s: error = %v, wantErr %t", c.name, err, c.wantErr)
		}
		if got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
		if articleHits != c.wantHits {
			t.Errorf("%s: article page requests = %d, want %d", c.name, articleHits, c.wantHits)
		}
	}

	// Without an image and without a link there is nothing to attach.
	noLink := parse(t, `<rss version="2.0"><channel><title>Example</title>
<item><title>Item</title><description>Text</description></item>
</channel></rss>`).Items[0]
	got, err := postImage(context.Background(), noLink, feedURL, http.DefaultClient, userAgent())
	if got != "" {
		t.Errorf("expected no image without a link, got %q", got)
	}
	if err != nil {
		t.Errorf("expected no error without a link, got %s", err)
	}
}

func TestIsPublicAddress(t *testing.T) {
	public := []string{"8.8.8.8", "93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"}
	internal := []string{
		"127.0.0.1", "::1", "::ffff:127.0.0.1", // loopback
		"10.0.0.5", "172.16.0.1", "192.168.1.1", "fc00::1", // private
		"169.254.169.254", "fe80::1", // link-local, e.g. cloud metadata
		"0.0.0.0", "::", // unspecified
		"224.0.0.1", "ff02::1", "255.255.255.255", // multicast and broadcast
		"100.64.0.1", "::ffff:100.64.0.1", // carrier-grade NAT
	}
	for _, s := range public {
		if !isPublicAddress(net.ParseIP(s)) {
			t.Errorf("%s: expected a public address", s)
		}
	}
	for _, s := range internal {
		if isPublicAddress(net.ParseIP(s)) {
			t.Errorf("%s: expected an internal address", s)
		}
	}
}

func TestItemBody(t *testing.T) {
	if got := itemBody(&gofeed.Item{Description: "Summary", Content: "Content"}, 100); got != "Summary" {
		t.Errorf("expected the summary, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Description: " ", Content: "Content"}, 100); got != "Content" {
		t.Errorf("expected the content, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Description: "Title"}, 100); got != "" {
		t.Errorf("a summary that repeats the title should be left out, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: " Title ", Description: "<p>  Title  </p>"}, 100); got != "" {
		t.Errorf("the markup and the spaces around a repeated title should not keep it, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Description: `<p><img src="https://example.com/thumb.png" width="60" height="60" align="left" />Title</p><br clear="left" />`}, 100); got != "" {
		t.Errorf("a summary that is a thumbnail and the title should be left out, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Content: "Title"}, 100); got != "" {
		t.Errorf("content that repeats the title should be left out, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Description: "Title", Content: "<p>The article body</p>"}, 100); got != "<p>The article body</p>" {
		t.Errorf("a summary that repeats the title should give way to fuller content, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Description: "Title", Content: "Title"}, 100); got != "" {
		t.Errorf("a summary and content that both repeat the title should be left out, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "A  title", Description: "<p>A title</p>"}, 100); got != "" {
		t.Errorf("whitespace inside a repeated title should not keep it, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Tom & Jerry", Description: "<p>Tom &amp; Jerry</p>"}, 100); got != "" {
		t.Errorf("an entity in the title should be compared decoded, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Description: "<p>Title and more</p>"}, 100); got != "<p>Title and more</p>" {
		t.Errorf("a summary that adds to the title should be kept, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Description: " [&hellip;]", Content: "Content"}, 100); got != " [&hellip;]" {
		t.Errorf("the marker is dropped in postText, so a marker-only summary passes through as-is, got %q", got)
	}
}

func TestItemBodySimilarity(t *testing.T) {
	title := "先週の旅行で撮った可愛い猫の画像をまとめて貼っていくスレッドです"
	// The wrapper is the title in the site's read-more link: its text is the title plus
	// eight characters, which lands on exactly 80 percent similarity.
	wrapper := "<p><a href=\"https://example.com/1\">「" + title + "」の続きを見る</a></p>"
	if got := itemBody(&gofeed.Item{Title: title, Description: wrapper}, 80); got != "" {
		t.Errorf("a summary at the threshold should be left out, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: title, Description: wrapper}, 81); got != wrapper {
		t.Errorf("a summary one percent below the threshold should be kept, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: title, Description: wrapper}, 100); got != wrapper {
		t.Errorf("at 100 only an exact repeat should be left out, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Description: "Title"}, 0); got != "Title" {
		t.Errorf("a threshold of 0 should turn the check off, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: title, Description: "<p>猫の画像をたくさん集めました</p>"}, 80); got != "<p>猫の画像をたくさん集めました</p>" {
		t.Errorf("a summary that says something else should be kept, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: title, Description: wrapper, Content: "<p>The article body</p>"}, 80); got != "<p>The article body</p>" {
		t.Errorf("a summary that repeats the title should give way to fuller content, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "abcd", Description: "abcde"}, 100); got != "abcde" {
		t.Errorf("at 100 near-equal text should be kept, got %q", got)
	}
}

func TestSimilarity(t *testing.T) {
	cases := []struct {
		name string
		a, b string
		want int
	}{
		{"equal", "abc", "abc", 100},
		{"both empty", "", "", 100},
		{"one insertion", "abc", "abcd", 75},
		{"one replacement", "abc", "abd", 66},
		{"no overlap", "abc", "xyz", 0},
		{"empty against text", "", "abc", 0},
		{"characters not bytes", "abあ", "abい", 66},
	}
	for _, c := range cases {
		if got := similarity([]rune(c.a), []rune(c.b)); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

func TestTruncateText(t *testing.T) {
	cases := []struct {
		name string
		text string
		max  int
		want string
	}{
		{"short", "abc def", 100, "abc def"},
		{"exact", "abcdef", 6, "abcdef"},
		{"cut at space", "abc def ghi", 10, "abc def…"},
		{"space right after the limit", "abc def ghi", 7, "abc def…"},
		{"no space near the end", "abcdefghij", 5, "abcde…"},
		{"multibyte", "あいうえおかきくけこ", 5, "あいうえお…"},
	}
	for _, c := range cases {
		if got := truncateText(c.text, c.max); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestPostTitle(t *testing.T) {
	long := strings.Repeat("た", 40)
	if got := postTitle("短いタイトル", 30); got != "短いタイトル" {
		t.Errorf("a title that fits should be kept, got %q", got)
	}
	if got := postTitle(long, 30); got != strings.Repeat("た", 30)+"…" {
		t.Errorf("a long title should be cut with an ellipsis, got %q", got)
	}
	if got := postTitle("once upon a time and more", 14); got != "once upon a…" {
		t.Errorf("a cut should fall at a word boundary, got %q", got)
	}
	if got := postTitle(long, 0); got != long {
		t.Errorf("a max of 0 should keep the whole title, got %q", got)
	}
	if got := postTitle(long, -1); got != long {
		t.Errorf("a negative max should keep the whole title, got %q", got)
	}
}

func TestEncodeAttachmentText(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
	}{
		{"brackets that break link syntax", "学校ある!(生徒)][画像]テスト", "学校ある!(生徒)&#93;&#91;画像&#93;テスト"},
		{"ampersand", "A&B", "A&#38;B"},
		{"emphasis characters", "*太字*_斜体_`コード`~取り消し~", "&#42;太字&#42;&#95;斜体&#95;&#96;コード&#96;&#126;取り消し&#126;"},
		{"angle brackets and backslash", `<a href="x">\`, "&#60;a href=\"x\"&#62;&#92;"},
		{"plain text is kept", "のっぺらぼうの王子様", "のっぺらぼうの王子様"},
		{"digits and spaces are kept", "第1回 2026-12-15", "第1回 2026-12-15"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := encodeAttachmentText(c.text); got != c.want {
				t.Errorf("encodeAttachmentText(%q) = %q, want %q", c.text, got, c.want)
			}
		})
	}
}

func TestPostText(t *testing.T) {
	cases := []struct {
		name string
		body string
		max  int
		want string
	}{
		{"fits keeps the link", `<p>see <a href="https://example.com/">the page</a></p>`, 100, "see [the page](https://example.com/)"},
		{"no limit keeps the link", `<p>see <a href="https://example.com/">the page</a> and more</p>`, 0, "see [the page](https://example.com/) and more"},
		{"cut drops the link", `<p>see <a href="https://example.com/">the long page</a> and more</p>`, 14, "see the long…"},
		{"cut escapes markdown", "tag_a tag_b *tag_c* tag_d", 12, `tag\_a tag\_b…`},
		// The web client keeps a backslash before < visible, so < is written as a character
		// reference, and so are & and \ (which it keeps visible before a letter).
		{"cut writes < as a character reference", "&lt;4396&gt; システムサポ 1421 +10 システムサポート", 24, `&#60;4396\> システムサポ 1421 \+10…`},
		{"cut writes & and backslash as character references", `AT&amp;T &amp;lt; C:\Users and more`, 20, `AT&#38;T &#38;lt; C:&#92;Users…`},
		{"code marker keeps only the code", "&lt;%%%999Z%%%&gt; テスト商事 500カ -ストップ高", 100, `&lt;999Z&gt; テスト商事 500カ -ストップ高`},
		{"cut code marker keeps only the code", "&lt;%%%999Z%%%&gt; テスト商事 500カ -ストップ高買い気配", 20, `&#60;999Z\> テスト商事 500カ…`},
		{"blocks do not run together", "<p>one</p><p>two three four</p>", 9, "one two…"},
		{"scripts are not text", "<script>var x</script><p>hello world again</p>", 12, "hello world…"},
		{"fits removes the image but keeps text", `<p>hi<a href="https://example.com/"><img src="https://example.com/a.png" alt="a"></a> there</p>`, 100, "hi there"},
		{"image-only summary becomes empty text", `<p><img src="https://example.com/thumb.png" /></p>`, 100, ""},
		{"image-only summary with the read-more marker becomes empty text", `<p><img src="https://example.com/thumb.png" /></p> [&#8230;]`, 100, ""},
		{"trailing read-more marker with the spaces around it is dropped", "Text [&hellip;] ", 100, "Text"},
		{"read-more marker inside the text is part of it", "The [&#8230;] stands for the end", 100, `The \[…] stands for the end`},
		{"Rakuten summary keeps only its text", `<div><a href="https://books.rakuten.co.jp/rb/18928146/"><img src="https://tshop.r10s.jp/book/cabinet/0374/4912171180374.jpg?fitin=128:128" border="0" /></a></div><p>出版社名：新潮社／発売日：2026年12月28日／990 円（税込）／送料無料</p>`, 100, "出版社名：新潮社／発売日：2026年12月28日／990 円（税込）／送料無料"},
		{"cut removes the image and truncates text", `<p><img src="https://example.com/a.png">hello world again</p>`, 12, "hello world…"},
		{"removes embedded media", `<p>before</p><iframe src="https://example.com/embed">video</iframe><p>after</p>`, 100, "before\n\nafter"},
	}
	for _, c := range cases {
		got, err := postText(c.body, c.max)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != c.want {
			t.Errorf("%s: got %q; want %q", c.name, got, c.want)
		}
	}
}

func TestMaxTextLength(t *testing.T) {
	cases := map[string]int{
		`{}`:                       defaultMaxTextLength,
		`{"MaxTextLength": null}`:  defaultMaxTextLength,
		`{"MaxTextLength": ""}`:    defaultMaxTextLength,
		`{"MaxTextLength": 50}`:    50,
		`{"MaxTextLength": "200"}`: 200,
		`{"MaxTextLength": 0}`:     0,
	}
	for source, want := range cases {
		var c configuration
		if err := json.Unmarshal([]byte(source), &c); err != nil {
			t.Fatalf("%s: %v", source, err)
		}
		if got := c.maxTextLength(); got != want {
			t.Errorf("%s: got %d, want %d", source, got, want)
		}
	}
}

func TestMaxTitleLength(t *testing.T) {
	cases := map[string]int{
		`{}`:                        defaultMaxTitleLength,
		`{"MaxTitleLength": null}`:  defaultMaxTitleLength,
		`{"MaxTitleLength": ""}`:    defaultMaxTitleLength,
		`{"MaxTitleLength": 50}`:    50,
		`{"MaxTitleLength": "200"}`: 200,
		`{"MaxTitleLength": 0}`:     0,
	}
	for source, want := range cases {
		var c configuration
		if err := json.Unmarshal([]byte(source), &c); err != nil {
			t.Fatalf("%s: %v", source, err)
		}
		if got := c.maxTitleLength(); got != want {
			t.Errorf("%s: got %d, want %d", source, got, want)
		}
	}
}

func TestTitleSimilarityThreshold(t *testing.T) {
	cases := map[string]int{
		`{}`:                                 defaultTitleSimilarityThreshold,
		`{"TitleSimilarityThreshold": null}`: defaultTitleSimilarityThreshold,
		`{"TitleSimilarityThreshold": ""}`:   defaultTitleSimilarityThreshold,
		`{"TitleSimilarityThreshold": 90}`:   90,
		`{"TitleSimilarityThreshold": "60"}`: 60,
		`{"TitleSimilarityThreshold": 0}`:    0,
	}
	for source, want := range cases {
		var c configuration
		if err := json.Unmarshal([]byte(source), &c); err != nil {
			t.Fatalf("%s: %v", source, err)
		}
		if got := c.titleSimilarityThreshold(); got != want {
			t.Errorf("%s: got %d, want %d", source, got, want)
		}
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

// TestFetchUserAgentOverride checks that the UserAgent setting replaces the plugin's own
// identifier in the requests it makes, which is what a site that refuses the identifier
// needs in order to answer the plugin at all.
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

	// The test server listens on a loopback address, which the production article-page
	// client refuses, so the page is fetched with a plain client, the way the extraction
	// tests do it.
	if _, _, err := fetchArticleMetadataFrom(context.Background(), server.URL+"/article", http.DefaultClient, true, config.fetchUserAgent()); err != nil {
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

	// The redirect target is the plain http test server, so an https URL cannot show it;
	// what matters is that the client refuses to follow a redirect to http.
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
