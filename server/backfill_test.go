package main

import (
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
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
	updated, ok := postWithImage(post, "https://contents.oricon.co.jp/upimg/news/a.jpg")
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

	if _, ok := postWithImage(updated, "https://example.com/b.jpg"); ok {
		t.Error("a post that already shows an image was updated")
	}
	if _, ok := postWithImage(&model.Post{Id: "plain"}, "https://example.com/b.jpg"); ok {
		t.Error("a post without attachments was updated")
	}
}
