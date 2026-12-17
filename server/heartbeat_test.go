package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mmcdole/gofeed/v2"
)

func TestHeartbeatDuration(t *testing.T) {
	// 「今」を固定し、cron の期待値を毎回同じにする
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name      string
		heartbeat string
		want      time.Duration
		wantErr   bool
	}{
		{"empty uses the default", "", defaultHeartbeat, false},
		{"one minute is valid", "1", time.Minute, false},
		{"a larger value is valid", "60", time.Hour, false},
		{"zero falls back to the default", "0", defaultHeartbeat, true},
		{"a negative value falls back to the default", "-5", defaultHeartbeat, true},
		{"an unparsable value falls back to the default", "abc", defaultHeartbeat, true},
		{"an every-five-minutes cron expression is valid", "*/5 * * * *", 5 * time.Minute, false},
		{"an hourly cron expression waits until the next hour", "0 * * * *", time.Hour, false},
		{"a daily cron expression waits until the next midnight", "0 0 * * *", 12 * time.Hour, false},
		{"an @every descriptor is valid", "@every 10m", 10 * time.Minute, false},
		{"a wrong field count falls back to the default", "* * *", defaultHeartbeat, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := heartbeatDuration(tt.heartbeat, now)
			if got != tt.want {
				t.Errorf("heartbeatDuration(%q) = %v, want %v", tt.heartbeat, got, tt.want)
			}
			if (err != nil) != tt.wantErr {
				t.Errorf("heartbeatDuration(%q) error = %v, wantErr %v", tt.heartbeat, err, tt.wantErr)
			}
		})
	}
}

// 2 つのフィードの項目は時間で入り組み、フィードごとに集められる。
func TestSortPending(t *testing.T) {
	day := func(d int) time.Time {
		return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC)
	}

	pending := []pendingItem{
		{item: &gofeed.Item{Title: "A-dec-3", Published: day(3)}},
		{item: &gofeed.Item{Title: "A-no-date"}},
		{item: &gofeed.Item{Title: "B-dec-1", Published: day(1)}},
		{item: &gofeed.Item{Title: "B-dec-4", Published: day(4)}},
		{item: &gofeed.Item{Title: "B-dec-2", Published: day(2)}},
		{item: &gofeed.Item{Title: "B-no-date"}},
	}

	sortPending(pending)

	// 日時のある項目が日時の順に先に並び、日時の無い項目は集めた順に最後に並ぶ
	got := []string{}
	for _, entry := range pending {
		got = append(got, entry.item.Title)
	}
	if want := "B-dec-1,B-dec-2,A-dec-3,B-dec-4,A-no-date,B-no-date"; strings.Join(got, ",") != want {
		t.Errorf("unexpected order: got %v, want %v", got, want)
	}
}

// seenRecorder は、投稿のたびに、その時点で KV に保存されている既読のキーを記録する。
type seenRecorder struct {
	postStore
	key        string
	seenAtPost [][]string
}

func (r *seenRecorder) CreatePost(post *model.Post) (*model.Post, *model.AppError) {
	var subscriptions Subscriptions
	if err := json.Unmarshal(r.values[subscriptionsKey], &subscriptions); err != nil {
		return nil, model.NewAppError("CreatePost", "test", nil, err.Error(), http.StatusInternalServerError)
	}
	r.seenAtPost = append(r.seenAtPost, subscriptions.Subscriptions[r.key].Seen)
	return r.postStore.CreatePost(post)
}

// 投稿の途中でプラグインが止まっても投稿し直さないよう、既読は投稿するたびに保存する。
func TestProcessChannelStoresSeenAfterEachPost(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<rss version="2.0"><channel><title>Example</title>
<item><title>Second</title><guid>b</guid><pubDate>Tue, 15 Dec 2026 00:00:00 GMT</pubDate></item>
<item><title>First</title><guid>a</guid><pubDate>Mon, 14 Dec 2026 00:00:00 GMT</pubDate></item>
<item><title>Old</title><guid>old</guid><pubDate>Sun, 13 Dec 2026 00:00:00 GMT</pubDate></item>
</channel></rss>`))
	}))
	defer server.Close()

	subscription := &Subscription{ChannelID: "channel", URL: server.URL + "/feed", Seen: []string{"guid:old"}}
	key := subscriptionKey(subscription.ChannelID, subscription.URL)
	stored, err := json.Marshal(&Subscriptions{Subscriptions: map[string]*Subscription{key: subscription}})
	if err != nil {
		t.Fatal(err)
	}
	api := &seenRecorder{
		postStore: postStore{logRecorder: logRecorder{fakeKV: fakeKV{values: map[string][]byte{subscriptionsKey: stored}}}, posts: map[string]*model.Post{}},
		key:       key,
	}
	p := &RSSFeedPlugin{pacer: newHostPacer(), articleClient: http.DefaultClient}
	p.SetAPI(api)
	fetchPages := false
	p.setConfiguration(&configuration{AllowHTTP: true, FetchArticlePages: &fetchPages})

	p.processChannel([]*Subscription{subscription})

	if len(api.seenAtPost) != 2 {
		t.Fatalf("posted %d items, want 2", len(api.seenAtPost))
	}
	if !slices.Contains(api.seenAtPost[1], "guid:a") {
		t.Errorf("the first posted item was not stored as seen before the second post: %v", api.seenAtPost[1])
	}
}
