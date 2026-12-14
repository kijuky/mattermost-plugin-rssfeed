package main

import (
	"testing"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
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
