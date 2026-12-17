package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// testFetcher は普通のクライアントで記事ページを読む。テストのサーバーはループバックで
// 待ち受け、本番のクライアント（newArticleClient）はそこへ接続しないため。
func testFetcher() articleFetcher {
	return articleFetcher{client: http.DefaultClient, allowHTTP: true, userAgent: userAgent(), fetchPages: true}
}

// first は画像の候補の最初のもの。無ければ空。
func first(images []string) string {
	if len(images) == 0 {
		return ""
	}
	return images[0]
}

// shortRetryDelay は試行の間の待ちを短くし、リトライのテストが待たないようにする。
func shortRetryDelay(t *testing.T) {
	t.Helper()
	old := articleRetryDelay
	articleRetryDelay = time.Millisecond
	t.Cleanup(func() { articleRetryDelay = old })
}

// hangUpServer は、宣言より短い本文を送って接続を切るサーバー。クライアントからは、成功した
// 応答の本文が途中で切れたように見える。
func hangUpServer(t *testing.T, head string, hits *int) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			*hits++
		}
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
		conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 300\r\n\r\n" + head))
		conn.Close()
	}))
	t.Cleanup(server.Close)
	return server
}

func TestArticleFetcherFetch(t *testing.T) {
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
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	truncated := hangUpServer(t, "<html><head>", nil)

	cases := map[string]struct {
		image   string
		wantErr bool
	}{
		server.URL + "/article":  {image: "https://example.com/og.png"},
		server.URL + "/relative": {image: server.URL + "/img/og.png"},
		server.URL + "/plain":    {},
		// 404 は失敗で、画像の無いページではない
		server.URL + "/missing": {wantErr: true},
		// メタデータの前で切れた本文は失敗
		truncated.URL + "/article": {wantErr: true},
	}
	for pageURL, tc := range cases {
		page, err := testFetcher().fetch(context.Background(), pageURL, articleFetchAttempts)
		if first(page.images) != tc.image {
			t.Errorf("%s: got image %q, want %q", pageURL, first(page.images), tc.image)
		}
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: error = %v, want error: %v", pageURL, err, tc.wantErr)
		}
	}
	if gotUserAgent != userAgent() {
		t.Errorf("User-Agent = %q, want %q", gotUserAgent, userAgent())
	}
}

// 記事ページの Date ヘッダーは、og:image と同じ 1 回の取得で読む。
func TestArticleFetcherReadsTheDateHeader(t *testing.T) {
	want := "Sun, 13 Dec 2026 09:05:00 GMT"
	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.Header().Set("Date", want)
		w.Write([]byte(`<html><head><meta property="og:image" content="https://example.com/og.png"></head></html>`))
	}))
	defer server.Close()

	page, err := testFetcher().fetch(context.Background(), server.URL, articleFetchAttempts)
	if err != nil {
		t.Fatal(err)
	}
	if page.date != want || first(page.images) != "https://example.com/og.png" {
		t.Errorf("date %q, image %q; want %q and the og:image", page.date, first(page.images), want)
	}
	if hits != 1 {
		t.Errorf("hits = %d, want 1", hits)
	}
}

// errBody は持っている分を渡した後に失敗する。経路の途中で切れた応答の本文の代わり。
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
	if images, icon, err := articleMetadataInPage(strings.NewReader(plain), "https://example.com/a"); len(images) != 0 || icon != "" || err != nil {
		t.Errorf("plain page: images %q, icon %q, error %v; want all empty", images, icon, err)
	}
	if _, _, err := articleMetadataInPage(&errBody{data: "<html><head>"}, "https://example.com/a"); err == nil {
		t.Error("body cut short before the metadata: want an error, got none")
	}
	images, _, err := articleMetadataInPage(&errBody{data: `<html><head><meta property="og:image" content="https://example.com/og.png">`}, "https://example.com/a")
	if image := first(images); err != nil || image != "https://example.com/og.png" {
		t.Errorf("body cut short after the image: image %q, error %v; want the image and no error", image, err)
	}
}

