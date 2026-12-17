package main

import (
	"context"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/mmcdole/gofeed"
	ext "github.com/mmcdole/gofeed/extensions"
)

// postMedia は投稿に添える画像とアイコン、記事ページの Date ヘッダー。
type postMedia struct {
	image string
	icon  string
	date  string
	// rejectedImages は、無効と判定して使わなかった画像の候補と理由（VerifyImages）
	rejectedImages []error
}

// selectPostMedia は投稿の画像とアイコンを選ぶ。画像は、フィードが項目に付けた画像、無ければ
// 記事ページの og:image、それも無ければ twitter:image を使う。VerifyImages がオンなら、
// 候補を実際に取得し、無効なものは飛ばす。アイコンは記事ページのものを使い、無ければ
// サイトの /favicon.ico にする。
//
// 記事ページは最大 attempts 回読む。0 なら読まず、フィードだけから選ぶ（サイトに要求を
// 控えるよう言われたとき。hostPacer を参照）。記事ページを読めなかったときも、フィードから
// 選べたものは返し、エラーはログのために返す。
func selectPostMedia(ctx context.Context, fetcher articleFetcher, item *gofeed.Item, feedURL, feedLink string, attempts int) (postMedia, error) {
	media := postMedia{icon: feedIconURL(feedLink, fetcher.allowHTTP)}
	candidates := []string{thumbnailURL(item, feedURL)}
	var pageErr error
	if attempts > 0 && allowedURL(item.Link, fetcher.allowHTTP) {
		page, err := fetcher.fetch(ctx, item.Link, attempts)
		pageErr = err
		candidates = append(candidates, page.images...)
		if page.icon != "" {
			media.icon = page.icon
		}
		media.date = page.date
	}
	media.image, media.rejectedImages = fetcher.pickImage(ctx, candidates)
	return media, pageErr
}

// feedIconURL は、サイトのルートの /favicon.ico を返す。
func feedIconURL(feedLink string, allowHTTP bool) string {
	u, err := url.Parse(upgradeHTTPToHTTPS(feedLink, allowHTTP))
	if err != nil || !isAllowedHTTPURL(u, allowHTTP) {
		return ""
	}
	u.Path = "/favicon.ico"
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// thumbnailURL は、フィードが項目に付けたサムネイルの絶対 URL を返す。フィードは自分のサイトの
// パスで画像を書くことがあり、Mattermost にはそれがどこのパスか分からないので、フィードの URL
// から解決する。
func thumbnailURL(item *gofeed.Item, feedURL string) string {
	image := feedImage(item)
	if image == "" {
		return ""
	}
	return absoluteURL(feedURL, image)
}

// imageHints は、画像の URL を持っていそうな拡張要素の名前の一部。フィードごとに名前も名前空間も
// 違うので、サイトを列挙せずに名前で探す。サムネイルはフィード自身が項目に選んだ画像なので、
// ほかの画像の要素より先に探す。
var imageHints = []string{"thumb", "imag", "img"}

// feedImage は、フィードが項目に付けた画像の URL を返す。拡張要素を先に探し、無ければ gofeed が
// 見つけた画像を使う。
func feedImage(item *gofeed.Item) string {
	for _, hint := range imageHints {
		if image := extensionImage(item.Extensions, hint); image != "" {
			return image
		}
	}
	if item.Image != nil {
		return item.Image.URL
	}
	return ""
}

// extensionImage は、名前に hint を含む最初の拡張要素の URL を返す。名前空間の接頭辞は
// フィードごとに違うのですべてたどる。Go の map の順序に結果が左右されないよう、接頭辞も
// 要素名も並べてからたどる。
func extensionImage(extensions ext.Extensions, hint string) string {
	for _, prefix := range slices.Sorted(maps.Keys(extensions)) {
		if image := elementsImage(extensions[prefix], hint); image != "" {
			return image
		}
	}
	return ""
}

func elementsImage(elements map[string][]ext.Extension, hint string) string {
	for _, name := range slices.Sorted(maps.Keys(elements)) {
		for _, element := range elements[name] {
			if strings.Contains(strings.ToLower(name), hint) {
				if image := extensionURL(element); image != "" {
					return image
				}
			}
			if image := elementsImage(element.Children, hint); image != "" {
				return image
			}
		}
	}
	return ""
}

// extensionURL は、拡張要素が url 属性か本文に持つ URL を返す。
func extensionURL(element ext.Extension) string {
	if u := element.Attrs["url"]; u != "" {
		return u
	}
	return element.Value
}
