package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	html2md "github.com/JohannesKaufmann/html-to-markdown/v2"
	"github.com/mmcdole/gofeed"
	ext "github.com/mmcdole/gofeed/extensions"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// maxSeen limits how many keys are kept for items that are no longer in the feed
const maxSeen = 500

// userAgent identifies the plugin to the sites it fetches, in the usual
// Product/Version (comment) form. Go does not send a User-Agent by default and some
// sites (e.g. Wikimedia) reject such requests with 403. It is the default; the
// UserAgent setting replaces it for every outbound request (see configuration.fetchUserAgent).
func userAgent() string {
	return manifest.ID + "/" + manifest.Version + " (+https://github.com/kijuky/mattermost-plugin-rssfeed)"
}

// httpRefusedError explains that plain http feeds are refused while the System Console
// setting AllowHTTP is off.
func httpRefusedError() error {
	return errors.New(`feeds over http are not accepted; use an https URL, or check "Accept feed URLs that use http" in the RSSFeed plugin settings`)
}

// fetchFeed downloads and parses a feed. Plain http is refused unless allowHTTP is set,
// both for the feed URL itself and for every redirect target, so that an https URL cannot
// lead to an unencrypted feed. Subscriptions that were registered over http stop being
// read while http is refused.
func fetchFeed(ctx context.Context, feedURL string, allowHTTP bool, userAgent string) (*gofeed.Feed, error) {
	if !allowHTTP {
		if u, err := url.Parse(feedURL); err == nil && u.Scheme == "http" {
			return nil, httpRefusedError()
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)

	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme == "http" && !allowHTTP {
				return fmt.Errorf("redirect to http is not accepted: %s", req.URL)
			}
			return nil
		},
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, gofeed.HTTPError{
			StatusCode: resp.StatusCode,
			Status:     resp.Status,
		}
	}

	return newFeedParser().Parse(resp.Body)
}

// newFeedParser returns the parser the plugin uses for feeds. It turns off gofeed's fallback
// that lifts the first image out of an item's HTML into item.Image, because the plugin picks
// the image itself in order (see postImage), and a lifted image would jump ahead of the
// article page's og:image.
func newFeedParser() *gofeed.Parser {
	parser := gofeed.NewParser()
	parser.RSSTranslator = &gofeed.DefaultRSSTranslator{DisableContentImageScan: true}
	return parser
}

// itemKey identifies an item within a feed. The GUID is optional in RSS 2.0 and does not
// exist in RSS 1.0, so fall back to the link, then to the title and date.
func itemKey(item *gofeed.Item) string {
	if item.GUID != "" {
		return "guid:" + item.GUID
	}
	if item.Link != "" {
		return "link:" + item.Link
	}
	return "title:" + item.Title + "\n" + item.Published
}

// newItems returns the items of the feed whose keys are not in seen, in feed order
func newItems(seen []string, feed *gofeed.Feed) []*gofeed.Item {
	known := map[string]bool{}
	for _, key := range seen {
		known[key] = true
	}

	items := []*gofeed.Item{}
	for _, item := range feed.Items {
		key := itemKey(item)
		if !known[key] {
			known[key] = true
			items = append(items, item)
		}
	}
	return items
}

// mergeSeen adds the keys of the feed to seen. Items can leave a feed and come back, so old
// keys are kept, up to maxSeen keys beyond the feed itself.
func mergeSeen(seen []string, feed *gofeed.Feed) []string {
	keys := []string{}
	for _, item := range newItems(nil, feed) {
		keys = append(keys, itemKey(item))
	}

	current := map[string]bool{}
	for _, key := range keys {
		current[key] = true
	}

	limit := len(keys) + maxSeen
	for _, key := range seen {
		if len(keys) >= limit {
			break
		}
		if !current[key] {
			keys = append(keys, key)
		}
	}
	return keys
}

// markPosted adds the keys of the items whose posts were created to seen, so that only
// those items count as handled. An item whose post failed stays out of seen and is
// therefore tried again on the next fetch. Every handled item still in the current feed
// remains in seen; keys for items no longer in the feed are kept up to maxSeen.
func markPosted(seen []string, posted []string, feed *gofeed.Feed) []string {
	keys := []string{}
	known := map[string]bool{}
	for _, key := range posted {
		if known[key] {
			continue
		}
		keys = append(keys, key)
		known[key] = true
	}

	current := map[string]bool{}
	if feed != nil {
		for _, item := range feed.Items {
			current[itemKey(item)] = true
		}
	}
	oldKeys := 0
	for _, key := range seen {
		if known[key] {
			continue
		}
		if !current[key] {
			if oldKeys >= maxSeen {
				continue
			}
			oldKeys++
		}
		known[key] = true
		keys = append(keys, key)
	}
	return keys
}

