package main

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/mmcdole/gofeed"
	ext "github.com/mmcdole/gofeed/extensions"
	"golang.org/x/net/html"
)

// maxSeen limits how many keys are kept for items that are no longer in the feed
const maxSeen = 500

// fetchFeed downloads and parses a feed
func fetchFeed(ctx context.Context, feedURL string) (*gofeed.Feed, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
	if err != nil {
		return nil, err
	}

	resp, err := http.DefaultClient.Do(req)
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

	return gofeed.NewParser().Parse(resp.Body)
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

// itemTime returns when the item was published, or nil when the feed does not say
func itemTime(item *gofeed.Item) *time.Time {
	if item.PublishedParsed != nil {
		return item.PublishedParsed
	}
	return item.UpdatedParsed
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

// thumbnailURL returns the URL of an image for the item, or "" when it has none. Feeds name
// thumbnails differently, so look at media:thumbnail (also inside media:group, as on YouTube)
// and hatena:imageurl before the image that gofeed finds itself.
func thumbnailURL(item *gofeed.Item) string {
	media := item.Extensions["media"]
	if url := thumbnailAttr(media["thumbnail"]); url != "" {
		return url
	}
	for _, group := range media["group"] {
		if url := thumbnailAttr(group.Children["thumbnail"]); url != "" {
			return url
		}
	}
	for _, image := range item.Extensions["hatena"]["imageurl"] {
		if image.Value != "" {
			return image.Value
		}
	}
	if item.Image != nil {
		return item.Image.URL
	}
	// gofeed does not look for images in Atom entries, which often carry them in the content
	for _, body := range []string{item.Content, item.Description} {
		if url := firstImage(body); url != "" {
			return url
		}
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

func thumbnailAttr(thumbnails []ext.Extension) string {
	for _, thumbnail := range thumbnails {
		if url := thumbnail.Attrs["url"]; url != "" {
			return url
		}
	}
	return ""
}

// itemBody returns the summary of the item (description in RSS, summary in Atom), or its full
// content when it has no summary
// truncateText shortens Markdown text to about max visible characters, cutting at a space when one
// is near the end, and marks the cut with an ellipsis. A max of 0 or less keeps the whole text.
func truncateText(text string, max int) string {
	if max <= 0 {
		return text
	}
	runes := []rune(text)
	visible, end, lastSpace := 0, len(runes), -1
	for i := 0; i < len(runes); i++ {
		if visible == max {
			end = i
			break
		}
		if unicode.IsSpace(runes[i]) {
			lastSpace = i
		}
		// a backslash escape such as \_ is shown as one character
		if runes[i] == '\\' && i+1 < len(runes) && unicode.IsPunct(runes[i+1]) {
			i++
		}
		visible++
	}
	if end == len(runes) {
		return text
	}
	if lastSpace > end*2/3 {
		end = lastSpace
	}
	return strings.TrimRightFunc(string(runes[:end]), unicode.IsSpace) + "…"
}

func itemBody(item *gofeed.Item) string {
	if strings.TrimSpace(item.Description) != "" {
		return item.Description
	}
	return item.Content
}
