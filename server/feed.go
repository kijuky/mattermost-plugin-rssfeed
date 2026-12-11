package main

import (
	"context"
	"io"
	"net/http"

	"github.com/mmcdole/gofeed"
)

// fetchFeed downloads and parses a feed, returning both the parsed feed and its source
func fetchFeed(ctx context.Context, feedURL string) (*gofeed.Feed, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
	if err != nil {
		return nil, "", err
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", gofeed.HTTPError{
			StatusCode: resp.StatusCode,
			Status:     resp.Status,
		}
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", err
	}

	source := string(body)
	feed, err := gofeed.NewParser().ParseString(source)
	if err != nil {
		return nil, "", err
	}

	return feed, source, nil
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

// newItems returns the items of newFeed that are not in oldFeed, in feed order
func newItems(oldFeed *gofeed.Feed, newFeed *gofeed.Feed) []*gofeed.Item {
	seen := map[string]bool{}
	for _, item := range oldFeed.Items {
		seen[itemKey(item)] = true
	}

	items := []*gofeed.Item{}
	for _, item := range newFeed.Items {
		if !seen[itemKey(item)] {
			items = append(items, item)
		}
	}
	return items
}
