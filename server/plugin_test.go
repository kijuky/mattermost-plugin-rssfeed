package main

import (
	"strings"
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mmcdole/gofeed"
)

func TestHeartbeatDuration(t *testing.T) {
	// A fixed "now" makes the cron expectations deterministic.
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

func TestConfigurationWillBeSaved(t *testing.T) {
	tests := []struct {
		name    string
		newCfg  *model.Config
		wantErr bool
	}{
		{
			"a nil configuration is accepted",
			nil,
			false,
		},
		{
			"a configuration without plugin settings is accepted",
			&model.Config{},
			false,
		},
		{
			"another plugin's settings are not ours",
			&model.Config{PluginSettings: model.PluginSettings{
				Plugins: map[string]map[string]any{"other": {"Heartbeat": "abc"}},
			}},
			false,
		},
		{
			"a missing heartbeat falls back to the default and is accepted",
			&model.Config{PluginSettings: model.PluginSettings{
				Plugins: map[string]map[string]any{manifest.ID: {}},
			}},
			false,
		},
		{
			"an empty heartbeat is accepted",
			&model.Config{PluginSettings: model.PluginSettings{
				Plugins: map[string]map[string]any{manifest.ID: {"Heartbeat": ""}},
			}},
			false,
		},
		{
			"a cron expression is accepted",
			&model.Config{PluginSettings: model.PluginSettings{
				Plugins: map[string]map[string]any{manifest.ID: {"Heartbeat": "*/10 * * * *"}},
			}},
			false,
		},
		{
			"an unparsable heartbeat is rejected",
			&model.Config{PluginSettings: model.PluginSettings{
				Plugins: map[string]map[string]any{manifest.ID: {"Heartbeat": "abc"}},
			}},
			true,
		},
		{
			"a zero heartbeat is rejected",
			&model.Config{PluginSettings: model.PluginSettings{
				Plugins: map[string]map[string]any{manifest.ID: {"Heartbeat": "0"}},
			}},
			true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &RSSFeedPlugin{}
			gotCfg, err := p.ConfigurationWillBeSaved(tt.newCfg)
			if gotCfg != nil {
				t.Errorf("ConfigurationWillBeSaved() replaced the configuration: %v", gotCfg)
			}
			if (err != nil) != tt.wantErr {
				t.Errorf("ConfigurationWillBeSaved() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// The items of two feeds interleave in time and are collected feed by feed.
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

	// The dated items go first in date order, and the items whose feed gives no
	// date go last in the order they were collected in.
	got := []string{}
	for _, entry := range pending {
		got = append(got, entry.item.Title)
	}
	if want := "B-dec-1,B-dec-2,A-dec-3,B-dec-4,A-no-date,B-no-date"; strings.Join(got, ",") != want {
		t.Errorf("unexpected order: got %v, want %v", got, want)
	}
}
