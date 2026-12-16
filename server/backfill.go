package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
)

// imageBackfillKey is the KV key of the posts that wait for their image
const imageBackfillKey = "image_backfill"

// imageBackfillMaxAge is how long a post waits for its image. A post older than this is
// left without one: an image added a day late is no longer worth an edit.
const imageBackfillMaxAge = 24 * time.Hour

// imageBackfillMaxEntries bounds the queue, so a site that never answers again cannot
// grow it without end. The oldest entries are dropped first.
const imageBackfillMaxEntries = 500

// imageBackfillTick is how often the backfill worker looks for a site whose next fetch
// is due. The pace of each site is set by hostPacer; the tick only bounds the delay.
const imageBackfillTick = 15 * time.Second

// imageBackfill is a post made without an image because its site answered 429, or had
// to be left alone for a while after one (see hostPacer). The worker fetches the
// article page later, at the site's slow pace, and adds the image to the post.
type imageBackfill struct {
	PostID string `json:"post_id"`
	Link   string `json:"link"`
	Host   string `json:"host"`
	// Added is when the post was made, in Unix milliseconds
	Added int64 `json:"added"`
}

// pruneImageBackfill returns the queue without the entries older than
// imageBackfillMaxAge and, past imageBackfillMaxEntries, without the oldest ones.
func pruneImageBackfill(queue []imageBackfill, now time.Time) []imageBackfill {
	cutoff := now.Add(-imageBackfillMaxAge).UnixMilli()
	kept := []imageBackfill{}
	for _, entry := range queue {
		if entry.Added >= cutoff {
			kept = append(kept, entry)
		}
	}
	if len(kept) > imageBackfillMaxEntries {
		kept = kept[len(kept)-imageBackfillMaxEntries:]
	}
	return kept
}

// nextImageBackfill returns, for each site, the oldest entry of the queue, oldest site
// first, so one pass of the worker fetches at most one page from every site.
func nextImageBackfill(queue []imageBackfill) []imageBackfill {
	seen := map[string]bool{}
	next := []imageBackfill{}
	for _, entry := range queue {
		if seen[entry.Host] {
			continue
		}
		seen[entry.Host] = true
		next = append(next, entry)
	}
	return next
}

// withoutImageBackfill returns the queue without the entry for postID
func withoutImageBackfill(queue []imageBackfill, postID string) []imageBackfill {
	kept := []imageBackfill{}
	for _, entry := range queue {
		if entry.PostID != postID {
			kept = append(kept, entry)
		}
	}
	return kept
}

// postWithImage returns a copy of the post whose first attachment shows image, or false
// when the post has no attachment or already shows an image.
func postWithImage(post *model.Post, image string) (*model.Post, bool) {
	attachments := post.Attachments()
	if len(attachments) == 0 || attachments[0].ImageURL != "" {
		return nil, false
	}
	updated := post.Clone()
	attachments[0].ImageURL = image
	updated.AddProp(model.PostPropsAttachments, attachments)
	return updated, true
}

// loadImageBackfill reads the queue. The caller holds backfillLock.
func (p *RSSFeedPlugin) loadImageBackfill() ([]imageBackfill, error) {
	value, appErr := p.API.KVGet(imageBackfillKey)
	if appErr != nil {
		return nil, appErr
	}
	queue := []imageBackfill{}
	if value == nil {
		return queue, nil
	}
	if err := json.Unmarshal(value, &queue); err != nil {
		return nil, err
	}
	return queue, nil
}

// storeImageBackfill writes the queue. The caller holds backfillLock.
func (p *RSSFeedPlugin) storeImageBackfill(queue []imageBackfill) error {
	value, err := json.Marshal(queue)
	if err != nil {
		return err
	}
	if appErr := p.API.KVSet(imageBackfillKey, value); appErr != nil {
		return appErr
	}
	return nil
}

