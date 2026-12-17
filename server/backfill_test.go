package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mmcdole/gofeed/v2"
)

func TestPruneImageBackfill(t *testing.T) {
	now := time.Date(2026, 12, 16, 18, 38, 0, 0, time.UTC)
	queue := []imageBackfill{
		{PostID: "old", Added: now.Add(-imageBackfillMaxAge - time.Second).UnixMilli()},
		{PostID: "edge", Added: now.Add(-imageBackfillMaxAge).UnixMilli()},
		{PostID: "new", Added: now.UnixMilli()},
	}
	got := pruneImageBackfill(queue, now)
	if len(got) != 2 || got[0].PostID != "edge" || got[1].PostID != "new" {
		t.Errorf("got %+v, want edge and new", got)
	}

	full := []imageBackfill{}
	for i := range imageBackfillMaxEntries + 2 {
		full = append(full, imageBackfill{PostID: string(rune('a' + i%26)), Added: now.UnixMilli() + int64(i)})
	}
	got = pruneImageBackfill(full, now)
	if len(got) != imageBackfillMaxEntries || got[0].Added != full[2].Added {
		t.Errorf("kept %d entries starting at %d, want %d starting at %d", len(got), got[0].Added, imageBackfillMaxEntries, full[2].Added)
	}
}

func TestNextImageBackfillTakesTheOldestOfEachSite(t *testing.T) {
	queue := []imageBackfill{
		{PostID: "1", Host: "www.oricon.co.jp"},
		{PostID: "2", Host: "www.oricon.co.jp"},
		{PostID: "3", Host: "example.com"},
		{PostID: "4", Host: "example.com"},
	}
	got := nextImageBackfill(queue)
	if len(got) != 2 || got[0].PostID != "1" || got[1].PostID != "3" {
		t.Errorf("got %+v, want posts 1 and 3", got)
	}
}

func TestWithoutImageBackfill(t *testing.T) {
	queue := []imageBackfill{{PostID: "1"}, {PostID: "2"}}
	got := withoutImageBackfill(queue, "1")
	if len(got) != 1 || got[0].PostID != "2" {
		t.Errorf("got %+v, want post 2 only", got)
	}
}

func TestPostWithImage(t *testing.T) {
	post := &model.Post{Id: "post"}
	post.AddProp(model.PostPropsAttachments, []any{
		map[string]any{"title": "ORICON", "title_link": "https://www.oricon.co.jp/news/2500215/full/"},
	})
	updated, ok := postWithImage(post, "", "https://contents.oricon.co.jp/upimg/news/a.jpg")
	if !ok {
		t.Fatal("no update")
	}
	attachments := updated.Attachments()
	if len(attachments) != 1 || attachments[0].ImageURL != "https://contents.oricon.co.jp/upimg/news/a.jpg" || attachments[0].Title != "ORICON" {
		t.Errorf("attachments %+v", attachments)
	}
	if post.Attachments()[0].ImageURL != "" {
		t.Error("the original post was changed")
	}

	if _, ok := postWithImage(updated, "", "https://example.com/b.jpg"); ok {
		t.Error("a post that already shows an image was updated")
	}

	// 本文の画像で代えた投稿は、その画像のままなら差し替える。ほかの画像なら変えない
	replaced, ok := postWithImage(updated, "https://contents.oricon.co.jp/upimg/news/a.jpg", "https://example.com/og.png")
	if !ok || replaced.Attachments()[0].ImageURL != "https://example.com/og.png" {
		t.Errorf("the fallback image was not replaced: %t", ok)
	}
	if _, ok := postWithImage(updated, "https://example.com/other.jpg", "https://example.com/og.png"); ok {
		t.Error("a post that shows another image was updated")
	}
	if _, ok := postWithImage(&model.Post{Id: "plain"}, "", "https://example.com/b.jpg"); ok {
		t.Error("a post without attachments was updated")
	}
}

