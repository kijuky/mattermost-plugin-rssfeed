package main

import (
	"context"
	"encoding/json"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
)

// imageBackfillKey は、バックフィルキューを入れる KV のキー。
const imageBackfillKey = "image_backfill"

// imageBackfillMaxAge は投稿が画像を待つ長さ。1 日遅れの画像は、投稿を編集してまで足す
// 値打ちが無い。
const imageBackfillMaxAge = 24 * time.Hour

// imageBackfillMaxEntries はキューの上限。応答しないホストの投稿でキューが際限なく伸びないように。
// 古いものから捨てる。
const imageBackfillMaxEntries = 500

// imageBackfillTick はバックフィルキューを走査する間隔。ホストごとの取得の間隔は hostPacer が
// 決め、これは遅延の上限を決めるだけ。
const imageBackfillTick = 15 * time.Second

// imageBackfill は、記事ページを取得できずに、サイトのサムネイル無しで作った投稿。原因は、
// 時間が経てば解消するエラー（isTransient）か、ホストが 429 後の待機時間内だったこと
// （hostPacer）。投稿は画像なしか、本文の画像で代えてある。後で記事ページを取得し直し、
// og:image か twitter:image があれば、投稿の画像をそれにする。
type imageBackfill struct {
	PostID string `json:"post_id"`
	Link   string `json:"link"`
	Host   string `json:"host"`
	// Fallback は、投稿に代わりに出した本文の画像。無ければ空。投稿の画像がこれのままの
	// ときだけ差し替える
	Fallback string `json:"fallback,omitempty"`
	// Added は投稿を作った時刻（Unix ミリ秒）
	Added int64 `json:"added"`
}

// pruneImageBackfill は、imageBackfillMaxAge より古いものと、imageBackfillMaxEntries を
// 超えた古いものをキューから除く。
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

// nextImageBackfill は、ホストごとにキューの最も古いものを返す。1 回の走査で、1 つのホストから
// 取得するのは 1 ページまで。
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

// withoutImageBackfill は、postID のものを除いたキューを返す。
func withoutImageBackfill(queue []imageBackfill, postID string) []imageBackfill {
	kept := []imageBackfill{}
	for _, entry := range queue {
		if entry.PostID != postID {
			kept = append(kept, entry)
		}
	}
	return kept
}

// postWithImage は、最初の添付に image を出した投稿の複製を返す。添付が無いか、添付の画像が
// fallback（代わりに出した本文の画像。無ければ空）と違うときは false。投稿を後から別の
// 画像にした人の編集を上書きしないため。
func postWithImage(post *model.Post, fallback, image string) (*model.Post, bool) {
	attachments := post.Attachments()
	if len(attachments) == 0 || attachments[0].ImageURL != fallback {
		return nil, false
	}
	updated := post.Clone()
	attachments[0].ImageURL = image
	updated.AddProp(model.PostPropsAttachments, attachments)
	return updated, true
}

// loadImageBackfill はキューを読む。呼ぶ側が backfillLock を持つ。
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

// storeImageBackfill はキューを書く。呼ぶ側が backfillLock を持つ。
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

// queueImageBackfill は投稿をバックフィルキューに追加する。cause は記事ページの取得の
// エラーで、ホストが 429 後の待機時間内で取得しなかったときは nil。
func (p *RSSFeedPlugin) queueImageBackfill(entry imageBackfill, cause error) {
	p.backfillLock.Lock()
	defer p.backfillLock.Unlock()
	queue, err := p.loadImageBackfill()
	if err != nil {
		p.API.LogError("failed to read the posts waiting for an image", "error", err.Error())
		return
	}
	queue = append(queue, entry)
	kept := pruneImageBackfill(queue, time.Now())
	if err := p.storeImageBackfill(kept); err != nil {
		p.API.LogError("failed to store the posts waiting for an image", "error", err.Error())
		return
	}
	p.logDroppedImageBackfill(queue, kept)
	reason := "the host is in its wait time after a 429"
	if cause != nil {
		reason = cause.Error()
	}
	p.API.LogInfo("the article page cannot be fetched for now; the image of the post will be chosen again later",
		"url", entry.Link,
		"post_id", entry.PostID,
		"fallback", entry.Fallback,
		"reason", reason)
}

// logDroppedImageBackfill は、queue にあって kept に無い投稿を、画像を追加できなかったとして
// ログに出す。画像があるはずの投稿なので warn にする。
func (p *RSSFeedPlugin) logDroppedImageBackfill(queue, kept []imageBackfill) {
	keptIDs := map[string]bool{}
	for _, entry := range kept {
		keptIDs[entry.PostID] = true
	}
	for _, entry := range queue {
		if !keptIDs[entry.PostID] {
			p.logBackfillGivenUp(entry, "its article page could not be fetched in time")
		}
	}
}

