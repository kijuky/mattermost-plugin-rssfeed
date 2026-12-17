package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"golang.org/x/net/html"
)

// maxArticleBody は記事ページを読む上限。欲しいのは head の中のメタデータだけなので、
// 巨大なページを最後まで読まない。
const maxArticleBody = 1 << 20

// articleFetchTimeout は記事ページ 1 件の取得（リトライを含む）の上限。
// 遅いページ 1 つで、ほかの記事の投稿が待たされないようにする。
const articleFetchTimeout = 10 * time.Second

// articleFetchAttempts は、429・5xx・途中で切れた本文のときに記事ページを取り直す回数。
// どれも少し待てば通ることが多い。
const articleFetchAttempts = 4

// articleRetryDelay は最初のリトライの前の待ち。テストで短くするために var にしている。
var articleRetryDelay = time.Second

// articleBackoff は attempt 回目（1 から数える）が失敗した後の待ち。1 秒・2 秒・4 秒と倍に
// なり、合計 7 秒で articleFetchTimeout に収まる。数秒続くレート制限を、最後の試行より前に
// やり過ごすため。
func articleBackoff(attempt int) time.Duration {
	return articleRetryDelay << uint(attempt-1)
}

// articlePage は記事ページから読んだもの。
type articlePage struct {
	// images は記事ページが示す画像の URL。og:image、twitter:image の順で、書かれていない
	// ものは入らない
	images []string
	// icon は link rel="icon" などの URL
	icon string
	// date は応答の Date ヘッダー。フィードが時刻を持たない記事の時刻に使う
	date string
}

// articleFetcher は記事ページを取得する。記事のリンクはフィードの書き手が決められるので、
// 本番ではサーバーの内側の住所に届かないクライアントを使う（newArticleClient）。
type articleFetcher struct {
	client    *http.Client
	allowHTTP bool
	userAgent string
	// verifyImages が立っていれば、画像の候補を実際に取得し、有効なものだけを使う
	verifyImages bool
	// fetchPages が立っていなければ、記事ページを取得しない。画像はフィードのものだけを使う
	fetchPages bool
}

func newArticleFetcher(config *configuration) articleFetcher {
	return articleFetcher{
		client:       newArticleClient(config.AllowHTTP),
		allowHTTP:    config.AllowHTTP,
		userAgent:    config.fetchUserAgent(),
		verifyImages: config.VerifyImages,
		fetchPages:   config.fetchArticlePages(),
	}
}

// fetch は記事ページを最大 attempts 回読む。失敗しても、それまでに読めたもの（途中で切れた
// 本文の icon など）は返す。後の試行が icon を読む前に失敗しても、前の試行の icon は残す。
func (f articleFetcher) fetch(ctx context.Context, pageURL string, attempts int) (articlePage, error) {
	ctx, cancel := context.WithTimeout(ctx, articleFetchTimeout)
	defer cancel()

	var found articlePage
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
				return found, ctx.Err()
			case <-time.After(articleBackoff(attempt - 1)):
			}
		}
		page, err := f.fetchOnce(ctx, pageURL)
		if err == nil {
			return page, nil
		}
		lastErr = err
		if page.icon != "" {
			found.icon = page.icon
		}
		if !isTransient(err) {
			return found, err
		}
	}
	return found, lastErr
}

