package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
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
	got := markPosted(seen, []string{"guid:a"})
	if len(got) != 2 || got[0] != "guid:a" || got[1] != "guid:old" {
		t.Errorf("expected the posted key and the old key, got %v", got)
	}

	// A key that is already seen is not added twice.
	if got := markPosted([]string{"guid:a"}, []string{"guid:a"}); len(got) != 1 {
		t.Errorf("expected one key, got %v", got)
	}

	// The number of keys stays bounded, like mergeSeen.
	seen = []string{}
	for i := 0; i < maxSeen*2; i++ {
		seen = append(seen, fmt.Sprintf("guid:%d", i))
	}
	if got := len(markPosted(seen, []string{"guid:new"})); got != maxSeen+1 {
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
			PublishedParsed: &published,
			UpdatedParsed:   &updated,
		}, "2026-12-13 09:05"},
		{"updated when not published", &gofeed.Item{
			UpdatedParsed: &published,
		}, "2026-12-13 09:05"},
		{"date only", &gofeed.Item{
			PublishedParsed: &dateOnly,
		}, "2026-12-13"},
		{"no date", &gofeed.Item{}, ""},
	}
	for _, c := range cases {
		if got := itemDate(c.item); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestItemDateFromFeed(t *testing.T) {
	source := `<rss version="2.0"><channel><title>Example</title>
<item><title>Item</title><link>https://example.com/1</link><pubDate>Sun, 13 Dec 2026 09:05:00 +0900</pubDate></item>
</channel></rss>`

	if got := itemDate(parse(t, source).Items[0]); got != "2026-12-13 09:05" {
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
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cases := map[string]struct {
		image   string
		wantErr bool
	}{
		"/article":  {image: "https://example.com/og.png"},
		"/relative": {image: server.URL + "/img/og.png"},
		"/plain":    {},
		"/missing":  {wantErr: true}, // 404 is a failure, not a page without an image
	}
	for path, tc := range cases {
		// The test server listens on a loopback address, which the og:image client refuses,
		// so the extraction is tested through fetchOGImageFrom with a plain client.
		got, err := fetchOGImageFrom(context.Background(), server.URL+path, http.DefaultClient)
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

	got, err := fetchOGImageFrom(context.Background(), server.URL, http.DefaultClient)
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

	if got, err := fetchOGImageFrom(context.Background(), server.URL, http.DefaultClient); err == nil {
		t.Errorf("expected an error from the server failures, got image %q", got)
	}
	if hits != ogImageAttempts {
		t.Errorf("hits = %d, want %d", hits, ogImageAttempts)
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

	if got, err := fetchOGImageFrom(context.Background(), server.URL, http.DefaultClient); err == nil {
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
	if _, err := fetchOGImageFrom(ctx, server.URL, http.DefaultClient); err == nil {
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
	got, err := postImage(context.Background(), item, "https://example.com/feed.xml", false, ogImageClient())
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

// pngOf returns the bytes of a PNG image of the given size
func pngOf(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, width, height)))
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFetchImageSize(t *testing.T) {
	cases := []struct {
		name       string
		body       []byte
		status     int
		wantWidth  int
		wantHeight int
		wantErr    bool
	}{
		{"a PNG gives its size", pngOf(t, 64, 48), 0, 64, 48, false},
		{"a body that is no image has no size", []byte("not an image"), 0, 0, 0, true},
		{"an error answer has no size", nil, http.StatusNotFound, 0, 0, true},
	}
	for _, c := range cases {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.status != 0 {
				w.WriteHeader(c.status)
				return
			}
			w.Write(c.body)
		}))
		width, height, err := fetchImageSize(context.Background(), server.URL, http.DefaultClient)
		server.Close()
		if c.wantErr {
			if err == nil {
				t.Errorf("%s: expected an error, got %dx%d", c.name, width, height)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: unexpected error: %v", c.name, err)
			continue
		}
		if width != c.wantWidth || height != c.wantHeight {
			t.Errorf("%s: got %dx%d, want %dx%d", c.name, width, height, c.wantWidth, c.wantHeight)
		}
	}
}

func TestFetchImageSizeRefusesInternalAddresses(t *testing.T) {
	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Write(pngOf(t, 1, 1))
	}))
	defer server.Close()

	// The guarded client must refuse an image on a loopback address the way it refuses an
	// article page on one.
	_, _, err := fetchImageSize(context.Background(), server.URL, ogImageClient())
	if err == nil {
		t.Errorf("expected an error from the refused address")
	}
	if hits != 0 {
		t.Errorf("expected no request to the internal address, got %d", hits)
	}
}

