package main

import (
	"encoding/json"
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
)

func TestMaxTextLength(t *testing.T) {
	cases := map[string]int{
		`{}`:                       defaultMaxTextLength,
		`{"MaxTextLength": null}`:  defaultMaxTextLength,
		`{"MaxTextLength": ""}`:    defaultMaxTextLength,
		`{"MaxTextLength": 50}`:    50,
		`{"MaxTextLength": "200"}`: 200,
		`{"MaxTextLength": 0}`:     0,
	}
	for source, want := range cases {
		var c configuration
		if err := json.Unmarshal([]byte(source), &c); err != nil {
			t.Fatalf("%s: %v", source, err)
		}
		if got := c.maxTextLength(); got != want {
			t.Errorf("%s: got %d, want %d", source, got, want)
		}
	}
}

func TestMaxTitleLength(t *testing.T) {
	cases := map[string]int{
		`{}`:                        defaultMaxTitleLength,
		`{"MaxTitleLength": null}`:  defaultMaxTitleLength,
		`{"MaxTitleLength": ""}`:    defaultMaxTitleLength,
		`{"MaxTitleLength": 50}`:    50,
		`{"MaxTitleLength": "200"}`: 200,
		`{"MaxTitleLength": 0}`:     0,
	}
	for source, want := range cases {
		var c configuration
		if err := json.Unmarshal([]byte(source), &c); err != nil {
			t.Fatalf("%s: %v", source, err)
		}
		if got := c.maxTitleLength(); got != want {
			t.Errorf("%s: got %d, want %d", source, got, want)
		}
	}
}

func TestTitleSimilarityThreshold(t *testing.T) {
	cases := map[string]int{
		`{}`:                                 defaultTitleSimilarityThreshold,
		`{"TitleSimilarityThreshold": null}`: defaultTitleSimilarityThreshold,
		`{"TitleSimilarityThreshold": ""}`:   defaultTitleSimilarityThreshold,
		`{"TitleSimilarityThreshold": 90}`:   90,
		`{"TitleSimilarityThreshold": "60"}`: 60,
		`{"TitleSimilarityThreshold": 0}`:    0,
	}
	for source, want := range cases {
		var c configuration
		if err := json.Unmarshal([]byte(source), &c); err != nil {
			t.Fatalf("%s: %v", source, err)
		}
		if got := c.titleSimilarityThreshold(); got != want {
			t.Errorf("%s: got %d, want %d", source, got, want)
		}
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

// 未設定なら記事ページを取得する。設定を足す前からの動きを変えない。
func TestFetchArticlePages(t *testing.T) {
	for source, want := range map[string]bool{
		`{}`:                           true,
		`{"FetchArticlePages": null}`:  true,
		`{"FetchArticlePages": true}`:  true,
		`{"FetchArticlePages": false}`: false,
	} {
		var c configuration
		if err := json.Unmarshal([]byte(source), &c); err != nil {
			t.Fatalf("%s: %s", source, err)
		}
		if got := c.fetchArticlePages(); got != want {
			t.Errorf("%s: fetchArticlePages() = %t, want %t", source, got, want)
		}
	}
}