// fetchOnce は記事ページを 1 回読む。
func (f articleFetcher) fetchOnce(ctx context.Context, pageURL string) (articlePage, error) {
	parsedURL, err := url.Parse(pageURL)
	if err != nil || !isAllowedHTTPURL(parsedURL, f.allowHTTP) {
		return articlePage{}, errors.New("article page URL uses a disallowed scheme")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return articlePage{}, err
	}
	req.Header.Set("User-Agent", f.userAgent)

	resp, err := f.client.Do(req)
	if err != nil {
		return articlePage{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return articlePage{}, &statusError{status: resp.Status, code: resp.StatusCode}
	}

	// リダイレクトされたときは、相対 URL をたどり着いたページから解決する
	finalURL := pageURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	images, icon, err := articleMetadataInPage(resp.Body, finalURL)
	icon = upgradeHTTPToHTTPS(icon, f.allowHTTP)
	if !allowedURL(icon, f.allowHTTP) {
		icon = ""
	}
	page := articlePage{images: images, icon: icon, date: resp.Header.Get("Date")}
	if err != nil {
		return articlePage{icon: icon}, &bodyCutError{err: err}
	}
	return page, nil
}

// articleMetadataInPage は本文から画像と icon を探し、絶対 URL で返す。画像は og:image、
// twitter:image の順で、書かれているものだけを返す。相対 URL は、ページに base 要素があればその href から、無ければ
// pageURL から解決する。画像を見つける前に読み込みが失敗したときはエラーを返す。head が途中で
// 切れたページを「画像の無いページ」と取り違えると、画像の無い投稿が何の跡も残さないため。
// 画像を見つけた後の失敗は関係ないので捨てる。
func articleMetadataInPage(body io.Reader, pageURL string) ([]string, string, error) {
	tokenizer := html.NewTokenizer(io.LimitReader(body, maxArticleBody))
	var ogImage, twitterImage, icon, base string
	result := func(err error) ([]string, string, error) {
		baseURL := pageURL
		if base != "" {
			baseURL = absoluteURL(pageURL, base)
		}
		var images []string
		for _, image := range []string{ogImage, twitterImage} {
			if image != "" {
				images = append(images, absoluteURL(baseURL, image))
			}
		}
		if icon != "" {
			icon = absoluteURL(baseURL, icon)
		}
		if len(images) > 0 {
			err = nil
		}
		return images, icon, err
	}
	for {
		switch tokenizer.Next() {
		case html.ErrorToken:
			if err := tokenizer.Err(); err != nil && !errors.Is(err, io.EOF) {
				return result(err)
			}
			return result(nil)
		case html.StartTagToken, html.SelfClosingTagToken:
			token := tokenizer.Token()
			switch token.Data {
			case "meta":
				switch key, content := metaProperty(token); {
				case content == "":
				case key == "og:image" && ogImage == "":
					ogImage = content
				case key == "twitter:image" && twitterImage == "":
					twitterImage = content
				}
			case "link":
				if href := linkIcon(token); href != "" && icon == "" {
					icon = href
				}
			case "base":
				// 最初の base 要素だけが効く
				if href := attribute(token, "href"); href != "" && base == "" {
					base = href
				}
			}
		}
	}
}

// metaProperty は meta 要素の名前（小文字）と content を返す。名前は property に書く
// サイトも name に書くサイトもある。
func metaProperty(token html.Token) (string, string) {
	key, content := "", ""
	for _, attr := range token.Attr {
		switch attr.Key {
		case "property", "name":
			key = strings.ToLower(strings.TrimSpace(attr.Val))
		case "content":
			content = strings.TrimSpace(attr.Val)
		}
	}
	return key, content
}

// attribute は要素の name 属性の値を返す。
func attribute(token html.Token, name string) string {
	for _, attr := range token.Attr {
		if attr.Key == name {
			return strings.TrimSpace(attr.Val)
		}
	}
	return ""
}

// linkIcon はアイコンを指す link 要素の href を返す。
func linkIcon(token html.Token) string {
	rel, href := "", ""
	for _, attr := range token.Attr {
		switch attr.Key {
		case "rel":
			rel = strings.ToLower(attr.Val)
		case "href":
			href = attr.Val
		}
	}
	for _, value := range strings.Fields(rel) {
		if value == "icon" || value == "apple-touch-icon" || value == "mask-icon" {
			return href
		}
	}
	return ""
}

// imageCheckTimeout は画像 1 枚を確かめる上限。
const imageCheckTimeout = 10 * time.Second

// pickImage は candidates の順に、使う画像を選ぶ。verifyImages が立っていなければ最初の
// 候補を、立っていれば有効と判定した最初の候補を返す。rejected は無効と判定した候補と、その理由。
func (f articleFetcher) pickImage(ctx context.Context, candidates []string) (image string, rejected []error) {
	for _, candidate := range candidates {
		// http が許されていなければ、記事のリンクと同じく https に直す。投稿の画像は画像
		// プロキシが取りに行くので、http のままでは暗号化されない通信が残る
		candidate = upgradeHTTPToHTTPS(candidate, f.allowHTTP)
		if !allowedURL(candidate, f.allowHTTP) {
			continue
		}
		if !f.verifyImages {
			return candidate, rejected
		}
		err := f.checkImage(ctx, candidate)
		if err == nil {
			return candidate, rejected
		}
		rejected = append(rejected, fmt.Errorf("%s: %w", candidate, err))
	}
	return "", rejected
}

// checkImage は imageURL を取得し、有効な画像かを確かめる。2xx で Content-Type が image/
// なら有効。時間が経てば解消するエラー（isTransient）も有効とみなす。画像はあるはずで、
// 今たまたま取得できないだけだから。応答の本文は読まない。
func (f articleFetcher) checkImage(ctx context.Context, imageURL string) error {
	parsedURL, err := url.Parse(imageURL)
	if err != nil || !isAllowedHTTPURL(parsedURL, f.allowHTTP) {
		return errors.New("not an allowed http or https URL")
	}
	ctx, cancel := context.WithTimeout(ctx, imageCheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imageURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", f.userAgent)
	resp, err := f.client.Do(req)
	if err != nil {
		if isTransient(err) {
			return nil
		}
		return err
	}
	resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if isTransientStatus(resp.StatusCode) {
			return nil
		}
		return fmt.Errorf("answered %s", resp.Status)
	}
	contentType := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	if !strings.HasPrefix(contentType, "image/") {
		return fmt.Errorf("answered %q, not an image", contentType)
	}
	return nil
}

// statusError は、記事ページが 2xx 以外で答えたこと。
type statusError struct {
	status string
	code   int
}

func (e *statusError) Error() string {
	return "article page answered " + e.status
}

// isTooManyRequests は、err が記事ページの 429 かどうかを返す。
func isTooManyRequests(err error) bool {
	var statusErr *statusError
	return errors.As(err, &statusErr) && statusErr.code == http.StatusTooManyRequests
}

// bodyCutError は、記事ページの本文が途中で切れたこと。
type bodyCutError struct {
	err error
}

func (e *bodyCutError) Error() string {
	return "article page body was cut short: " + e.err.Error()
}

func (e *bodyCutError) Unwrap() error {
	return e.err
}

// isRefusal は、err がサイトに記事ページの取得を断られたこと（401、403）かを返す。404 と
// 違い、記事ごとではなくサイトの返事で、時間が経っても解消しない。
func isRefusal(err error) bool {
	var statusErr *statusError
	return errors.As(err, &statusErr) && (statusErr.code == http.StatusUnauthorized || statusErr.code == http.StatusForbidden)
}

// isTransientStatus は、時間が経てば解消する HTTP ステータスかを返す。429 は要求が多すぎる
// ことを、5xx はサーバーの障害を表し、どちらも後で取得し直せば通る。
func isTransientStatus(code int) bool {
	return code == http.StatusTooManyRequests || code >= 500
}

// isTransient は、err が時間が経てば解消するエラーかを返す。そうしたエラーで記事ページを
// 取得できなかった投稿は、後で取得し直す（imageBackfill）。そうでないエラーは、取得し直しても
// 結果が変わらない。
//
// 時間が経てば解消するもの：
//   - 429 と 5xx の応答
//   - タイムアウト
//   - 接続の拒否・切断（サーバーの停止や再起動の間に起きる）、相手やネットワークに届かない
//   - 応答の途中での切断（本文が途中で切れた、応答が返る前に接続が閉じた）
//   - 名前解決の一時的な失敗
//
// 解消しないもの：4xx の応答、存在しないドメイン、証明書の検証の失敗、許していないスキームや
// 公開されていない住所への接続、URL の誤り。
func isTransient(err error) bool {
	var statusErr *statusError
	if errors.As(err, &statusErr) {
		return isTransientStatus(statusErr.code)
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return !dnsErr.IsNotFound && (dnsErr.IsTemporary || dnsErr.IsTimeout)
	}
	var bodyCut *bodyCutError
	var netErr net.Error
	switch {
	case errors.As(err, &bodyCut),
		errors.Is(err, context.DeadlineExceeded),
		errors.As(err, &netErr) && netErr.Timeout(),
		errors.Is(err, syscall.ECONNREFUSED),
		errors.Is(err, syscall.ECONNRESET),
		errors.Is(err, syscall.ECONNABORTED),
		errors.Is(err, syscall.EHOSTUNREACH),
		errors.Is(err, syscall.ENETUNREACH),
		errors.Is(err, io.EOF),
		errors.Is(err, io.ErrUnexpectedEOF):
		return true
	}
	return false
}

// newArticleClient は、公開されていない住所には接続しない HTTP クライアントを返す。
// リダイレクト先も同じ確認を通るので、記事ページからサーバーの内側へ導かれることもない。
func newArticleClient(allowHTTP bool) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = publicDialContext
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if !isAllowedHTTPURL(req.URL, allowHTTP) {
				return errors.New("redirect uses a disallowed scheme")
			}
			return nil
		},
	}
}