// logRecorder は fakeKV に、出したログのメッセージを残す。
type logRecorder struct {
	fakeKV
	warnings []string
	infos    []string
}

func (r *logRecorder) LogWarn(msg string, _ ...any) { r.warnings = append(r.warnings, msg) }
func (r *logRecorder) LogInfo(msg string, _ ...any) { r.infos = append(r.infos, msg) }

// 画像を追加できないまま 24 時間を超えて削除した投稿は、画像があるはずなので warn に出す。
func TestBackfillWarnsAboutExpiredPosts(t *testing.T) {
	api := &logRecorder{fakeKV: fakeKV{values: map[string][]byte{}}}
	p := &RSSFeedPlugin{pacer: newHostPacer()}
	p.SetAPI(api)
	expired := imageBackfill{PostID: "old", Link: "https://example.com/old", Host: "example.com", Added: time.Now().Add(-25 * time.Hour).UnixMilli()}
	if err := p.storeImageBackfill([]imageBackfill{expired}); err != nil {
		t.Fatal(err)
	}

	p.backfillImages()

	queue, err := p.loadImageBackfill()
	if err != nil || len(queue) != 0 {
		t.Errorf("queue %v, error %v; want the expired post removed", queue, err)
	}
	if len(api.warnings) != 1 || !strings.Contains(api.warnings[0], "gave up adding an image") {
		t.Errorf("warnings %q, want one about giving up the expired post", api.warnings)
	}
}

// postStore は投稿の作成・取得・更新も持つ logRecorder。
type postStore struct {
	logRecorder
	posts map[string]*model.Post
}

func (s *postStore) CreatePost(post *model.Post) (*model.Post, *model.AppError) {
	created := post.Clone()
	created.Id = fmt.Sprintf("post%d", len(s.posts)+1)
	created.CreateAt = model.GetMillis()
	s.posts[created.Id] = created
	return created.Clone(), nil
}

func (s *postStore) GetPost(id string) (*model.Post, *model.AppError) {
	return s.posts[id].Clone(), nil
}

func (s *postStore) UpdatePost(post *model.Post) (*model.Post, *model.AppError) {
	s.posts[post.Id] = post.Clone()
	return post, nil
}

// 記事ページの取得を後に回した投稿は、本文の画像で代えて投稿し、後で記事ページの og:image に
// 差し替える。フィードの画像で投稿したものは、後で選び直さない。
func TestBackfillReplacesTheFallbackImage(t *testing.T) {
	var pageUp bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !pageUp {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`<html><head><meta property="og:image" content="https://example.com/og.png"></head></html>`))
	}))
	defer server.Close()
	shortRetryDelay(t)

	api := &postStore{logRecorder: logRecorder{fakeKV: fakeKV{values: map[string][]byte{}}}, posts: map[string]*model.Post{}}
	p := &RSSFeedPlugin{pacer: newHostPacer(), articleClient: http.DefaultClient}
	p.SetAPI(api)
	p.setConfiguration(&configuration{AllowHTTP: true})
	feed := &gofeed.Feed{Title: "Example", Link: server.URL}
	items := parse(t, `<rss version="2.0"><channel><title>Example</title>
<item><title>Body</title><link>`+server.URL+`/body</link><description><![CDATA[<img src="https://example.com/body.png" />]]></description></item>
<item><title>Feed</title><link>`+server.URL+`/feed</link><enclosure url="https://example.com/feed.png" type="image/png" length="0"/></item>
</channel></rss>`).Items

	for _, item := range items {
		if err := p.createBotPost(t.Context(), &Subscription{ChannelID: "channel", URL: server.URL + "/rss.xml"}, feed, &item); err != nil {
			t.Fatal(err)
		}
	}
	image := func(id string) string { return api.posts[id].Attachments()[0].ImageURL }
	if image("post1") != "https://example.com/body.png" || image("post2") != "https://example.com/feed.png" {
		t.Fatalf("posted with %q and %q, want the body image and the feed image", image("post1"), image("post2"))
	}
	queue, _ := p.loadImageBackfill()
	if len(queue) != 1 || queue[0].PostID != "post1" || queue[0].Fallback != "https://example.com/body.png" {
		t.Fatalf("queue %+v, want only the post with the fallback image", queue)
	}

	pageUp = true
	// バックフィルはホストを 429 後と同じ間隔で取得する。間隔を待たずに取得させる
	p.pacer = newHostPacer()
	p.backfillImages()
	if image("post1") != "https://example.com/og.png" {
		t.Errorf("image %q, want the og:image", image("post1"))
	}
	if queue, _ := p.loadImageBackfill(); len(queue) != 0 {
		t.Errorf("queue %+v, want it empty", queue)
	}
}