// itemTime returns when the item was published, or nil when the feed does not say
func itemTime(item *gofeed.Item) *time.Time {
	if item.PublishedParsed != nil {
		return item.PublishedParsed
	}
	return item.UpdatedParsed
}

// feedIconURL returns the conventional root favicon URL for the site's feed link.
func feedIconURL(feedLink string, allowHTTP bool) string {
	u, err := url.Parse(feedLink)
	if err != nil || !isAllowedHTTPURL(u, allowHTTP) {
		return ""
	}
	u.Path = "/favicon.ico"
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func isAllowedHTTPURL(u *url.URL, allowHTTP bool) bool {
	if u == nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Scheme, "https") || (allowHTTP && strings.EqualFold(u.Scheme, "http"))
}

// upgradeHTTPToHTTPS rewrites an http article URL to https, but only when http is not
// allowed (AllowHTTP off). Some feeds link to their article pages over http even though the
// site serves them over https. Left as-is, such a link is posted as a plain http link and the
// article page is skipped by the https-only fetch gate, so no thumbnail is ever read. Upgrading
// the scheme makes both the posted link and the article fetch use https. When AllowHTTP is on,
// http is an explicit choice, so the link is left untouched.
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

// articleLink prepares an item's link for posting and for the article page fetch. A feed may
// link to its articles with a path relative to the feed, which is neither postable as a link
// nor fetchable (it parses without a scheme, so the https-only gate refuses it). The link is
// therefore made absolute against the feed URL, and then upgraded to https when http is not
// allowed (see upgradeHTTPToHTTPS). An absolute link only goes through the scheme upgrade, so
// its form is unchanged otherwise.
func articleLink(feedURL, link string, allowHTTP bool) string {
	if link == "" {
		return link
	}
	return upgradeHTTPToHTTPS(absoluteURL(feedURL, link), allowHTTP)
}

// itemDate returns the item's publication date and time. The response Date header is used when
// the feed only gives a date or gives no publication date.
func itemDate(item *gofeed.Item) string {
	return itemDateWithResponseDate(item, "")
}

func itemDateWithResponseDate(item *gofeed.Item, responseDate string) string {
	parsed, raw := item.PublishedParsed, item.Published
	if parsed == nil {
		parsed, raw = item.UpdatedParsed, item.Updated
	}
	if parsed == nil || !feedHasClock(raw) {
		responseTime, err := http.ParseTime(responseDate)
		if err != nil {
			return ""
		}
		parsed, raw = &responseTime, responseDate
	}
	if parsed == nil {
		return ""
	}
	when := parsed.UTC()
	if !feedHasClock(raw) {
		return ""
	}
	return when.Format("2006-01-02 15:04") + " Z"
}

var feedClock = regexp.MustCompile(`\d{1,2}:\d{2}`)

func feedHasClock(raw string) bool {
	return feedClock.MatchString(raw)
}

func feedItemHasClock(item *gofeed.Item) bool {
	if item.PublishedParsed != nil {
		return feedHasClock(item.Published)
	}
	return item.UpdatedParsed != nil && feedHasClock(item.Updated)
}

// chronological returns the items oldest first. Feeds usually list the newest item first,
// so without dates on every item, reverse the feed order.
func chronological(items []*gofeed.Item) []*gofeed.Item {
	sorted := slices.Clone(items)
	slices.Reverse(sorted)

	for _, item := range sorted {
		if itemTime(item) == nil {
			return sorted
		}
	}

	slices.SortStableFunc(sorted, func(a, b *gofeed.Item) int {
		return itemTime(a).Compare(*itemTime(b))
	})
	return sorted
}

// thumbnailURL returns the URL of the thumbnail the feed defines for the item as an absolute
// URL, or "" when the feed defines none. Feeds may give the image as a path on their own site,
// and Mattermost has no way to tell where such a path lives, so resolve it against the URL the
// feed was fetched from.
func thumbnailURL(item *gofeed.Item, feedURL string) string {
	image := feedImage(item)
	if image == "" {
		return ""
	}
	return absoluteURL(feedURL, image)
}

