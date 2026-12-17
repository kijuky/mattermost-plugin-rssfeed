package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/mmcdole/gofeed/v2"
)

func TestSelectPostMediaImage(t *testing.T) {
	var articleHits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/article":
			w.Write([]byte(`<html><head><meta property="og:image" content="https://example.com/og.png"><meta name="twitter:image" content="https://example.com/twitter.png"></head></html>`))
		case "/twitter":
			w.Write([]byte(`<html><head><meta name="twitter:image" content="https://example.com/twitter.png"></head></html>`))
		case "/plain":
			w.Write([]byte(`<html><head><title>no image</title></head></html>`))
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
		return itemsOf(parse(t, source))[0]
	}
	descriptionWithImage := `<description><![CDATA[<p><img src="https://example.com/desc.png" width="60" height="60" align="left" />Text</p>]]></description>`
	enclosure := `<enclosure url="https://example.com/enclosure.png" type="image/png" length="0"/>`

	contentWithImage := `<content:encoded xmlns:content="http://purl.org/rss/1.0/modules/content/"><![CDATA[<img src="/books/images/cover.jpeg" />]]></content:encoded>`

	cases := []struct {
		name          string
		item          *gofeed.Item
		want          string
		wantThumbnail bool
		wantHits      int
		wantErr       bool
	}{
		{
			"the feed image is preferred over the article page",
			itemWithLink("/article", descriptionWithImage+enclosure), "https://example.com/enclosure.png", true, 1, false,
		},
		{
			// 本文の画像は、サイトがサムネイルとして用意したものかは分からない
			"the og:image is preferred over the image in the item's text",
			itemWithLink("/article", descriptionWithImage), "https://example.com/og.png", true, 1, false,
		},
		{
			"the twitter:image is used when the page has no og:image",
			itemWithLink("/twitter", descriptionWithImage), "https://example.com/twitter.png", true, 1, false,
		},
		{
			"the image in the item's text is used when the page names none",
			itemWithLink("/plain", descriptionWithImage), "https://example.com/desc.png", false, 1, false,
		},
		{
			// 全文（content）を要約より先に見る。相対パスはフィードの URL から解決する
			"the image in the content comes before the one in the description",
			itemWithLink("/plain", descriptionWithImage+contentWithImage), "https://example.com/books/images/cover.jpeg", false, 1, false,
		},
		{
			// 記事ページを読めなくても本文の画像は使える。ログのためにエラーを返す
			"the image in the item's text is used when the article page cannot be read",
			itemWithLink("/missing", descriptionWithImage), "https://example.com/desc.png", false, 0, true,
		},
		{
			"no image when nothing names one",
			itemWithLink("/plain", ""), "", false, 1, false,
		},
		{
			"the image in the item's text is used without a link",
			itemsOf(parse(t, `<rss version="2.0"><channel><title>Example</title>
<item><title>Item</title>`+descriptionWithImage+`</item>
</channel></rss>`))[0], "https://example.com/desc.png", false, 0, false,
		},
	}
	for _, c := range cases {
		articleHits = 0
		media, err := selectPostMedia(context.Background(), testFetcher(), c.item, feedURL, feedURL, articleFetchAttempts)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: error = %v, wantErr %t", c.name, err, c.wantErr)
		}
		if media.image != c.want || media.thumbnail != c.wantThumbnail {
			t.Errorf("%s: got %q (thumbnail %t), want %q (thumbnail %t)", c.name, media.image, media.thumbnail, c.want, c.wantThumbnail)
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
	item := itemsOf(parse(t, rss1Feed))[0]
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
		if got := thumbnailURL(itemsOf(parse(t, source))[0], "https://example.com/feed.xml"); got != "https://example.com/thumb.png" {
			t.Errorf("%s: unexpected thumbnail %q", name, got)
		}
	}

	if got := thumbnailURL(itemsOf(parse(t, rss1Feed))[0], "https://example.com/feed.xml"); got != "" {
		t.Errorf("expected no thumbnail, got %q", got)
	}

	// 名前が画像を言わない拡張要素は、本文が画像の URL に見えても別のものを持っている
	noImage := `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns="http://purl.org/rss/1.0/" xmlns:other="http://example.com/ext#">
<channel rdf:about="https://example.com/"><title>Example</title><link>https://example.com/</link></channel>
<item rdf:about="https://example.com/1"><title>Item</title><link>https://example.com/1</link><other:link>https://example.com/thumb.png</other:link></item>
</rdf:RDF>`
	if got := thumbnailURL(itemsOf(parse(t, noImage))[0], "https://example.com/feed.xml"); got != "" {
		t.Errorf("expected no thumbnail, got %q", got)
	}
}

