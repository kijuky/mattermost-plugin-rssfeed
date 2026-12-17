package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mmcdole/gofeed"
)

func TestSelectPostMediaImage(t *testing.T) {
	var articleHits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/article":
			w.Write([]byte(`<html><head><meta property="og:image" content="https://example.com/og.png"><meta name="twitter:image" content="https://example.com/twitter.png"></head></html>`))
		case "/twitter":
			w.Write([]byte(`<html><head><meta name="twitter:image" content="https://example.com/twitter.png"></head></html>`))
		default:
			http.NotFound(w, r)
			return
		}
		articleHits++
	}))
	defer server.Close()

	feedURL := "https://example.com/feed.xml"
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
			"the feed image is preferred over the article page",
			itemWithLink("/article", descriptionWithImage+enclosure), "https://example.com/enclosure.png", 1, false,
		},
		{
			// 項目の HTML の画像は使わない。フィードは記事の写真より前に著者のアバターや
			// サイトのアイコンを置くことが多い
			"the og:image is used when the feed names no image",
			itemWithLink("/article", descriptionWithImage), "https://example.com/og.png", 1, false,
		},
		{
			"the twitter:image is used when the page has no og:image",
			itemWithLink("/twitter", ""), "https://example.com/twitter.png", 1, false,
		},
		{
			// 記事ページを読めなければ画像は無い。ログのためにエラーを返す
			"no image when the article page cannot be read",
			itemWithLink("/missing", descriptionWithImage), "", 0, true,
		},
		{
			"no image without a feed image and a link",
			parse(t, `<rss version="2.0"><channel><title>Example</title>
<item><title>Item</title>`+descriptionWithImage+`</item>
</channel></rss>`).Items[0], "", 0, false,
		},
	}
	for _, c := range cases {
		articleHits = 0
		media, err := selectPostMedia(context.Background(), testFetcher(), c.item, feedURL, feedURL, articleFetchAttempts)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: error = %v, wantErr %t", c.name, err, c.wantErr)
		}
		if media.image != c.want {
			t.Errorf("%s: got %q, want %q", c.name, media.image, c.want)
		}
		if articleHits != c.wantHits {
			t.Errorf("%s: article page requests = %d, want %d", c.name, articleHits, c.wantHits)
		}
	}
}

// attempts が 0 なら記事ページを読まない。
func TestSelectPostMediaWithoutAttemptsDoesNotFetch(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
	}))
	defer server.Close()
	item := parse(t, rss1Feed).Items[0]
	item.Link = server.URL + "/article"
	media, err := selectPostMedia(t.Context(), testFetcher(), item, server.URL+"/feed.xml", server.URL, 0)
	if err != nil || media.image != "" || requests != 0 {
		t.Errorf("image %q, err %v, requests %d; want \"\", nil, 0", media.image, err, requests)
	}
	if media.icon != server.URL+"/favicon.ico" {
		t.Errorf("icon = %q, want the site's favicon", media.icon)
	}
}

// メタデータの前で切れた本文は 429 や 5xx と同じく取り直す。切れる前に読めたもの（ここでは
// icon）は、フィードのものに戻さずに使う。
func TestSelectPostMediaKeepsIconWhenBodyCutShort(t *testing.T) {
	shortRetryDelay(t)
	var hits int
	server := hangUpServer(t, `<html><head><link rel="icon" href="/icon.png">`, &hits)

	item := &gofeed.Item{Link: server.URL + "/article"}
	media, err := selectPostMedia(context.Background(), testFetcher(), item, "https://example.com/feed.xml", "https://example.com/feed.xml", articleFetchAttempts)
	if err == nil {
		t.Error("a body cut short before the metadata: want an error, got none")
	}
	if media.image != "" {
		t.Errorf("image = %q, want none", media.image)
	}
	if media.icon != server.URL+"/icon.png" {
		t.Errorf("icon = %q, want the icon read before the cut", media.icon)
	}
	if hits != articleFetchAttempts {
		t.Errorf("hits = %d, want %d retries of the cut body", hits, articleFetchAttempts)
	}
}

func TestSelectPostMediaRefusesInternalAddresses(t *testing.T) {
	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Write([]byte(`<html><head><meta property="og:image" content="https://example.com/og.png"></head></html>`))
	}))
	defer server.Close()

	// 項目のリンクがサーバーの内側を指すように、ループバックを指す。本番のクライアントは
	// そこへ接続しない。
	item := &gofeed.Item{Link: server.URL}
	fetcher := newArticleFetcher(&configuration{AllowHTTP: true})
	media, err := selectPostMedia(context.Background(), fetcher, item, "https://example.com/feed.xml", "https://example.com/", articleFetchAttempts)
	if media.image != "" {
		t.Errorf("image = %q, want no image from an internal address", media.image)
	}
	if err == nil {
		t.Errorf("expected an error from the refused address")
	}
	if hits != 0 {
		t.Errorf("expected no request to the internal address, got %d", hits)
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

	// 名前が画像を言わない拡張要素は、本文が画像の URL に見えても別のものを持っている
	noImage := `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns="http://purl.org/rss/1.0/" xmlns:other="http://example.com/ext#">
<channel rdf:about="https://example.com/"><title>Example</title><link>https://example.com/</link></channel>
<item rdf:about="https://example.com/1"><title>Item</title><link>https://example.com/1</link><other:link>https://example.com/thumb.png</other:link></item>
</rdf:RDF>`
	if got := thumbnailURL(parse(t, noImage).Items[0], "https://example.com/feed.xml"); got != "" {
		t.Errorf("expected no thumbnail, got %q", got)
	}
}