// publicDialContext は addr を名前解決し、解決したすべての住所が公開のときだけ接続する。
// 名前ではなく解決した住所に接続するのは、2 回目の名前解決で別の住所を返される隙を作らない
// ため。
func publicDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	for _, ip := range ips {
		if !isPublicAddress(ip.IP) {
			return nil, fmt.Errorf("%s: %s is not a public address", host, ip.IP)
		}
	}

	var dialer net.Dialer
	var lastErr error
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.IP.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("%s: no address", host)
	}
	return nil, lastErr
}

// cgnat は RFC 6598 のキャリアグレード NAT の範囲。インターネットには出ないが、Tailscale
// などのメッシュネットワークが使うので、内側として扱う。
var cgnat = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// isPublicAddress は、インターネットから届く住所かどうかを返す。
func isPublicAddress(ip net.IP) bool {
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !cgnat.Contains(ip)
}

// isAllowedHTTPURL は、取得してよい URL かどうかを返す。http は AllowHTTP のときだけ。
func isAllowedHTTPURL(u *url.URL, allowHTTP bool) bool {
	if u == nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Scheme, "https") || (allowHTTP && strings.EqualFold(u.Scheme, "http"))
}

// allowedURL は isAllowedHTTPURL の文字列版。
func allowedURL(raw string, allowHTTP bool) bool {
	u, err := url.Parse(raw)
	return err == nil && isAllowedHTTPURL(u, allowHTTP)
}