// bodyImageURL returns the URL of the first image in the item's own HTML as an absolute URL,
// or "" when it has none. postImage tries this last, because feeds often put author avatars
// and site icons in the HTML before the article's picture.
func bodyImageURL(item *gofeed.Item, feedURL string) string {
	// The parser leaves images in the item's HTML where they are (see newFeedParser), so
	// find the first one here; Atom entries often carry the image in the content.
	for _, body := range []string{item.Content, item.Description} {
		if url := firstImage(body); url != "" {
			return absoluteURL(feedURL, url)
		}
	}
	return ""
}

// imageHints are fragments of extension element names that suggest the element holds an
// image URL. Feeds name image elements differently and under namespaces of their own, so
// match the name instead of listing the sites. A thumbnail is the feed's own image for the
// item, so elements named like a thumbnail come before the other image elements.
var imageHints = []string{"thumb", "imag", "img"}

// feedImage returns the URL of the image the feed defines for the item, or "" when it has
// none: the first extension element whose name says image, then the image gofeed finds itself
func feedImage(item *gofeed.Item) string {
	for _, hint := range imageHints {
		if url := extensionImage(item.Extensions, hint); url != "" {
			return url
		}
	}
	if item.Image != nil {
		return item.Image.URL
	}
	return ""
}

// firstImage returns the src of the first img element in the HTML, or "" when it has none
func firstImage(body string) string {
	tokenizer := html.NewTokenizer(strings.NewReader(body))
	for {
		switch tokenizer.Next() {
		case html.ErrorToken:
			return ""
		case html.StartTagToken, html.SelfClosingTagToken:
			token := tokenizer.Token()
			if token.Data != "img" {
				continue
			}
			for _, attr := range token.Attr {
				if attr.Key == "src" && attr.Val != "" {
					return attr.Val
				}
			}
		}
	}
}

// extensionImage returns the URL of the first extension element whose name holds hint, or
// "" when it has none. Extensions live under the namespace prefix the feed declares, which
// differs between feeds, so walk every prefix and element name in sorted order, children
// included, to keep the result independent of Go's random map iteration.
func extensionImage(extensions ext.Extensions, hint string) string {
	for _, prefix := range slices.Sorted(maps.Keys(extensions)) {
		if url := elementsImage(extensions[prefix], hint); url != "" {
			return url
		}
	}
	return ""
}

// elementsImage returns the URL of the first element, or of one of its children, whose name
// holds hint, or "" when it has none
func elementsImage(elements map[string][]ext.Extension, hint string) string {
	for _, name := range slices.Sorted(maps.Keys(elements)) {
		for _, element := range elements[name] {
			if strings.Contains(strings.ToLower(name), hint) {
				if url := imageURL(element); url != "" {
					return url
				}
			}
			if url := elementsImage(element.Children, hint); url != "" {
				return url
			}
		}
	}
	return ""
}

// imageURL returns the URL an extension element holds, in its url attribute or as its text
func imageURL(element ext.Extension) string {
	if url := element.Attrs["url"]; url != "" {
		return url
	}
	return element.Value
}

// maxOGImageBody limits how much of an article page is read for its metadata in the head.
const maxOGImageBody = 1 << 20

// ogImageTimeout bounds a single article page fetch, so one slow page cannot use up the whole
// time a feed gets
const ogImageTimeout = 10 * time.Second

// ogImageAttempts is how many times an article page is fetched when the site answers with 429
// or 5xx, or when its body is cut short partway through, because those answers usually pass
// after a moment. The pauses between the attempts grow (see ogImageBackoff), so a rate-limit
// window that lasts a few seconds passes within the attempts instead of ending them all with
// a 429.
const ogImageAttempts = 4

// ogImageRetryDelay is the pause before the first retry of an attempt that answered 429 or
// 5xx, or whose body was cut short; later retries wait longer (see ogImageBackoff). The pause
// ends with the context as well, so it stays inside the ogImageTimeout that bounds the whole
// fetch. A var so that tests can shorten it.
var ogImageRetryDelay = time.Second

// ogImageBackoff is the pause before the retry that follows attempt, where attempt counts
// from 1 for the first try. The pause doubles with every retry: 1s, 2s, 4s by default. The
// pauses add up to 7s, so every attempt still fits inside ogImageTimeout. A retry loop about
// to make an attempt passes the one that just failed (attempt - 1).
func ogImageBackoff(attempt int) time.Duration {
	return ogImageRetryDelay << uint(attempt-1)
}