func TestArticleMetadataInPageImage(t *testing.T) {
	for _, test := range []struct {
		name    string
		page    string
		pageURL string
		want    string
	}{
		{
			// ページの中の順ではなく、og:image を先にする
			"og:image comes before twitter:image",
			`<meta name="twitter:image" content="https://example.com/twitter.png"><meta property="og:image" content="https://example.com/og.png">`,
			"https://example.com/a", "https://example.com/og.png",
		},
		{
			"twitter:image is used without og:image",
			`<meta property="twitter:image" content="https://example.com/twitter.png">`,
			"https://example.com/a", "https://example.com/twitter.png",
		},
		{
			"name is accepted in place of property",
			`<meta name="og:image" content="https://example.com/og.png">`,
			"https://example.com/a", "https://example.com/og.png",
		},
		{
			// ページの URL から見た相対パス。フォルダの中のページなら、そのフォルダから解決する
			"a relative path resolves against the page",
			`<meta property="og:image" content="images/ogp.jpg">`,
			"https://example.com/saiyo/kokka1/page.html", "https://example.com/saiyo/kokka1/images/ogp.jpg",
		},
		{
			"a root path resolves against the site",
			`<meta name="twitter:image" content="/ogp.jpg">`,
			"https://example.com/saiyo/kokka1/page.html", "https://example.com/ogp.jpg",
		},
		{
			// base 要素があれば、ページの URL ではなく base の href から解決する
			"a base element changes where a relative path resolves",
			`<base href="/assets/"><meta property="og:image" content="ogp.jpg">`,
			"https://example.com/saiyo/page.html", "https://example.com/assets/ogp.jpg",
		},
		{
			"an empty og:image does not hide twitter:image",
			`<meta property="og:image" content=""><meta name="twitter:image" content="https://example.com/twitter.png">`,
			"https://example.com/a", "https://example.com/twitter.png",
		},
	} {
		images, _, err := articleMetadataInPage(strings.NewReader("<html><head>"+test.page+"</head></html>"), test.pageURL)
		if image := first(images); err != nil || image != test.want {
			t.Errorf("%s: image %q, error %v; want %q", test.name, image, err, test.want)
		}
	}
}

func TestArticleMetadataInPageIconUsesBase(t *testing.T) {
	_, icon, err := articleMetadataInPage(strings.NewReader(`<html><head><base href="https://cdn.example.com/site/"><link rel="icon" href="icon.png"></head></html>`), "https://example.com/a")
	if err != nil || icon != "https://cdn.example.com/site/icon.png" {
		t.Errorf("icon %q, error %v; want the icon resolved against the base", icon, err)
	}
}

// 期限より前に切れた試行の icon は残す。次の試行の前の待ちは期限で終わるが、それまでに読んだ
// icon を期限で捨ててはいけない。
func TestArticleFetcherKeepsIconWhenContextEnds(t *testing.T) {
	server := hangUpServer(t, `<html><head><link rel="icon" href="/icon.png">`, nil)

	// 待ちは既定のままにする。最初の試行が icon を読んで失敗し、2 回目の前の待ちが期限で
	// 終わらなければならない。
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()

	page, err := testFetcher().fetch(ctx, server.URL+"/article", articleFetchAttempts)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want the deadline", err)
	}
	if first(page.images) != "" {
		t.Errorf("image = %q, want none", first(page.images))
	}
	if page.icon != server.URL+"/icon.png" {
		t.Errorf("icon = %q, want the icon read before the deadline", page.icon)
	}
}

func TestArticleFetcherRetriesRateLimits(t *testing.T) {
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

	page, err := testFetcher().fetch(context.Background(), server.URL, articleFetchAttempts)
	if err != nil {
		t.Fatalf("fetch failed: %s", err)
	}
	if first(page.images) != "https://example.com/og.png" {
		t.Errorf("got %q, want the image of the page after the rate limits passed", first(page.images))
	}
	if hits != 3 {
		t.Errorf("hits = %d, want 3", hits)
	}
}

