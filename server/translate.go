package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// translateRequest is the body of a LibreTranslate /translate request
type translateRequest struct {
	Q      string `json:"q"`
	Source string `json:"source"`
	Target string `json:"target"`
	Format string `json:"format"`
	APIKey string `json:"api_key,omitempty"`
}

// translateResponse is the body of a successful LibreTranslate /translate response
type translateResponse struct {
	TranslatedText string `json:"translatedText"`
}

// translate sends text to a LibreTranslate compatible endpoint and returns the translated text.
// format is "text" or "html", source may be "auto" to let the service detect the language.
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

// primaryLanguage returns the language code without its region, so that "en-us" and "en" match
func primaryLanguage(lang string) string {
	lang = strings.ToLower(strings.TrimSpace(lang))
	if i := strings.IndexAny(lang, "-_"); i >= 0 {
		return lang[:i]
	}
	return lang
}

// needsTranslation reports whether a feed written in feedLanguage should be translated into
// target. Feeds that do not declare a language are always translated, letting the service
// detect the language itself.
func needsTranslation(feedLanguage, target string) bool {
	source := primaryLanguage(feedLanguage)
	if source == "" {
		return true
	}
	return source != primaryLanguage(target)
}