// postImage returns the one image to show at the end of a post, or "" when no image is
// available. It checks the feed's thumbnail first, then the article page's og:image, then the
// first image in the item's HTML. The HTML comes last because feeds often put author avatars
// and site icons before the article's picture. The client parameter lets tests fetch local pages;
// the production client refuses local addresses (see ogImageClient). If the article page cannot
// be read, the item's own image is still tried and the error is returned for logging.
func postImage(ctx context.Context, item *gofeed.Item, feedURL string, client *http.Client, userAgent string) (string, error) {
	if image := thumbnailURL(item, feedURL); image != "" {
		return image, nil
	}
	var fetchErr error
	if item.Link != "" {
		fetchCtx, cancel := context.WithTimeout(ctx, ogImageTimeout)
		defer cancel()
		image, err := fetchOGImageFrom(fetchCtx, item.Link, client, userAgent)
		if err != nil {
			fetchErr = err
		} else if image != "" {
			return image, nil
		}
	}
	if image := bodyImageURL(item, feedURL); image != "" {
		return image, fetchErr
	}
	return "", fetchErr
}

// postImageAndIcon selects the post image and favicon, using one article-page request for both
// OGP image and favicon metadata. The root favicon URL is used when the article declares no icon.
func postImageAndIcon(ctx context.Context, item *gofeed.Item, feedURL, feedLink string, allowHTTP bool, client *http.Client, userAgent string) (string, string, error) {
	return postImageAndIconAttempts(ctx, item, feedURL, feedLink, allowHTTP, client, userAgent, ogImageAttempts)
}

// postImageAndIconAttempts is postImageAndIcon that fetches the article page at most attempts
// times. With attempts 0 the page is not fetched at all, and the image and icon come from the
// feed alone: the site has asked for fewer requests (see hostPacer).
func postImageAndIconAttempts(ctx context.Context, item *gofeed.Item, feedURL, feedLink string, allowHTTP bool, client *http.Client, userAgent string, attempts int) (string, string, error) {
	image := thumbnailURL(item, feedURL)
	icon := feedIconURL(feedLink, allowHTTP)
	var pageErr error
	if item.Link != "" && attempts > 0 {
		pageURL, parseErr := url.Parse(item.Link)
		if parseErr == nil && isAllowedHTTPURL(pageURL, allowHTTP) {
			fetchCtx, cancel := context.WithTimeout(ctx, ogImageTimeout)
			pageImage, pageIcon, err := fetchArticleMetadataAttempts(fetchCtx, item.Link, client, allowHTTP, userAgent, attempts)
			cancel()
			if err != nil {
				pageErr = err
			}
			// A failed fetch still carries whatever was found before the failure
			// (a cut body keeps the icon read so far), so what it carries is used
			// whether or not it also returned an error.
			if image == "" {
				image = pageImage
			}
			if allowedIconURL(pageIcon, allowHTTP) {
				icon = pageIcon
			}
		}
	}
	if image == "" {
		image = bodyImageURL(item, feedURL)
	}
	return image, icon, pageErr
}

// fetchOGImageFrom reads an article page with the given client and returns the URL of its
// first og:image meta tag, or "" when the page has none. A page that answers 429 or 5xx, or
// whose body is cut short before the metadata, is fetched again after a growing pause (see
// ogImageBackoff); every other failure is returned as an error.
func fetchOGImageFrom(ctx context.Context, pageURL string, client *http.Client, userAgent string) (string, error) {
	var lastErr error
	for attempt := 1; attempt <= ogImageAttempts; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(ogImageBackoff(attempt - 1)):
			}
		}
		image, retry, err := fetchOGImageOnce(ctx, pageURL, client, userAgent)
		if err == nil {
			return image, nil
		}
		lastErr = err
		if !retry {
			return "", err
		}
	}
	return "", lastErr
}

func fetchArticleMetadataFrom(ctx context.Context, pageURL string, client *http.Client, allowHTTP bool, userAgent string) (string, string, error) {
	return fetchArticleMetadataAttempts(ctx, pageURL, client, allowHTTP, userAgent, ogImageAttempts)
}

