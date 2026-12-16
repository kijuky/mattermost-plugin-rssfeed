package main

import (
	"strings"
	"testing"
	"time"

	"github.com/mmcdole/gofeed"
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
	day := func(d int) *time.Time {
		at := time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC)
		return &at
	}

	pending := []pendingItem{
		{item: &gofeed.Item{Title: "A-dec-3", PublishedParsed: day(3)}},
		{item: &gofeed.Item{Title: "A-no-date"}},
		{item: &gofeed.Item{Title: "B-dec-1", PublishedParsed: day(1)}},
		{item: &gofeed.Item{Title: "B-dec-4", PublishedParsed: day(4)}},
		{item: &gofeed.Item{Title: "B-dec-2", PublishedParsed: day(2)}},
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