// runImageBackfill は stop が閉じるまで、バックフィルキューの投稿に画像を追加する。
func (p *RSSFeedPlugin) runImageBackfill(stop <-chan struct{}) {
	ticker := time.NewTicker(imageBackfillTick)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			p.backfillImages()
		}
	}
}

// backfillImages はバックフィルキューを 1 回走査する。次回の取得時刻を過ぎたホストごとに、
// 最も古い投稿の記事ページを取得し、投稿に画像を追加する。
func (p *RSSFeedPlugin) backfillImages() {
	p.backfillLock.Lock()
	queue, err := p.loadImageBackfill()
	if err == nil {
		pruned := pruneImageBackfill(queue, time.Now())
		if len(pruned) != len(queue) {
			if err = p.storeImageBackfill(pruned); err == nil {
				p.logDroppedImageBackfill(queue, pruned)
			}
		}
		queue = pruned
	}
	p.backfillLock.Unlock()
	if err != nil {
		p.API.LogError("failed to read the posts waiting for an image", "error", err.Error())
		return
	}

	fetcher := p.articleFetcher(p.getConfiguration())
	if !fetcher.fetchPages {
		// 設定で記事ページを取得しない間は、キューの投稿を取得し直さない。24 時間を超えた
		// ものは上で削除する
		return
	}
	for _, entry := range nextImageBackfill(queue) {
		// キューにあるホストは、記事ページの取得に失敗したことがある。プラグインの再起動の
		// 前に 429 を返したかもしれないので、今回の起動で 429 を受けていなくても、
		// limitedHostGap の間隔で取得する。
		p.pacer.markLimited(entry.Host)
		if _, _, ok := p.pacer.reserve(entry.Host, time.Now()); !ok {
			continue
		}
		ctx := context.Background()
		page, fetchErr := fetcher.fetch(ctx, entry.Link, 1)
		if p.pacer.record(entry.Host, fetchErr, time.Now()) {
			continue
		}
		if fetchErr != nil && isTransient(fetchErr) {
			// 後の巡回で試し直す
			continue
		}
		switch {
		case fetchErr != nil:
			p.logBackfillGivenUp(entry, "the article page cannot be fetched", "error", fetchErr.Error())
		default:
			image, rejected := fetcher.pickImage(ctx, page.images)
			for _, err := range rejected {
				p.API.LogInfo("an image candidate is not valid; tried the next one", "url", entry.Link, "error", err.Error())
			}
			switch {
			case image != "":
				p.addImageToPost(entry, image)
			case len(rejected) > 0:
				p.logBackfillGivenUp(entry, "no image candidate is valid")
			default:
				// 記事ページが画像を示していない。画像を出さないサイトでは普通のこと
				p.API.LogInfo("the article page names no image for a post waiting for one",
					"url", entry.Link,
					"post_id", entry.PostID,
					"fallback", entry.Fallback)
			}
		}
		p.removeImageBackfill(entry.PostID)
	}
}

// logBackfillGivenUp は、記事ページの画像をあきらめたことをログに出す。投稿を本文の画像で
// 代えてあれば、画像は出ているので info。画像が無ければ、あるはずの画像が出ていないので warn。
func (p *RSSFeedPlugin) logBackfillGivenUp(entry imageBackfill, reason string, keyValues ...any) {
	keyValues = append([]any{"url", entry.Link, "post_id", entry.PostID}, keyValues...)
	if entry.Fallback != "" {
		p.API.LogInfo("kept the image from the item's text because "+reason, append(keyValues, "image", entry.Fallback)...)
		return
	}
	p.API.LogWarn("gave up adding an image to a post because "+reason, keyValues...)
}

// addImageToPost は entry の投稿に image を出す。本文の画像で代えてあれば差し替える。
func (p *RSSFeedPlugin) addImageToPost(entry imageBackfill, image string) {
	post, appErr := p.API.GetPost(entry.PostID)
	if appErr != nil {
		// 投稿が消されたか読めない。画像を足す先が無い。
		p.API.LogInfo("cannot read a post waiting for an image",
			"post_id", entry.PostID,
			"error", appErr.Error())
		return
	}
	updated, ok := postWithImage(post, entry.Fallback, image)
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

// removeImageBackfill は postID のものをキューから除く。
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