// fetchArticleMetadataAttempts is fetchArticleMetadataFrom that reads the page at most attempts
// times. A site that has answered 429 is read once: it keeps refusing for minutes, so the
// retries a few seconds apart would only add to the requests it counts.
func fetchArticleMetadataAttempts(ctx context.Context, pageURL string, client *http.Client, allowHTTP bool, userAgent string, attempts int) (string, string, error) {
	var lastErr error
	var lastIcon string
	for attempt := 1; attempt <= attempts; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
				return "", lastIcon, ctx.Err()
			case <-time.After(ogImageBackoff(attempt - 1)):
			}
		}
		image, icon, retry, err := fetchArticleMetadataOnce(ctx, pageURL, client, allowHTTP, userAgent)
		if err == nil {
			return image, icon, nil
		}
		lastErr = err
		// A later attempt that fails before reading any icon must not drop the one
		// an earlier attempt found.
		if icon != "" {
			lastIcon = icon
		}
		if !retry {
			return "", lastIcon, err
		}
	}
	return "", lastIcon, lastErr
}

// fetchOGImageOnce reads the article page once and returns the URL of its first og:image meta
// tag, or "" when the page has none. The bool reports whether the failure was a 429, a 5xx, or
// a body cut short partway through, which pass after a moment and are worth fetching again.
func fetchOGImageOnce(ctx context.Context, pageURL string, client *http.Client, userAgent string) (image string, retry bool, err error) {
	image, _, retry, err = fetchArticleMetadataOnce(ctx, pageURL, client, true, userAgent)
	return image, retry, err
}

func fetchArticleMetadataOnce(ctx context.Context, pageURL string, client *http.Client, allowHTTP bool, userAgent string) (image, icon string, retry bool, err error) {
	parsedURL, parseErr := url.Parse(pageURL)
	if parseErr != nil || !isAllowedHTTPURL(parsedURL, allowHTTP) {
		return "", "", false, fmt.Errorf("article page URL uses a disallowed scheme")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return "", "", false, err
	}
	req.Header.Set("User-Agent", userAgent)

	resp, err := client.Do(req)
	if err != nil {
		return "", "", false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return "", "", true, &statusError{status: resp.Status, code: resp.StatusCode}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", false, &statusError{status: resp.Status, code: resp.StatusCode}
	}
	metadataURL := pageURL
	if resp.Request != nil && resp.Request.URL != nil {
		metadataURL = resp.Request.URL.String()
	}
	image, icon, err = articleMetadataInPage(resp.Body, metadataURL)
	if err != nil {
		// The body was cut short partway through, and no image was found before the
		// cut. The icon found so far is kept, and the failure is retryable: a
		// connection that resets mid-body is often temporary, like a 429 or a 5xx.
		return "", icon, true, err
	}
	if icon != "" {
		iconURL, parseErr := url.Parse(icon)
		if parseErr != nil || !isAllowedHTTPURL(iconURL, allowHTTP) {
			icon = ""
		}
	}
	return image, icon, false, nil
}

func fetchArticleDateHeader(ctx context.Context, pageURL string, client *http.Client, userAgent string) (string, error) {
	var lastErr error
	for attempt := 1; attempt <= ogImageAttempts; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(ogImageBackoff(attempt - 1)):
			}
		}
		date, retry, err := fetchArticleDateHeaderOnce(ctx, pageURL, client, userAgent)
		if err == nil {
			return date, nil
		}
		lastErr = err
		if !retry {
			return "", err
		}
	}
	return "", lastErr
}

func fetchArticleDateHeaderOnce(ctx context.Context, pageURL string, client *http.Client, userAgent string) (string, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return "", false, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return "", true, &statusError{status: resp.Status, code: resp.StatusCode}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", false, &statusError{status: resp.Status, code: resp.StatusCode}
	}
	return resp.Header.Get("Date"), false, nil
}

// ogImageClient returns an HTTP client for article pages that refuses to connect to addresses
// that are not publicly reachable. Every redirect hop is dialed through the same check, so a
// page cannot lead the server to an internal address through a redirect either.
func ogImageClient() *http.Client {
	return ogImageClientWithHTTP(false)
}

func ogImageClientWithHTTP(allowHTTP bool) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = publicDialContext
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			parsedURL, err := url.Parse(req.URL.String())
			if err != nil || !isAllowedHTTPURL(parsedURL, allowHTTP) {
				return fmt.Errorf("redirect uses a disallowed scheme")
			}
			return nil
		},
	}
}

// publicDialContext resolves addr and dials it only when every address it resolves to is
// public. Dialing the resolved addresses rather than the name closes the window in which a
// second lookup could return a different one.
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

