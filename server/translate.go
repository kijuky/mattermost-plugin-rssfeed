package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/mmcdole/gofeed/v2"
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

// translation は訳文と、サービスが判定した原文の言語。判定した言語は source が "auto" で、
// サービスが言語を判定できたときだけ入る。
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
	// LibreTranslate は、文章の無い原文（画像の HTML や URL だけなど）の言語を判定できない
	// とき、en を confidence 0 で返す。これを英語として扱うと、日本語の見出しを英語として
	// 訳して壊す。判定できたときの confidence は、短い文でも 86〜100 だった。
	if result.DetectedLanguage != nil && result.DetectedLanguage.Confidence > 0 {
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
// 訳す。漢字の多い短い見出しは、それだけでは英語と判定されることがあり、日本語の見出しが
// 英語として訳されて壊れる。長い本文なら判定が当たる。判定が訳す先と同じ言語なら、元のまま
// にする。
//
// 本文で言語を判定できなかったとき（文章の無い本文）は、本文を元のままにし、タイトルで
// 判定する。タイトルでも判定できなければ、タイトルも元のままにする。
func (p *RSSFeedPlugin) translateItem(ctx context.Context, config *configuration, feed *gofeed.Feed, title, body string) (string, string) {
	source := primaryLanguage(feed.Language)
	if source == "" {
		source = "auto"
	}
	target := strings.TrimSpace(config.TranslateTarget)
	isTarget := func(language string) bool {
		return primaryLanguage(language) == primaryLanguage(target)
	}

	ctx, cancel := context.WithTimeout(ctx, translateTimeout)
	defer cancel()

	// 本文がタイトルの繰り返しで空になった項目は本文を訳さない。空の文を送ってもエラーが
	// 返るだけ
	if strings.TrimSpace(body) != "" {
		translated, err := translate(ctx, config.TranslateEndpoint, config.TranslateAPIKey, source, target, "html", body)
		switch {
		case err != nil:
			p.API.LogError(fmt.Sprintf("failed to translate the text of %s: %s", feed.Link, err.Error()))
		case source != "auto":
			body = translated.text
		case translated.language == "":
			// 本文で言語を判定できなかった。本文は元のままにし、タイトルで判定する
		case isTarget(translated.language):
			// 訳す先と同じ言語のフィード。サービスは原文をそのまま返すが、手を加えさせない
			return title, body
		default:
			body = translated.text
			source = translated.language
		}
	}

	translated, err := translate(ctx, config.TranslateEndpoint, config.TranslateAPIKey, source, target, "text", title)
	switch {
	case err != nil:
		p.API.LogError(fmt.Sprintf("failed to translate the title of %s: %s", feed.Link, err.Error()))
	case source == "auto" && (translated.language == "" || isTarget(translated.language)):
		// タイトルでも言語を判定できないか、訳す先と同じ言語だった
	default:
		title = translated.text
	}

	return title, body
}