// minimalWebPOf returns the bytes of the smallest lossless WebP image of the given size: a
// RIFF/WEBP container with one VP8L chunk carrying nothing but its header, which names the
// size and needs no more for a decoder to read it.
func minimalWebPOf(t *testing.T, width, height int) []byte {
	t.Helper()
	// The VP8L header: a 0x2f signature, then width-1, height-1, alpha and version packed
	// into 28 little-endian bits.
	v := uint32(width-1) | uint32(height-1)<<14
	header := []byte{0x2f, byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)}
	length := make([]byte, 4)
	binary.LittleEndian.PutUint32(length, uint32(len(header)))

	chunk := append([]byte("VP8L"), length...)
	chunk = append(chunk, header...)
	body := append([]byte("WEBP"), chunk...)

	var size [4]byte
	binary.LittleEndian.PutUint32(size[:], uint32(len(body)))
	return append(append([]byte("RIFF"), size[:]...), body...)
}

func TestFetchImageSizeWebP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/webp")
		w.Write(minimalWebPOf(t, 64, 48))
	}))
	defer server.Close()

	width, height, err := fetchImageSize(context.Background(), server.URL, http.DefaultClient)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if width != 64 || height != 48 {
		t.Errorf("got %dx%d, want 64x48", width, height)
	}
}