// cgnat is the carrier-grade NAT range of RFC 6598. It is not routed on the internet, but
// mesh networks such as Tailscale use it, so it counts as internal here.
var cgnat = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// isPublicAddress reports whether an address can be reached from the public internet.
// Loopback, private, link-local, multicast, unspecified, broadcast and carrier-grade NAT
// addresses cannot, and are refused.
func isPublicAddress(ip net.IP) bool {
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !cgnat.Contains(ip)
}

// ogImageInPage returns the content of the first og:image meta tag in the body, made absolute
// against pageURL, or "" when the body has none
func ogImageInPage(body io.Reader, pageURL string) string {
	image, _, _ := articleMetadataInPage(body, pageURL)
	return image
}

// articleMetadataInPage returns the first og:image and favicon links of the body, made absolute
// against pageURL. A read failure partway through the body (a response cut short on the wire,
// for example) is returned as an error when no image was found: the page looked fine but its
// head may have been truncated before the metadata, and without the error a post without an
// image would leave no trace at all. Once an image is found a later read failure does not
// matter, so the error is dropped.
func articleMetadataInPage(body io.Reader, pageURL string) (string, string, error) {
	tokenizer := html.NewTokenizer(io.LimitReader(body, maxOGImageBody))
	var image, icon string
	for {
		switch tokenizer.Next() {
		case html.ErrorToken:
			if err := tokenizer.Err(); err != nil && !errors.Is(err, io.EOF) && image == "" {
				return image, icon, err
			}
			return image, icon, nil
		case html.StartTagToken, html.SelfClosingTagToken:
			token := tokenizer.Token()
			if token.Data == "meta" && image == "" {
				isOGImage, content := false, ""
				for _, attr := range token.Attr {
					switch attr.Key {
					case "property", "name":
						isOGImage = strings.EqualFold(attr.Val, "og:image")
					case "content":
						content = attr.Val
					}
				}
				if isOGImage && content != "" {
					image = absoluteURL(pageURL, content)
				}
			}
			if token.Data == "link" && icon == "" {
				rel, href := "", ""
				for _, attr := range token.Attr {
					switch attr.Key {
					case "rel":
						rel = strings.ToLower(attr.Val)
					case "href":
						href = attr.Val
					}
				}
				if href != "" && hasIconRel(rel) {
					icon = absoluteURL(pageURL, href)
				}
			}
		}
	}
}

func hasIconRel(rel string) bool {
	for _, token := range strings.Fields(rel) {
		if token == "icon" || token == "apple-touch-icon" || token == "mask-icon" {
			return true
		}
	}
	return false
}

func allowedIconURL(raw string, allowHTTP bool) bool {
	parsedURL, err := url.Parse(raw)
	return err == nil && isAllowedHTTPURL(parsedURL, allowHTTP)
}

// absoluteURL makes an image URL absolute against the page or feed it was found on
func absoluteURL(pageURL, image string) string {
	base, err := url.Parse(pageURL)
	if err != nil {
		return image
	}
	ref, err := url.Parse(image)
	if err != nil {
		return image
	}
	return base.ResolveReference(ref).String()
}

// excerptMarker matches the "read more" marker a site appends to an excerpt when the feed
// carries only part of the article. WordPress ends an excerpt with the excerpt_more filter,
// whose default is " [&hellip;]", and sites write the same marker as the numeric entity
// &#8230;. postText removes it after removeNonTextContent, which decodes HTML entities, so
// by the time the marker is dropped it always reads as the bracketed ellipsis […].
var excerptMarker = regexp.MustCompile(`\s*\[…\]\s*$`)

// codeMarker はサイトの CMS が銘柄リンクに置き換えるための目印（%%%184A%%%）。
// ザイ・オンラインのフィードは、記事ページでは銘柄ページへのリンクになるこの目印を、
// 展開しないまま description に載せている。中身のコードだけを残す。
var codeMarker = regexp.MustCompile(`%%%([0-9A-Za-z]+)%%%`)

// postText turns the HTML of an item into text for the post. Non-text media is removed so the
// post has only one image, shown separately at the end, and the read-more marker and the
// whitespace around what was removed are trimmed after that removal, so a summary that held
// nothing but media becomes empty text. Text that fits keeps its formatting as Markdown;
// longer text is cut as plain text so the cut never leaves broken formatting. A max of 0 or
// less keeps the whole text.
func postText(body string, max int) (text string, err error) {
	body = codeMarker.ReplaceAllString(body, "$1")
	body = strings.TrimSpace(excerptMarker.ReplaceAllString(removeNonTextContent(body), ""))
	plain := plainText(body)
	if max <= 0 || utf8.RuneCountInString(plain) <= max {
		text, err = html2md.ConvertString(body)
		return text, err
	}
	return escapeMarkdown(truncateText(plain, max)), nil
}