// queueImageBackfill adds a post to the queue of posts that wait for their image
func (p *RSSFeedPlugin) queueImageBackfill(entry imageBackfill) {
	p.backfillLock.Lock()
	defer p.backfillLock.Unlock()
	queue, err := p.loadImageBackfill()
	if err != nil {
		p.API.LogError("failed to read the posts waiting for an image", "error", err.Error())
		return
	}
	queue = pruneImageBackfill(append(queue, entry), time.Now())
	if err := p.storeImageBackfill(queue); err != nil {
		p.API.LogError("failed to store the posts waiting for an image", "error", err.Error())
		return
	}
	p.API.LogInfo("the site asked for fewer requests; the image will be added to the post later",
		"url", entry.Link,
		"post_id", entry.PostID)
}

// runImageBackfill adds the deferred images to their posts until the plugin stops
func (p *RSSFeedPlugin) runImageBackfill() {
	ticker := time.NewTicker(imageBackfillTick)
	defer ticker.Stop()
	for range ticker.C {
		if !p.processHeartBeatFlag {
			return
		}
		p.backfillImages()
	}
}

// backfillImages makes one pass over the queue: for every site whose next fetch is due,
// it reads the article page of the oldest waiting post and adds its image to the post.
func (p *RSSFeedPlugin) backfillImages() {
	p.backfillLock.Lock()
	queue, err := p.loadImageBackfill()
	if err == nil {
		pruned := pruneImageBackfill(queue, time.Now())
		if len(pruned) != len(queue) {
			err = p.storeImageBackfill(pruned)
		}
		queue = pruned
	}
	p.backfillLock.Unlock()
	if err != nil {
		p.API.LogError("failed to read the posts waiting for an image", "error", err.Error())
		return
	}

	config := p.getConfiguration()
	client := ogImageClientWithHTTP(config.AllowHTTP)
	for _, entry := range nextImageBackfill(queue) {
		// The queued sites answered 429, possibly before the plugin last started, so
		// they are fetched at the slow pace even when this run has not seen a 429 yet.
		p.pacer.markLimited(entry.Host)
		if _, _, ok := p.pacer.reserve(entry.Host, time.Now()); !ok {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), ogImageTimeout)
		image, _, fetchErr := fetchArticleMetadataAttempts(ctx, entry.Link, client, config.AllowHTTP, config.fetchUserAgent(), 1)
		cancel()
		if isTooManyRequests(fetchErr) {
			p.pacer.tooManyRequests(entry.Host, time.Now())
			continue
		}
		var statusErr *statusError
		if fetchErr != nil && (!errors.As(fetchErr, &statusErr) || statusErr.code >= 500) {
			// A network error, a timeout, a body cut short or a 5xx usually passes,
			// so the entry is tried again on a later pass.
			continue
		}
		if fetchErr == nil {
			p.pacer.succeeded(entry.Host)
		}
		if fetchErr == nil && image != "" {
			p.addImageToPost(entry, image)
		} else {
			p.API.LogInfo("no image found for a post waiting for one",
				"url", entry.Link,
				"post_id", entry.PostID)
		}
		p.removeImageBackfill(entry.PostID)
	}
}

// addImageToPost shows image on the post of entry
func (p *RSSFeedPlugin) addImageToPost(entry imageBackfill, image string) {
	post, appErr := p.API.GetPost(entry.PostID)
	if appErr != nil {
		// The post was deleted, or cannot be read; there is nothing to add the image to.
		p.API.LogInfo("cannot read a post waiting for an image",
			"post_id", entry.PostID,
			"error", appErr.Error())
		return
	}
	updated, ok := postWithImage(post, image)
	if !ok {
		return
	}
	if _, appErr := p.API.UpdatePost(updated); appErr != nil {
		p.API.LogError("failed to add an image to a post",
			"post_id", entry.PostID,
			"error", appErr.Error())
		return
	}
	p.API.LogInfo("added the image to a post", "url", entry.Link, "post_id", entry.PostID)
}

// removeImageBackfill takes the entry for postID out of the queue
func (p *RSSFeedPlugin) removeImageBackfill(postID string) {
	p.backfillLock.Lock()
	defer p.backfillLock.Unlock()
	queue, err := p.loadImageBackfill()
	if err == nil {
		err = p.storeImageBackfill(withoutImageBackfill(queue, postID))
	}
	if err != nil {
		p.API.LogError("failed to update the posts waiting for an image", "error", err.Error())
	}
}
