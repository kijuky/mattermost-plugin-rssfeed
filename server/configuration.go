package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
)

// configuration captures the plugin's external configuration as exposed in the Mattermost server
// configuration, as well as values computed from the configuration. Any public fields will be
// deserialized from the Mattermost server configuration in OnConfigurationChange.
//
// As plugins are inherently concurrent (hooks being called asynchronously), and the plugin
// configuration can change at any time, access to the configuration must be synchronized. The
// strategy used in this plugin is to guard a pointer to the configuration, and clone the entire
// struct whenever it changes. You may replace this with whatever strategy you choose.
//
// If you add non-reference types to your configuration struct, be sure to rewrite Clone as a deep
// copy appropriate for your types.
type configuration struct {
	Heartbeat                string
	MaxTextLength            optionalInt
	MaxTitleLength           optionalInt
	TitleSimilarityThreshold optionalInt
	AllowHTTP                bool
	UserAgent                string

	TranslateEndpoint string
	TranslateAPIKey   string
	TranslateTarget   string
}

// defaultMaxTextLength is used when the length has not been set in the System Console
const defaultMaxTextLength = 100

// defaultMaxTitleLength is used when the title length has not been set in the System Console
const defaultMaxTitleLength = 30

// defaultTitleSimilarityThreshold is used when the similarity threshold has not been set in
// the System Console
const defaultTitleSimilarityThreshold = 80

// translateEnabled reports whether posts should be translated, which needs both a target
// language and an endpoint
func (c *configuration) translateEnabled() bool {
	return strings.TrimSpace(c.TranslateTarget) != "" && strings.TrimSpace(c.TranslateEndpoint) != ""
}

// fetchUserAgent returns the User-Agent header for every outbound request the plugin makes
// (feeds and article pages): the override set in the System Console when one is set,
// and the plugin's own identifier otherwise. Some sites answer the plugin's identifier with
// a 403, so the override lets an administrator send a different User-Agent instead.
func (c *configuration) fetchUserAgent() string {
	if userAgent := strings.TrimSpace(c.UserAgent); userAgent != "" {
		return userAgent
	}
	return userAgent()
}

// maxTextLength returns how many characters of an item's text to post; 0 or less means all of it
func (c *configuration) maxTextLength() int {
	if !c.MaxTextLength.set {
		return defaultMaxTextLength
	}
	return c.MaxTextLength.value
}

// maxTitleLength returns how many characters of an item's title to post; 0 or less means all of it
func (c *configuration) maxTitleLength() int {
	if !c.MaxTitleLength.set {
		return defaultMaxTitleLength
	}
	return c.MaxTitleLength.value
}

// titleSimilarityThreshold returns how similar an item's text must be to its title, as a
// percent from 0 to 100, for the text to count as a repeat of the title and be left out of
// the post; 0 or less turns the check off
func (c *configuration) titleSimilarityThreshold() int {
	if !c.TitleSimilarityThreshold.set {
		return defaultTitleSimilarityThreshold
	}
	return c.TitleSimilarityThreshold.value
}

// optionalInt is a number setting that also remembers whether it has been set. The System Console
// may save a number setting either as a JSON number or as a string.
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

// Clone shallow copies the configuration. Your implementation may require a deep copy if
// your configuration has reference types.
func (c *configuration) Clone() *configuration {
	var clone = *c
	return &clone
}

// getConfiguration retrieves the active configuration under lock, making it safe to use
// concurrently. The active configuration may change underneath the client of this method, but
// the struct returned by this API call is considered immutable.
func (p *RSSFeedPlugin) getConfiguration() *configuration {
	p.configurationLock.RLock()
	defer p.configurationLock.RUnlock()

	if p.configuration == nil {
		return &configuration{}
	}

	return p.configuration
}

// setConfiguration replaces the active configuration under lock.
//
// Do not call setConfiguration while holding the configurationLock, as sync.Mutex is not
// reentrant. In particular, avoid using the plugin API entirely, as this may in turn trigger a
// hook back into the plugin. If that hook attempts to acquire this lock, a deadlock may occur.
//
// This method panics if setConfiguration is called with the existing configuration. This almost
// certainly means that the configuration was modified without being cloned and may result in
// an unsafe access.
func (p *RSSFeedPlugin) setConfiguration(configuration *configuration) {
	p.configurationLock.Lock()
	defer p.configurationLock.Unlock()

	if configuration != nil && p.configuration == configuration {
		// Ignore assignment if the configuration struct is empty. Go will optimize the
		// allocation for same to point at the same memory address, breaking the check
		// above.
		if reflect.ValueOf(*configuration).NumField() == 0 {
			return
		}

		panic("setConfiguration called with the existing configuration")
	}

	p.configuration = configuration
}

// OnConfigurationChange is invoked when configuration changes may have been made.
func (p *RSSFeedPlugin) OnConfigurationChange() error {
	var configuration = new(configuration)

	// Load the public configuration fields from the Mattermost server configuration.
	if err := p.API.LoadPluginConfiguration(configuration); err != nil {
		return fmt.Errorf("failed to load plugin configuration: %w", err)
	}

	p.setConfiguration(configuration)

	// Wake the heartbeat loop so that a new heartbeat time takes effect at
	// once. The channel is nil until OnActivate, and a send to a nil
	// channel falls through to the default.
	select {
	case p.configChanged <- struct{}{}:
	default:
	}

	return nil
}

// ConfigurationWillBeSaved rejects the save of a configuration whose
// Heartbeat value the plugin cannot use, so that the System Console shows
// the error next to the save button instead of the plugin silently falling
// back to the default interval. The heartbeat loop keeps its fallback for
// changes that do not pass through this hook, such as edits of the server
// configuration file.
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