// postTitle shortens a title to max characters, cutting it at a word boundary and marking the
// cut with an ellipsis, the same way the body is cut (see truncateText). A max of 0 or less
// keeps the whole title.
func postTitle(title string, max int) string {
	if max <= 0 {
		return title
	}
	return truncateText(title, max)
}

// removeNonTextContent strips media elements from the item text before Markdown conversion.
// This keeps images, video players, and embedded content out of the summary; postImage selects
// one image URL for the attachment instead.
func removeNonTextContent(body string) string {
	context := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	nodes, err := html.ParseFragment(strings.NewReader(body), context)
	if err != nil {
		return body
	}
	root := &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div}
	for _, node := range nodes {
		root.AppendChild(node)
	}
	var clean func(*html.Node)
	clean = func(parent *html.Node) {
		for node := parent.FirstChild; node != nil; {
			next := node.NextSibling
			if node.Type == html.ElementNode && isNonTextContent(node.Data) {
				parent.RemoveChild(node)
			} else {
				clean(node)
				if node.Type == html.ElementNode && node.Data == "a" && !hasText(node) {
					parent.RemoveChild(node)
				}
			}
			node = next
		}
	}
	clean(root)
	var result strings.Builder
	for node := root.FirstChild; node != nil; node = node.NextSibling {
		if err := html.Render(&result, node); err != nil {
			return body
		}
	}
	return result.String()
}

func isNonTextContent(tag string) bool {
	switch tag {
	case "img", "picture", "source", "video", "audio", "iframe", "object", "embed", "svg", "canvas":
		return true
	default:
		return false
	}
}

func hasText(node *html.Node) bool {
	if node.Type == html.TextNode && strings.TrimSpace(node.Data) != "" {
		return true
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if hasText(child) {
			return true
		}
	}
	return false
}

// blockElements end a line of text, so their text must not run into the text around them
var blockElements = map[string]bool{
	"br": true, "p": true, "div": true, "li": true, "tr": true, "td": true, "th": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"blockquote": true, "pre": true, "hr": true, "dt": true, "dd": true,
}

