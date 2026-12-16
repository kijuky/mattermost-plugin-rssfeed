package main

import (
	"context"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/mmcdole/gofeed"
	ext "github.com/mmcdole/gofeed/extensions"
	"golang.org/x/net/html"
)

// postMedia は投稿に添える画像とアイコン、記事ページの Date ヘッダー。
type postMedia struct {
	image string
	icon  string
	date  string
}

// selectPostMedia は投稿の画像とアイコンを選ぶ。画像は、フィードのサムネイル、記事ページの
// og:image、項目の HTML の最初の画像の順に探す。項目の HTML を最後にするのは、記事の写真より
// 前に著者のアバターやサイトのアイコンを置くフィードが多いため。アイコンは記事ページのものを
// 使い、無ければサイトの /favicon.ico にする。
//
// 記事ページは最大 attempts 回読む。0 なら読まず、フィードだけから選ぶ（サイトに要求を
// 控えるよう言われたとき。hostPacer を参照）。記事ページを読めなかったときも、フィードから
// 選べたものは返し、エラーはログのために返す。
func selectPostMedia(ctx context.Context, fetcher articleFetcher, item *gofeed.Item, feedURL, feedLink string, attempts int) (postMedia, error) {
	media := postMedia{
		image: thumbnailURL(item, feedURL),
		icon:  feedIconURL(feedLink, fetcher.allowHTTP),
	}
	var pageErr error
	if attempts > 0 && allowedURL(item.Link, fetcher.allowHTTP) {
		page, err := fetcher.fetch(ctx, item.Link, attempts)
		pageErr = err
		if media.image == "" {
			media.image = page.image
		}
		if page.icon != "" {
			media.icon = page.icon
		}
		media.date = page.date
	}
	if media.image == "" {
		media.image = bodyImageURL(item, feedURL)
	}
	return media, pageErr
}

// feedIconURL は、サイトのルートの /favicon.ico を返す。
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

// bodyImageURL は、項目の HTML の最初の画像の絶対 URL を返す。Atom は画像を content に入れる
// ことが多い。
func bodyImageURL(item *gofeed.Item, feedURL string) string {
	for _, body := range []string{item.Content, item.Description} {
		if src := firstImage(body); src != "" {
			return absoluteURL(feedURL, src)
		}
	}
	return ""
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

// firstImage は HTML の最初の img 要素の src を返す。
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