// 本文の画像で代えた投稿は、記事ページをあきらめても画像は出ているので info に出す。
func TestBackfillGiveUpKeepsTheFallbackImage(t *testing.T) {
	api := &logRecorder{fakeKV: fakeKV{values: map[string][]byte{}}}
	p := &RSSFeedPlugin{pacer: newHostPacer()}
	p.SetAPI(api)
	expired := imageBackfill{PostID: "old", Link: "https://example.com/old", Host: "example.com", Fallback: "https://example.com/body.png", Added: time.Now().Add(-25 * time.Hour).UnixMilli()}
	if err := p.storeImageBackfill([]imageBackfill{expired}); err != nil {
		t.Fatal(err)
	}

	p.backfillImages()

	if len(api.warnings) != 0 || len(api.infos) != 1 || !strings.Contains(api.infos[0], "kept the image from the item's text") {
		t.Errorf("warnings %q, infos %q; want one info that the fallback image is kept", api.warnings, api.infos)
	}
}

// 記事ページが 401 か 403 を返したら、購読に印を付けて warn を 1 回出し、以後は記事ページを
// 取得しない。404 は記事ごとの返事なので印を付けない。
func TestRefusedArticlePagesStopFetching(t *testing.T) {
	for _, tt := range []struct {
		status      int
		wantRefused bool
		wantHits    int
	}{
		{http.StatusForbidden, true, 1},
		{http.StatusUnauthorized, true, 1},
		{http.StatusNotFound, false, 3},
	} {
		t.Run(fmt.Sprint(tt.status), func(t *testing.T) {
			hits := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits++
				w.WriteHeader(tt.status)
			}))
			defer server.Close()

			api := &postStore{logRecorder: logRecorder{fakeKV: fakeKV{values: map[string][]byte{}}}, posts: map[string]*model.Post{}}
			p := &RSSFeedPlugin{pacer: newHostPacer(), articleClient: http.DefaultClient}
			p.SetAPI(api)
			p.setConfiguration(&configuration{AllowHTTP: true})
			subscription := &Subscription{ChannelID: "channel", URL: server.URL + "/rss.xml"}
			feed := &gofeed.Feed{Title: "Example", Link: server.URL}
			for i := range 3 {
				item := &gofeed.Item{Title: fmt.Sprint("Item ", i), Link: fmt.Sprintf("%s/article/%d", server.URL, i)}
				if err := p.createBotPost(t.Context(), subscription, feed, item); err != nil {
					t.Fatal(err)
				}
			}

			if subscription.PagesRefused != tt.wantRefused || hits != tt.wantHits {
				t.Errorf("refused %t, article page requests %d; want %t, %d", subscription.PagesRefused, hits, tt.wantRefused, tt.wantHits)
			}
			refusals := 0
			for _, warning := range api.warnings {
				if strings.Contains(warning, "stopped fetching the article pages") {
					refusals++
				}
			}
			if tt.wantRefused && (refusals != 1 || len(api.warnings) != 1) {
				t.Errorf("warnings %q, want only one about the refusal", api.warnings)
			}
			if !tt.wantRefused && refusals != 0 {
				t.Errorf("warnings %q, want none about a refusal", api.warnings)
			}
		})
	}
}