// plainText returns the text of the HTML with its whitespace collapsed into single spaces
func plainText(body string) string {
	var b strings.Builder
	tokenizer := html.NewTokenizer(strings.NewReader(body))
	skip := 0
	for {
		switch tokenizer.Next() {
		case html.ErrorToken:
			return strings.Join(strings.Fields(b.String()), " ")
		case html.TextToken:
			if skip == 0 {
				b.Write(tokenizer.Text())
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, _ := tokenizer.TagName()
			switch tag := string(name); {
			case tag == "script" || tag == "style":
				skip++
			case blockElements[tag]:
				b.WriteByte(' ')
			}
		case html.EndTagToken:
			name, _ := tokenizer.TagName()
			switch tag := string(name); {
			case (tag == "script" || tag == "style") && skip > 0:
				skip--
			case blockElements[tag]:
				b.WriteByte(' ')
			}
		}
	}
}

// truncateText shortens plain text to max characters, cutting at a space when one is near the
// end, and marks the cut with an ellipsis
func truncateText(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	end := max
	if space := strings.LastIndexFunc(string(runes[:max+1]), unicode.IsSpace); space >= 0 {
		if at := utf8.RuneCountInString(string(runes[:max+1])[:space]); at > max*2/3 {
			end = at
		}
	}
	return strings.TrimRightFunc(string(runes[:end]), unicode.IsSpace) + "…"
}

// markdownSpecial holds the characters that Markdown may read as formatting and that every
// client reads back as the character itself after a backslash
const markdownSpecial = "`*_{}[]()#+-.!|>~"

// markdownEntities holds the characters that are written as character references instead.
// The web client's Markdown (Mattermost's fork of marked) does not take a backslash before <,
// or before a backslash followed by a letter or digit, as an escape, so the backslash would
// stay visible ("\<4396>"). A character reference turns back into the character in every
// client. & is written as one too, so that text such as "&lt;" shows as it is.
var markdownEntities = map[rune]string{
	'\\': "&#92;",
	'<':  "&#60;",
	'&':  "&#38;",
}

// escapeMarkdown makes plain text show as it is when read as Markdown
func escapeMarkdown(text string) string {
	var b strings.Builder
	for _, r := range text {
		if entity, ok := markdownEntities[r]; ok {
			b.WriteString(entity)
			continue
		}
		if strings.ContainsRune(markdownSpecial, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// attachmentEntities は Markdown が記法として読む文字を HTML 数値エンティティにする。
// attachment の title と author name はクライアントがエスケープせず Markdown
// （**[title](title_link)** など）に組み立てて描画するため、角かっこなどの文字があると
// リンク表記が壊れて生表記になる。エンティティは Markdown パーサーが描画時にデコードし、
// 壊れないまま元の文字として表示される。
var attachmentEntities = strings.NewReplacer(
	`\`, `&#92;`,
	`&`, `&#38;`,
	`<`, `&#60;`,
	`>`, `&#62;`,
	`[`, `&#91;`,
	`]`, `&#93;`,
	`*`, `&#42;`,
	`_`, `&#95;`,
	"`", `&#96;`,
	`~`, `&#126;`,
)

// encodeAttachmentText attachment のフィールドを、Markdown として読んでも壊れず元の
// 文字として見える形にする。Post.Message の escapeMarkdown と違いバックスラッシュを使わない
// のは、title をプレーンテキストとして描画するクライアントではバックスラッシュ自身が見えて
// しまうため。エンティティは Markdown パーサーとプレーンテキスト描画時のデコード
// （Web の decodeHtmlEntities）の両方で元の文字に戻る。
func encodeAttachmentText(text string) string {
	return attachmentEntities.Replace(text)
}

// itemBody returns the summary of the item (description in RSS, summary in Atom), or its full
// content when it has no summary. A summary that only repeats the title gives way to the full
// content when that says more than the title does, and comes back empty when both only repeat
// it, so that the post does not show the title twice. The threshold is how similar the texts
// must be to the title, as a percent from 0 to 100, to count as a repeat.
func itemBody(item *gofeed.Item, threshold int) string {
	summary, content := item.Description, item.Content
	if strings.TrimSpace(summary) == "" {
		summary, content = content, summary
	}
	if !repeatsTitle(item.Title, summary, threshold) {
		return summary
	}
	if strings.TrimSpace(content) != "" && !repeatsTitle(item.Title, content, threshold) {
		return content
	}
	return ""
}

// repeatsTitle reports whether the HTML body only repeats the item's title. Feeds often put
// the title into the summary again, and a post that shows it twice adds nothing, so the body
// is left out when its text says no more than the title does. Both sides go through plainText,
// so the comparison is on text with its whitespace collapsed and its entities decoded. The
// threshold is how similar the two must be, as a percent from 0 to 100: 100 leaves out exact
// repeats only, a lower value also leaves out near repeats such as a title wrapped in the
// site's read-more link, and 0 or less turns the check off.
func repeatsTitle(title, body string, threshold int) bool {
	if threshold <= 0 {
		return false
	}
	titleText, bodyText := plainText(title), plainText(body)
	if titleText == bodyText {
		return true
	}
	if threshold >= 100 {
		return false
	}
	titleRunes, bodyRunes := []rune(titleText), []rune(bodyText)
	// The distance is at least the difference in length, so the similarity is at most the
	// shorter length over the longer one; when even that is below the threshold, the two
	// texts cannot be close enough and the distance need not be computed.
	long, short := max(len(titleRunes), len(bodyRunes)), min(len(titleRunes), len(bodyRunes))
	if short*100 < threshold*long {
		return false
	}
	return similarity(titleRunes, bodyRunes) >= threshold
}

// similarity returns how alike two texts are as a percent from 0 to 100, by the Levenshtein
// distance (the fewest single-character insertions, deletions, and replacements that turn one
// text into the other) over the longer text's length: 100 when the texts are equal, and lower
// as they differ more. It counts characters, not bytes, so texts in any script compare the
// same way.
func similarity(a, b []rune) int {
	long := max(len(a), len(b))
	if long == 0 {
		return 100
	}
	previous := make([]int, len(b)+1)
	for j := range previous {
		previous[j] = j
	}
	current := make([]int, len(b)+1)
	for i := 1; i <= len(a); i++ {
		current[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			current[j] = min(previous[j]+1, current[j-1]+1, previous[j-1]+cost)
		}
		previous, current = current, previous
	}
	return (long - previous[len(b)]) * 100 / long
}