func TestArticleFetcherGivesUpAfterAttempts(t *testing.T) {
	shortRetryDelay(t)

	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	defer server.Close()

	if page, err := testFetcher().fetch(context.Background(), server.URL, articleFetchAttempts); err == nil {
		t.Errorf("expected an error from the server failures, got image %q", first(page.images))
	}
	if hits != articleFetchAttempts {
		t.Errorf("hits = %d, want %d", hits, articleFetchAttempts)
	}
}

// 429 を返したサイトは 1 回だけ読む。
func TestArticleFetcherReadsOnceWithOneAttempt(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	if _, err := testFetcher().fetch(t.Context(), server.URL, 1); err == nil {
		t.Fatal("fetch succeeded")
	}
	if requests != 1 {
		t.Errorf("%d requests, want 1", requests)
	}
}

func TestArticleBackoffDoubles(t *testing.T) {
	shortRetryDelay(t)

	for attempt, want := range []time.Duration{articleRetryDelay, 2 * articleRetryDelay, 4 * articleRetryDelay, 8 * articleRetryDelay} {
		if got := articleBackoff(attempt + 1); got != want {
			t.Errorf("articleBackoff(%d) = %s, want %s", attempt+1, got, want)
		}
	}
}

// 待ちが実際に伸びることを確かめる。最初の待ちより長いレート制限の窓を、早い試行で使い
// 切らないように。
func TestArticleFetcherWaitsLongerBetweenRetries(t *testing.T) {
	old := articleRetryDelay
	articleRetryDelay = 10 * time.Millisecond
	t.Cleanup(func() { articleRetryDelay = old })

	var hits int
	var stamps []time.Time
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		stamps = append(stamps, time.Now())
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	defer server.Close()

	if _, err := testFetcher().fetch(context.Background(), server.URL, articleFetchAttempts); err == nil {
		t.Fatal("expected an error from the server failures")
	}
	if hits != articleFetchAttempts {
		t.Fatalf("hits = %d, want %d", hits, articleFetchAttempts)
	}
	for i := 1; i < len(stamps); i++ {
		// i+1 回目の前の間隔は、articleBackoff(i) の待ちと失敗した要求の分
		if gap := stamps[i].Sub(stamps[i-1]); gap < articleBackoff(i) {
			t.Errorf("gap before attempt %d = %s, want at least %s", i+1, gap, articleBackoff(i))
		}
	}
}

// 試行の間の待ちが、すべての試行を articleFetchTimeout に収めることを確かめる。待ちと期限を
// どちらも既定の 10 分の 1 にし、比は本番と同じにする（1 秒の期限に 0.7 秒の待ち）。1 段
// 長い待ち（0.2・0.4・0.8 秒）だと、最後の試行の前に期限が来る。
func TestRetriesMakeEveryAttemptWithinTimeout(t *testing.T) {
	old := articleRetryDelay
	articleRetryDelay = time.Second / 10
	t.Cleanup(func() { articleRetryDelay = old })

	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), articleFetchTimeout/10)
	defer cancel()
	if _, err := testFetcher().fetch(ctx, server.URL, articleFetchAttempts); err == nil {
		t.Fatal("expected an error from the server failures")
	}
	if hits != articleFetchAttempts {
		t.Errorf("hits = %d, want all %d attempts before the deadline", hits, articleFetchAttempts)
	}
}

func TestArticleFetcherDoesNotRetryOtherStatuses(t *testing.T) {
	shortRetryDelay(t)

	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Error(w, "no", http.StatusForbidden)
	}))
	defer server.Close()

	if page, err := testFetcher().fetch(context.Background(), server.URL, articleFetchAttempts); err == nil {
		t.Errorf("expected an error, got image %q", first(page.images))
	}
	if hits != 1 {
		t.Errorf("hits = %d, want 1: a status that is neither 429 nor 5xx is not fetched again", hits)
	}
}

func TestArticleFetcherStopsRetryingWhenContextEnds(t *testing.T) {
	// 待ちは既定のままにする。待ちは最後まで続かず、期限で終わらなければならない。
	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	if _, err := testFetcher().fetch(ctx, server.URL, articleFetchAttempts); err == nil {
		t.Error("expected the cancelled fetch to fail, got no error")
	}
	if elapsed := time.Since(start); elapsed >= articleRetryDelay {
		t.Errorf("fetch took %s, want it to stop with the context well before the %s retry delay", elapsed, articleRetryDelay)
	}
	if hits != 1 {
		t.Errorf("hits = %d, want 1: a cancelled fetch is not made again", hits)
	}
}

