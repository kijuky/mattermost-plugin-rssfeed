package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"time"

	"github.com/mmcdole/gofeed"
)

// maxSeen は、フィードから消えた項目のキーを何件まで覚えておくか。項目はフィードから消えて
// また戻ることがあるので、フィードにある分より多めに覚える。
const maxSeen = 500

// userAgent はプラグインの既定の User-Agent。Go は User-Agent を送らず、送らない要求を 403 で
// 断るサイト（Wikimedia など）がある。設定の UserAgent で置き換えられる
// （configuration.fetchUserAgent）。
func userAgent() string {
	return manifest.ID + "/" + manifest.Version + " (+https://github.com/kijuky/mattermost-plugin-rssfeed)"
}

// errHTTPRefused は、AllowHTTP がオフなのに http のフィードを読もうとしたこと。
var errHTTPRefused = errors.New(`feeds over http are not accepted; use an https URL, or check "Accept feed URLs that use http" in the RSSFeed plugin settings`)

// feedURLAllowed は、フィードの URL として受け付けるかどうかを返す。http は暗号化されずに
// 届くので、AllowHTTP がオンのときだけ受け付ける。
func feedURLAllowed(rawURL string, allowHTTP bool) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("not a valid URL: %s", rawURL)
	}
	if u.Scheme == "http" && !allowHTTP {
		return errHTTPRefused
	}
	return nil
}

// fetchFeed はフィードを取得して読む。http を許していないときは、https の URL から http へ
// 導かれないよう、リダイレクト先も確かめる。
func fetchFeed(ctx context.Context, feedURL string, allowHTTP bool, userAgent string) (*gofeed.Feed, error) {
	if err := feedURLAllowed(feedURL, allowHTTP); err != nil {
		return nil, err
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

// newFeedParser は、項目の HTML の最初の画像を item.Image に持ち上げる gofeed の機能を切った
// パーサーを返す。画像はプラグインが順番を決めて選ぶ（selectPostMedia）ので、持ち上げられると
// 記事ページの og:image より先に使われてしまう。本文の画像は bodyImageURL で、最後の候補に
// する。
func newFeedParser() *gofeed.Parser {
	parser := gofeed.NewParser()
	parser.RSSTranslator = &gofeed.DefaultRSSTranslator{DisableContentImageScan: true}
	return parser
}

// itemKey はフィードの中で項目を見分けるキー。GUID は RSS 2.0 では任意で RSS 1.0 には無いので、
// リンク、タイトルと日付の順に代わりを使う。
func itemKey(item *gofeed.Item) string {
	if item.GUID != "" {
		return "guid:" + item.GUID
	}
	if item.Link != "" {
		return "link:" + item.Link
	}
	return "title:" + item.Title + "\n" + item.Published
}

// newItems は、キーが seen に無い項目をフィードの順に返す。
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

// mergeSeen はフィードの項目のキーを seen に足す。フィードから消えたキーは maxSeen 件まで残す。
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

// markPosted は、投稿できた項目のキーを seen に足す。投稿に失敗した項目は seen に入らず、次の
// 取得でもう一度試される。今のフィードにある項目のキーはすべて残し、フィードから消えた
// キーは maxSeen 件まで残す。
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

// itemTime は項目の公開日時を返す。フィードに無ければ nil。
func itemTime(item *gofeed.Item) *time.Time {
	if item.PublishedParsed != nil {
		return item.PublishedParsed
	}
	return item.UpdatedParsed
}

// chronological は項目を古い順に返す。フィードはふつう新しい順に並ぶので、日時の無い項目が
// 1 つでもあれば、フィードの順を逆にするだけにする。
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

// byPublicationDate は項目を古い順に並べる比較関数。日時の無い項目は時系列に置けないので最後に
// する。
func byPublicationDate(a, b *gofeed.Item) int {
	timeA, timeB := itemTime(a), itemTime(b)
	switch {
	case timeA == nil && timeB == nil:
		return 0
	case timeA == nil:
		return 1
	case timeB == nil:
		return -1
	default:
		return timeA.Compare(*timeB)
	}
}

var feedClock = regexp.MustCompile(`\d{1,2}:\d{2}`)

// itemDate は投稿のフッターに出す日時を返す。フィードが日付しか持たない（時刻が無い）ときや
// 日時を持たないときは、記事ページの応答の Date ヘッダー（responseDate）を使う。どちらにも
// 無ければ空。日付だけを 0:00 として出すと、実際と違う時刻に見えるため。
func itemDate(item *gofeed.Item, responseDate string) string {
	parsed, raw := item.PublishedParsed, item.Published
	if parsed == nil {
		parsed, raw = item.UpdatedParsed, item.Updated
	}
	if parsed == nil || !feedClock.MatchString(raw) {
		responseTime, err := http.ParseTime(responseDate)
		if err != nil {
			return ""
		}
		parsed = &responseTime
	}
	return parsed.UTC().Format("2006-01-02 15:04") + " Z"
}
