package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
)

// configuration はシステムコンソールのプラグインの設定。公開のフィールドは
// OnConfigurationChange で Mattermost の設定から読む。設定はいつでも変わり、フックは並行に
// 呼ばれるので、読み書きは getConfiguration・setConfiguration を通す。変わるたびに丸ごと
// 作り直し、作った後は書き換えない。
type configuration struct {
	Heartbeat                string
	MaxTextLength            optionalInt
	MaxTitleLength           optionalInt
	TitleSimilarityThreshold optionalInt
	AllowHTTP                bool
	UserAgent                string
	VerifyImages             bool
	// FetchArticlePages は未設定なら nil。既定はオン（fetchArticlePages）
	FetchArticlePages *bool

	TranslateEndpoint string
	TranslateAPIKey   string
	TranslateTarget   string
}

// defaultMaxTextLength は本文の長さが設定されていないときの長さ。
const defaultMaxTextLength = 100

// defaultMaxTitleLength はタイトルの長さが設定されていないときの長さ。
const defaultMaxTitleLength = 30

// defaultTitleSimilarityThreshold は、似かたのしきい値が設定されていないときの値。
const defaultTitleSimilarityThreshold = 70

// fetchArticlePages は、投稿の画像とアイコンのために記事ページを取得するかを返す。未設定なら
// 取得する。設定を足す前からの動きを変えないため。
func (c *configuration) fetchArticlePages() bool {
	return c.FetchArticlePages == nil || *c.FetchArticlePages
}

// translateEnabled は、投稿を訳すかどうかを返す。訳す先の言語とエンドポイントの両方が要る。
func (c *configuration) translateEnabled() bool {
	return strings.TrimSpace(c.TranslateTarget) != "" && strings.TrimSpace(c.TranslateEndpoint) != ""
}

// fetchUserAgent は、プラグインが外へ出す要求（フィードと記事ページ）の User-Agent を返す。
// プラグインの名前に 403 を返すサイトがあるので、管理者が設定で置き換えられる。
func (c *configuration) fetchUserAgent() string {
	if userAgent := strings.TrimSpace(c.UserAgent); userAgent != "" {
		return userAgent
	}
	return userAgent()
}

// maxTextLength は投稿する本文の文字数。0 以下なら全部。
func (c *configuration) maxTextLength() int {
	if !c.MaxTextLength.set {
		return defaultMaxTextLength
	}
	return c.MaxTextLength.value
}

// maxTitleLength は投稿するタイトルの文字数。0 以下なら全部。
func (c *configuration) maxTitleLength() int {
	if !c.MaxTitleLength.set {
		return defaultMaxTitleLength
	}
	return c.MaxTitleLength.value
}

// titleSimilarityThreshold は、本文をタイトルの繰り返しと見なして投稿から外す似かた
// （0〜100 の百分率）。0 以下なら判定しない。
func (c *configuration) titleSimilarityThreshold() int {
	if !c.TitleSimilarityThreshold.set {
		return defaultTitleSimilarityThreshold
	}
	return c.TitleSimilarityThreshold.value
}

// optionalInt は、設定されたかどうかも覚える数の設定。空のときに既定値を使うため。
// システムコンソールは数の設定を JSON の数でも文字列でも保存する。
type optionalInt struct {
	value int
	set   bool
}

func (o *optionalInt) UnmarshalJSON(data []byte) error {
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch v := raw.(type) {
	case nil:
		*o = optionalInt{}
	case float64:
		*o = optionalInt{value: int(v), set: true}
	case string:
		if strings.TrimSpace(v) == "" {
			*o = optionalInt{}
			return nil
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return fmt.Errorf("not a number: %q", v)
		}
		*o = optionalInt{value: n, set: true}
	default:
		return fmt.Errorf("not a number: %s", data)
	}
	return nil
}

// getConfiguration は今の設定を返す。返した設定は書き換えない。
func (p *RSSFeedPlugin) getConfiguration() *configuration {
	p.configurationLock.RLock()
	defer p.configurationLock.RUnlock()

	if p.configuration == nil {
		return &configuration{}
	}

	return p.configuration
}

// setConfiguration は設定を置き換える。今の設定と同じものを渡すのは、複製せずに書き換えた
// ということなので panic にする。
func (p *RSSFeedPlugin) setConfiguration(configuration *configuration) {
	p.configurationLock.Lock()
	defer p.configurationLock.Unlock()

	if configuration != nil && p.configuration == configuration {
		panic("setConfiguration called with the existing configuration")
	}

	p.configuration = configuration
}

// OnConfigurationChange は設定が変わったかもしれないときに呼ばれる。
func (p *RSSFeedPlugin) OnConfigurationChange() error {
	var configuration = new(configuration)

	if err := p.API.LoadPluginConfiguration(configuration); err != nil {
		return fmt.Errorf("failed to load plugin configuration: %w", err)
	}

	p.setConfiguration(configuration)

	// 定期実行のループを起こし、新しい間隔をすぐ効かせる。OnActivate の前は channel が nil で、
	// nil への送信は default に落ちる。
	select {
	case p.configChanged <- struct{}{}:
	default:
	}

	return nil
}

// ConfigurationWillBeSaved は、使えない Heartbeat の値の保存を断る。黙って既定の間隔に
// するのではなく、システムコンソールの保存ボタンの横にエラーを出すため。設定ファイルを
// 直接書き換えたときはこのフックを通らないので、定期実行のループも既定の間隔に戻す。
func (p *RSSFeedPlugin) ConfigurationWillBeSaved(newCfg *model.Config) (*model.Config, error) {
	if newCfg == nil || newCfg.PluginSettings.Plugins == nil {
		return nil, nil
	}

	data, ok := newCfg.PluginSettings.Plugins[manifest.ID]
	if !ok {
		return nil, nil
	}

	heartbeat, _ := data["Heartbeat"].(string)
	if _, err := heartbeatDuration(heartbeat, time.Now()); err != nil {
		appErr := model.NewAppError("rssfeed.ConfigurationWillBeSaved", "app.save_config.plugin_hook_error", nil, "", http.StatusBadRequest)
		appErr.SkipTranslation = true
		appErr.Message = err.Error()
		return nil, appErr
	}

	return nil, nil
}