func TestStatusErrors(t *testing.T) {
	for _, tt := range []struct {
		status        int
		wantTooMany   bool
		wantTransient bool
		wantRefusal   bool
	}{
		{http.StatusTooManyRequests, true, true, false},
		{http.StatusServiceUnavailable, false, true, false},
		{http.StatusBadGateway, false, true, false},
		{http.StatusUnauthorized, false, false, true},
		{http.StatusForbidden, false, false, true},
		{http.StatusNotFound, false, false, false},
	} {
		t.Run(fmt.Sprint(tt.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
			}))
			defer server.Close()
			_, err := testFetcher().fetch(t.Context(), server.URL, 1)
			if err == nil {
				t.Fatal("fetch succeeded")
			}
			if got := isTooManyRequests(err); got != tt.wantTooMany {
				t.Errorf("isTooManyRequests(%q) = %v, want %v", err, got, tt.wantTooMany)
			}
			if got := isRefusal(err); got != tt.wantRefusal {
				t.Errorf("isRefusal(%q) = %v, want %v", err, got, tt.wantRefusal)
			}
			if got := isTransient(err); got != tt.wantTransient {
				t.Errorf("isTransient(%q) = %v, want %v", err, got, tt.wantTransient)
			}
			// ログに出してきた文言を変えない
			if want := fmt.Sprintf("article page answered %d %s", tt.status, http.StatusText(tt.status)); err.Error() != want {
				t.Errorf("error %q, want %q", err, want)
			}
		})
	}
}

// 接続のエラーを実際に起こし、時間が経てば解消するものだけを isTransient が選ぶことを確かめる。
func TestIsTransientConnectionErrors(t *testing.T) {
	// 接続を受けてすぐ RST で切るサーバー
	reset, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reset.Close() })
	go func() {
		for {
			conn, err := reset.Accept()
			if err != nil {
				return
			}
			conn.(*net.TCPConn).SetLinger(0)
			conn.Close()
		}
	}()
	// 応答を返さないサーバー
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(slow.Close)
	// 自己署名の証明書のサーバー
	tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	tlsServer.Config.ErrorLog = log.New(io.Discard, "", 0)
	t.Cleanup(tlsServer.Close)
	// 待ち受けていないポート
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refusedURL := "http://" + closed.Addr().String() + "/"
	closed.Close()

	for _, tt := range []struct {
		name string
		url  string
		want bool
	}{
		{"connection refused", refusedURL, true},
		{"connection reset", "http://" + reset.Addr().String() + "/", true},
		{"timeout", slow.URL, true},
		{"domain that does not exist", "https://no-such-host.invalid/", false},
		{"certificate that does not verify", tlsServer.URL, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, tt.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = http.DefaultClient.Do(req)
			if err == nil {
				t.Fatal("request succeeded")
			}
			if got := isTransient(err); got != tt.want {
				t.Errorf("isTransient(%q) = %v, want %v", err, got, tt.want)
			}
		})
	}

	if !isTransient(&bodyCutError{err: errors.New("connection reset")}) {
		t.Error("a body cut short is transient")
	}
	if isTransient(errors.New("article page URL uses a disallowed scheme")) {
		t.Error("a refused scheme is not transient")
	}
}

func TestIsPublicAddress(t *testing.T) {
	public := []string{"8.8.8.8", "93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"}
	internal := []string{
		"127.0.0.1", "::1", "::ffff:127.0.0.1", // ループバック
		"10.0.0.5", "172.16.0.1", "192.168.1.1", "fc00::1", // プライベート
		"169.254.169.254", "fe80::1", // リンクローカル（クラウドのメタデータなど）
		"0.0.0.0", "::", // 未指定
		"224.0.0.1", "ff02::1", "255.255.255.255", // マルチキャストとブロードキャスト
		"100.64.0.1", "::ffff:100.64.0.1", // キャリアグレード NAT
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
