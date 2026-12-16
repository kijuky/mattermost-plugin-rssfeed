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
}

// translate は LibreTranslate 互換のエンドポイントで text を訳す。format は "text" か "html"。
// source を "auto" にすると、サービスが言語を判定する。
func translate(ctx context.Context, endpoint, apiKey, source, target, format, text string) (string, error) {
	body, err := json.Marshal(translateRequest{
		Q:      text,
		Source: source,
		Target: target,
		Format: format,
		APIKey: apiKey,
	})
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("translate returned %s", resp.Status)
	}

	var result translateResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", err
	}
	if result.TranslatedText == "" {
		return "", fmt.Errorf("translate returned an empty translation")
	}
	return result.TranslatedText, nil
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
func (p *RSSFeedPlugin) translateItem(ctx context.Context, config *configuration, feed *gofeed.Feed, title, body string) (string, string) {
	source := primaryLanguage(feed.Language)
	if source == "" {
		source = "auto"
	}
	target := strings.TrimSpace(config.TranslateTarget)

	ctx, cancel := context.WithTimeout(ctx, translateTimeout)
	defer cancel()

	if translated, err := translate(ctx, config.TranslateEndpoint, config.TranslateAPIKey, source, target, "text", title); err != nil {
		p.API.LogError(fmt.Sprintf("failed to translate the title of %s: %s", feed.Link, err.Error()))
	} else {
		title = translated
	}

	// 本文がタイトルの繰り返しで空になった項目は訳さない。空の文を送ってもエラーが返るだけ
	if strings.TrimSpace(body) != "" {
		if translated, err := translate(ctx, config.TranslateEndpoint, config.TranslateAPIKey, source, target, "html", body); err != nil {
			p.API.LogError(fmt.Sprintf("failed to translate the text of %s: %s", feed.Link, err.Error()))
		} else {
			body = translated
		}
	}

	return title, body
}