func TestFetchImageSizeSVG(t *testing.T) {
	cases := []struct {
		name        string
		body        string
		contentType string
		wantWidth   int
		wantHeight  int
		wantErr     bool
	}{
		{
			"bare numbers are pixel sizes",
			`<svg width="64" height="48" xmlns="http://www.w3.org/2000/svg"></svg>`,
			"image/svg+xml", 64, 48, false,
		},
		{
			"the px suffix counts too",
			`<svg width="12.5px" height="800px"></svg>`,
			"image/svg+xml", 12, 800, false,
		},
		{
			"a prologue and a comment come before the tag",
			"<?xml version=\"1.0\"?>\n<!-- a comment -->\n<svg width=\"100\" height=\"50\"></svg>",
			"image/svg+xml", 100, 50, false,
		},
		{
			// Inkscape writes A4 pages in millimetres; at 96 pixels to the inch,
			// 210mm is 793px and 297mm is 1122px.
			"millimetres convert at 96 to the inch",
			`<svg width="210mm" height="297mm"></svg>`,
			"image/svg+xml", 793, 1122, false,
		},
		{
			"the other absolute units convert too: 1in is 96px, 72pt is 96px, 2pc is 32px",
			`<svg width="1in" height="72pt"></svg>`,
			"image/svg+xml", 96, 96, false,
		},
		{
			"centimetres and picas convert too: 2pc is 32px, 2.54cm is 96px",
			`<svg width="2pc" height="2.54cm"></svg>`,
			"image/svg+xml", 32, 96, false,
		},
		{
			"a percentage names no pixels",
			`<svg width="100%" height="100%"></svg>`,
			"image/svg+xml", 0, 0, false,
		},
		{
			"a viewBox alone names no pixels",
			`<svg viewBox="0 0 100 50"></svg>`,
			"image/svg+xml", 0, 0, false,
		},
		{
			// The size is read from the document only when its content type says SVG;
			// without it the body goes to the decoders, which know no SVG.
			"an SVG without its content type has no size",
			`<svg width="64" height="48"></svg>`,
			"", 0, 0, true,
		},
	}
	for _, c := range cases {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.contentType != "" {
				w.Header().Set("Content-Type", c.contentType)
			}
			w.Write([]byte(c.body))
		}))
		width, height, err := fetchImageSize(context.Background(), server.URL, http.DefaultClient)
		server.Close()
		if c.wantErr {
			if err == nil {
				t.Errorf("%s: expected an error, got %dx%d", c.name, width, height)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: unexpected error: %v", c.name, err)
			continue
		}
		if width != c.wantWidth || height != c.wantHeight {
			t.Errorf("%s: got %dx%d, want %dx%d", c.name, width, height, c.wantWidth, c.wantHeight)
		}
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
		name       string
		item       *gofeed.Item
		showsImage bool
		want       string
		wantHits   int
		wantErr    bool
	}{
		{
			// An image in the text is the post's only image, even when the feed also names
			// one and the article page names one too.
			"the image in the text is the post's only image",
			itemWithLink("/article", descriptionWithImage+enclosure), true, "", 0, false,
		},
		{
			"the feed's image comes before the article page",
			itemWithLink("/article", enclosure), false, "https://example.com/enclosure.png", 0, false,
		},
		{
			// The article page's og:image comes before the image in the item's HTML, because
			// feeds often put author avatars and site icons in it before the article's picture.
			"the og:image comes before the image in the item",
			itemWithLink("/article", descriptionWithImage), false, "https://example.com/og.png", 1, false,
		},
		{
			"the article page's og:image is used when the feed and the item name none",
			itemWithLink("/article", ""), false, "https://example.com/og.png", 1, false,
		},
		{
			// The image in the item's HTML is the last resort, used when the article page
			// cannot be read; the error still comes back, so the caller can log it.
			"the image in the item is the last resort",
			itemWithLink("/missing", descriptionWithImage), false, "https://example.com/desc.png", 0, true,
		},
		{
			// Without a link there is no article page to read, so the image in the item's
			// HTML is the only one left to pick.
			"the image in the item is used without a link",
			parse(t, `<rss version="2.0"><channel><title>Example</title>
<item><title>Item</title>`+descriptionWithImage+`</item>
</channel></rss>`).Items[0], false, "https://example.com/desc.png", 0, false,
		},
	}
	for _, c := range cases {
		articleHits = 0
		got, err := postImage(context.Background(), c.item, feedURL, c.showsImage, http.DefaultClient)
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
	got, err := postImage(context.Background(), noLink, feedURL, false, http.DefaultClient)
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
	if got := itemBody(&gofeed.Item{Description: "Summary", Content: "Content"}); got != "Summary" {
		t.Errorf("expected the summary, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Description: " ", Content: "Content"}); got != "Content" {
		t.Errorf("expected the content, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Description: "Title"}); got != "" {
		t.Errorf("a summary that repeats the title should be left out, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: " Title ", Description: "<p>  Title  </p>"}); got != "" {
		t.Errorf("the markup and the spaces around a repeated title should not keep it, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Description: `<p><img src="https://example.com/thumb.png" width="60" height="60" align="left" />Title</p><br clear="left" />`}); got != "" {
		t.Errorf("a summary that is a thumbnail and the title should be left out, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Content: "Title"}); got != "" {
		t.Errorf("content that repeats the title should be left out, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Description: "Title", Content: "<p>The article body</p>"}); got != "<p>The article body</p>" {
		t.Errorf("a summary that repeats the title should give way to fuller content, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Description: "Title", Content: "Title"}); got != "" {
		t.Errorf("a summary and content that both repeat the title should be left out, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "A  title", Description: "<p>A title</p>"}); got != "" {
		t.Errorf("whitespace inside a repeated title should not keep it, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Tom & Jerry", Description: "<p>Tom &amp; Jerry</p>"}); got != "" {
		t.Errorf("an entity in the title should be compared decoded, got %q", got)
	}
	if got := itemBody(&gofeed.Item{Title: "Title", Description: "<p>Title and more</p>"}); got != "<p>Title and more</p>" {
		t.Errorf("a summary that adds to the title should be kept, got %q", got)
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

func TestPostText(t *testing.T) {
	cases := []struct {
		name  string
		body  string
		max   int
		want  string
		image bool
	}{
		{"fits keeps the link", `<p>see <a href="https://example.com/">the page</a></p>`, 100, "see [the page](https://example.com/)", false},
		{"no limit keeps the link", `<p>see <a href="https://example.com/">the page</a> and more</p>`, 0, "see [the page](https://example.com/) and more", false},
		{"cut drops the link", `<p>see <a href="https://example.com/">the long page</a> and more</p>`, 14, "see the long…", false},
		{"cut escapes markdown", "tag_a tag_b *tag_c* tag_d", 12, `tag\_a tag\_b…`, false},
		{"blocks do not run together", "<p>one</p><p>two three four</p>", 9, "one two…", false},
		{"scripts are not text", "<script>var x</script><p>hello world again</p>", 12, "hello world…", false},
		{"fits shows the image", `<p>hi<img src="https://example.com/a.png" alt="a"></p>`, 100, "hi![a](https://example.com/a.png)", true},
		{"cut drops the image", `<p><img src="https://example.com/a.png">hello world again</p>`, 12, "hello world…", false},
	}
	for _, c := range cases {
		got, image, err := postText(c.body, c.max)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != c.want || image != c.image {
			t.Errorf("%s: got %q, %v; want %q, %v", c.name, got, image, c.want, c.image)
		}
	}
}

func TestAppendImage(t *testing.T) {
	cases := []struct {
		name   string
		text   string
		url    string
		width  int
		height int
		want   string
	}{
		{"no image keeps the text", "hello", "", 0, 0, "hello"},
		{"image alone when the text is empty", "", "https://example.com/a.png", 0, 0, "![](https://example.com/a.png)"},
		{"image below the text", "hello", "https://example.com/a.png", 0, 0, "hello\n\n![](https://example.com/a.png)"},
		{"blank text counts as empty", "  ", "https://example.com/a.png", 0, 0, "![](https://example.com/a.png)"},
		{"a space in the URL is encoded", "hello", "https://example.com/a b.png", 0, 0, "hello\n\n![](https://example.com/a%20b.png)"},
		{"parentheses in the URL are encoded", "hello", "https://example.com/a_(b).png", 0, 0, "hello\n\n![](https://example.com/a_%28b%29.png)"},
		{"the size is named after the URL", "hello", "https://example.com/a.png", 640, 480, "hello\n\n![](https://example.com/a.png =640x480)"},
		{"an unknown size leaves the size out", "hello", "https://example.com/a.png", 0, 480, "hello\n\n![](https://example.com/a.png)"},
	}
	for _, c := range cases {
		if got := appendImage(c.text, c.url, c.width, c.height); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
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

	feed, err := fetchFeed(context.Background(), server.URL+"/feed", true)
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
		if _, err := fetchFeed(context.Background(), server.URL+path, true); err == nil {
			t.Errorf("expected an error for %s", path)
		}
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

	if _, err := fetchFeed(context.Background(), server.URL+"/feed", false); err == nil {
		t.Error("expected an error when the feed URL is http and http is not allowed")
	}
	if hits != 0 {
		t.Errorf("expected no request to the http feed, got %d", hits)
	}

	feed, err := fetchFeed(context.Background(), server.URL+"/feed", true)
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
	if _, err := fetchFeed(context.Background(), server.URL+"/redirect", false); err == nil {
		t.Error("expected an error when a feed redirects to http and http is not allowed")
	}
	if feedHits != 0 {
		t.Errorf("expected no request to the http target, got %d", feedHits)
	}

	feed, err := fetchFeed(context.Background(), server.URL+"/redirect", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Items) != 3 {
		t.Fatalf("unexpected feed: %v", feed)
	}
}