// imageServer は、パスごとに決まった答えを返す画像のサーバー。
func imageServer(t *testing.T, hits *[]string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*hits = append(*hits, r.URL.Path)
		switch r.URL.Path {
		case "/ok.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte("png"))
		case "/page.html":
			// 画像の代わりに 200 で HTML を返すサイトもある
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<html></html>"))
		case "/limited.png":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/down.png":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/article":
			w.Write([]byte(`<html><head><meta property="og:image" content="/missing.png"><meta name="twitter:image" content="/ok.png"></head></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestPickImage(t *testing.T) {
	var hits []string
	server := imageServer(t, &hits)
	verifying := testFetcher()
	verifying.verifyImages = true

	for _, test := range []struct {
		name         string
		fetcher      articleFetcher
		candidates   []string
		want         string
		wantHits     []string
		wantRejected int
	}{
		{
			"without verifying, the first candidate is used as it is",
			testFetcher(), []string{"", "/missing.png", "/ok.png"},
			"/missing.png", nil, 0,
		},
		{
			"an image that answers 404 is skipped",
			verifying, []string{"", "/missing.png", "/ok.png"},
			"/ok.png", []string{"/missing.png", "/ok.png"}, 1,
		},
		{
			"a page that is not an image is skipped",
			verifying, []string{"/page.html", "/ok.png"},
			"/ok.png", []string{"/page.html", "/ok.png"}, 1,
		},
		{
			// 画像のサーバーが要求の多さを断っただけで、画像はある
			"an image that answers 429 is used",
			verifying, []string{"/limited.png", "/ok.png"},
			"/limited.png", []string{"/limited.png"}, 0,
		},
		{
			"an image that answers 5xx is used",
			verifying, []string{"/down.png", "/ok.png"},
			"/down.png", []string{"/down.png"}, 0,
		},
		{
			"no image when none opens",
			verifying, []string{"/missing.png", "/page.html"},
			"", []string{"/missing.png", "/page.html"}, 2,
		},
	} {
		hits = nil
		candidates := []string{}
		for _, candidate := range test.candidates {
			if candidate != "" {
				candidate = server.URL + candidate
			}
			candidates = append(candidates, candidate)
		}
		want := ""
		if test.want != "" {
			want = server.URL + test.want
		}
		image, rejected := test.fetcher.pickImage(t.Context(), candidates)
		if image != want {
			t.Errorf("%s: got %q, want %q", test.name, image, want)
		}
		if !slices.Equal(hits, test.wantHits) {
			t.Errorf("%s: requested %q, want %q", test.name, hits, test.wantHits)
		}
		if len(rejected) != test.wantRejected {
			t.Errorf("%s: rejected %v, want %d", test.name, rejected, test.wantRejected)
		}
	}
}

// http が許されていなければ、画像の http の URL は https に直して使う。投稿の画像は画像
// プロキシが取りに行くので、http のままでは暗号化されない通信が残る。
func TestPickImageUpgradesHTTP(t *testing.T) {
	fetcher := testFetcher()
	fetcher.allowHTTP = false
	for _, test := range []struct {
		name       string
		candidates []string
		want       string
	}{
		{"http is upgraded", []string{"http://www.oreilly.co.jp/books/images/a.jpeg"}, "https://www.oreilly.co.jp/books/images/a.jpeg"},
		{"https is kept", []string{"https://example.com/a.png"}, "https://example.com/a.png"},
		{"a URL that is not http or https is skipped", []string{"data:image/png;base64,AAAA", "https://example.com/a.png"}, "https://example.com/a.png"},
	} {
		if got, _ := fetcher.pickImage(t.Context(), test.candidates); got != test.want {
			t.Errorf("%s: got %q, want %q", test.name, got, test.want)
		}
	}
	fetcher.allowHTTP = true
	if got, _ := fetcher.pickImage(t.Context(), []string{"http://example.com/a.png"}); got != "http://example.com/a.png" {
		t.Errorf("http should be kept when http is allowed, got %q", got)
	}
}

// http が許されていなければ、サイトのアイコンも https に直す。
func TestFeedIconURLUpgradesHTTP(t *testing.T) {
	if got := feedIconURL("http://www.oreilly.co.jp/catalog/soon.html", false); got != "https://www.oreilly.co.jp/favicon.ico" {
		t.Errorf("got %q", got)
	}
	if got := feedIconURL("http://example.com/", true); got != "http://example.com/favicon.ico" {
		t.Errorf("got %q", got)
	}
}

// VerifyImages がオンなら、フィードの画像が無効なら og:image、それも無効なら
// twitter:image に移る。
func TestSelectPostMediaVerifiesImages(t *testing.T) {
	var hits []string
	server := imageServer(t, &hits)
	fetcher := testFetcher()
	fetcher.verifyImages = true

	item := itemsOf(parse(t, `<rss version="2.0"><channel><title>Example</title>
<item><title>Item</title><link>`+server.URL+`/article</link><enclosure url="`+server.URL+`/feed-missing.png" type="image/png" length="0"/></item>
</channel></rss>`))[0]
	media, err := selectPostMedia(t.Context(), fetcher, item, server.URL+"/feed.xml", server.URL, articleFetchAttempts)
	if err != nil {
		t.Fatalf("selectPostMedia failed: %s", err)
	}
	if media.image != server.URL+"/ok.png" {
		t.Errorf("got %q, want the twitter:image", media.image)
	}
	if len(media.rejectedImages) != 2 {
		t.Errorf("rejected %v, want the feed image and the og:image", media.rejectedImages)
	}
}

// 画像の検証で、時間が経てば解消するエラーは有効とみなし、解消しないエラーは次の候補へ進む。
func TestPickImageTransientErrors(t *testing.T) {
	var hits []string
	server := imageServer(t, &hits)
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := "http://" + closed.Addr().String() + "/image.png"
	closed.Close()
	fetcher := testFetcher()
	fetcher.verifyImages = true

	if image, rejected := fetcher.pickImage(t.Context(), []string{refused, server.URL + "/ok.png"}); image != refused || len(rejected) != 0 {
		t.Errorf("connection refused: got %q, rejected %v; want the refused image as valid", image, rejected)
	}
	if image, rejected := fetcher.pickImage(t.Context(), []string{"https://no-such-host.invalid/image.png", server.URL + "/ok.png"}); image != server.URL+"/ok.png" || len(rejected) != 1 {
		t.Errorf("domain that does not exist: got %q, rejected %v; want the next candidate", image, rejected)
	}
}

// 記事ページが時間が経てば解消するエラーを返したら、画像なしで投稿してバックフィルに回す。
// 解消しないエラーなら回さない。待機時間を設定するのは 429 だけ。
func TestReadArticleDefersTransientErrors(t *testing.T) {
	for _, tt := range []struct {
		status       int
		wantDeferred bool
		wantLimited  bool
	}{
		{http.StatusTooManyRequests, true, true},
		{http.StatusServiceUnavailable, true, false},
		{http.StatusNotFound, false, false},
	} {
		t.Run(fmt.Sprint(tt.status), func(t *testing.T) {
			shortRetryDelay(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
			}))
			defer server.Close()
			p := &RSSFeedPlugin{pacer: newHostPacer()}
			item := &gofeed.Item{Link: server.URL + "/article"}

			_, host, deferred, err := p.readArticle(t.Context(), testFetcher(), item, server.URL+"/feed.xml", server.URL)
			if err == nil {
				t.Fatal("readArticle succeeded")
			}
			if deferred != tt.wantDeferred {
				t.Errorf("deferred = %t, want %t", deferred, tt.wantDeferred)
			}
			if _, _, ok := p.pacer.reserve(host, time.Now()); ok == tt.wantLimited {
				t.Errorf("the host can be fetched again: %t, want %t", ok, !tt.wantLimited)
			}
		})
	}
}

// 設定で記事ページを取得しないなら、記事ページに要求を出さず、バックフィルにも回さない。
func TestReadArticleWithoutFetchingPages(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	p := &RSSFeedPlugin{pacer: newHostPacer()}
	fetcher := testFetcher()
	fetcher.fetchPages = false
	item := itemsOf(parse(t, `<rss version="2.0"><channel><title>Example</title>
<item><title>Item</title><link>`+server.URL+`/article</link><enclosure url="https://example.com/feed.png" type="image/png" length="0"/></item>
</channel></rss>`))[0]

	media, host, deferred, err := p.readArticle(t.Context(), fetcher, item, server.URL+"/feed.xml", server.URL)
	if err != nil || deferred || host != "" || requests != 0 {
		t.Errorf("err %v, deferred %t, host %q, requests %d; want no request and nothing deferred", err, deferred, host, requests)
	}
	if media.image != "https://example.com/feed.png" {
		t.Errorf("image %q, want the feed image", media.image)
	}
	if media.icon != server.URL+"/favicon.ico" {
		t.Errorf("icon %q, want the site's favicon", media.icon)
	}
}