// articleLink は、投稿のリンクと記事ページの取得に使う URL を返す。フィードの相対パスの
// リンク（防衛省など）は、そのままでは投稿のリンクにも取得先にもならないので、フィードの
// URL から解決する。
func articleLink(feedURL, link string, allowHTTP bool) string {
	if link == "" {
		return link
	}
	return upgradeHTTPToHTTPS(absoluteURL(feedURL, link), allowHTTP)
}

// upgradeHTTPToHTTPS は、http が許されていないとき、http の URL を https にする。記事の
// リンク、投稿の画像、サイトのアイコンに使う。https で配信しているのに http で書くフィードや
// ページがあり、そのままでは記事ページを読めず、画像やアイコンは暗号化されない通信で取りに
// 行かれる。http を許しているときは、それが選んだ形なので変えない。
func upgradeHTTPToHTTPS(link string, allowHTTP bool) string {
	if allowHTTP {
		return link
	}
	u, err := url.Parse(link)
	if err != nil || !strings.EqualFold(u.Scheme, "http") {
		return link
	}
	u.Scheme = "https"
	return u.String()
}

// absoluteURL は、ref をそれが書かれていたページ（またはフィード）の URL から解決する。
func absoluteURL(pageURL, ref string) string {
	base, err := url.Parse(pageURL)
	if err != nil {
		return ref
	}
	refURL, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return base.ResolveReference(refURL).String()
}
