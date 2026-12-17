package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/mmcdole/gofeed"
)

// translateTimeout は 1 件の項目（タイトルと本文）の翻訳の上限。
const translateTimeout = 30 * time.Second

// translateRequest は LibreTranslate の /translate への要求の本文。
type translateRequest struct {
	Q      string `json:"q"`
	Source string `json:"source"`
	Target string `json:"target"`
	Format string `json:"format"`
	APIKey string `json:"api_key,omitempty"`
}

// translateResponse は LibreTranslate の /translate の成功の応答の本文。
type translateResponse struct {
	TranslatedText string `json:"translatedText"`
	// DetectedLanguage は source が "auto" のときだけ返る
	DetectedLanguage *detectedLanguage `json:"detectedLanguage,omitempty"`
}

// detectedLanguage は、サービスが判定した原文の言語。
type detectedLanguage struct {
	Language   string  `json:"language"`
	Confidence float64 `json:"confidence"`
}

// translation は訳文と、サービスが判定した原文の言語。判定した言語は source が "auto" の
// ときだけ入る。
type translation struct {
	text     string
	language string
}

// translate は LibreTranslate 互換のエンドポイントで text を訳す。format は "text" か "html"。
// source を "auto" にすると、サービスが言語を判定し、それを返す。
func translate(ctx context.Context, endpoint, apiKey, source, target, format, text string) (translation, error) {
	body, err := json.Marshal(translateRequest{
		Q:      text,
		Source: source,
		Target: target,
		Format: format,
		APIKey: apiKey,
	})
	if err != nil {
		return translation{}, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return translation{}, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return translation{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return translation{}, fmt.Errorf("translate returned %s", resp.Status)
	}

	var result translateResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return translation{}, err
	}
	if result.TranslatedText == "" {
		return translation{}, fmt.Errorf("translate returned an empty translation")
	}
	translated := translation{text: result.TranslatedText}
	if result.DetectedLanguage != nil {
		translated.language = result.DetectedLanguage.Language
	}
	return translated, nil
}

// primaryLanguage は地域を除いた言語コードを返す。"en-us" と "en" を同じに扱うため。
func primaryLanguage(lang string) string {
	lang = strings.ToLower(strings.TrimSpace(lang))
	if i := strings.IndexAny(lang, "-_"); i >= 0 {
		return lang[:i]
	}
	return lang
}

// needsTranslation は、feedLanguage のフィードを target に訳すかどうかを返す。言語を
// 書いていないフィードは常に訳し、言語の判定はサービスに任せる。
func needsTranslation(feedLanguage, target string) bool {
	source := primaryLanguage(feedLanguage)
	if source == "" {
		return true
	}
	return source != primaryLanguage(target)
}

// translateItem は項目のタイトルと本文を訳す。訳せなかった部分は元のままにし、翻訳の
// サービスが壊れていても投稿は止めない。
//
// 言語を書いていないフィードでは、本文を先に訳し、サービスが本文で判定した言語でタイトルを
// 訳す。漢字の多い短い見出しは、それだけでは英語と判定されることがあり（confidence 0）、
// 日本語の見出しが英語として訳されて壊れる。長い本文なら判定が当たる。本文が訳す先と同じ
// 言語なら、タイトルも本文も元のままにする。
func (p *RSSFeedPlugin) translateItem(ctx context.Context, config *configuration, feed *gofeed.Feed, title, body string) (string, string) {
	source := primaryLanguage(feed.Language)
	if source == "" {
		source = "auto"
	}
	target := strings.TrimSpace(config.TranslateTarget)

	ctx, cancel := context.WithTimeout(ctx, translateTimeout)
	defer cancel()

	// 本文がタイトルの繰り返しで空になった項目は本文を訳さない。空の文を送ってもエラーが
	// 返るだけ
	if strings.TrimSpace(body) != "" {
		translated, err := translate(ctx, config.TranslateEndpoint, config.TranslateAPIKey, source, target, "html", body)
		switch {
		case err != nil:
			p.API.LogError(fmt.Sprintf("failed to translate the text of %s: %s", feed.Link, err.Error()))
		case translated.language != "" && primaryLanguage(translated.language) == primaryLanguage(target):
			// 訳す先と同じ言語のフィード。サービスは原文をそのまま返すが、手を加えさせない
			return title, body
		default:
			body = translated.text
			if translated.language != "" {
				source = translated.language
			}
		}
	}

	if translated, err := translate(ctx, config.TranslateEndpoint, config.TranslateAPIKey, source, target, "text", title); err != nil {
		p.API.LogError(fmt.Sprintf("failed to translate the title of %s: %s", feed.Link, err.Error()))
	} else {
		title = translated.text
	}

	return title, body
}
