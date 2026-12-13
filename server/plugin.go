package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mmcdole/gofeed"
)

// RSSFeedPlugin Object
type RSSFeedPlugin struct {
	plugin.MattermostPlugin

	// configurationLock synchronizes access to the configuration.
	configurationLock sync.RWMutex

	// configuration is the active plugin configuration. Consult getConfiguration and
	// setConfiguration for usage.
	configuration *configuration

	botUserID            string
	processHeartBeatFlag bool
}

func (p *RSSFeedPlugin) setupHeartBeat() {
	heartbeatTime, err := p.getHeartbeatTime()
	if err != nil {
		p.API.LogError(err.Error())
	}

	for p.processHeartBeatFlag {
		//p.API.LogDebug("Heartbeat")

		err := p.processHeartBeat()
		if err != nil {
			p.API.LogError(err.Error())

		}
		time.Sleep(time.Duration(heartbeatTime) * time.Minute)
	}
}

func (p *RSSFeedPlugin) processHeartBeat() error {
	dictionaryOfSubscriptions, err := p.getSubscriptions()
	if err != nil {
		return err
	}

	for _, value := range dictionaryOfSubscriptions.Subscriptions {
		err := p.processSubscription(value)
		if err != nil {
			p.API.LogError(err.Error())
		}
	}

	return nil
}

func (p *RSSFeedPlugin) getHeartbeatTime() (int, error) {
	config := p.getConfiguration()
	heartbeatTime := 5
	var err error
	if len(config.Heartbeat) > 0 {
		heartbeatTime, err = strconv.Atoi(config.Heartbeat)
		if err != nil {
			return 5, err
		}
	}

	return heartbeatTime, nil
}

func (p *RSSFeedPlugin) processSubscription(subscription *Subscription) error {
	if len(subscription.URL) == 0 {
		return errors.New("no url supplied")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	newFeed, err := fetchFeed(ctx, subscription.URL)
	if err != nil {
		return fmt.Errorf("failed to read feed %s: %w", subscription.URL, err)
	}

	seen, err := subscription.seenKeys()
	if err != nil {
		return err
	}

	items := chronological(newItems(seen, newFeed))
	if len(items) == 0 {
		return nil
	}

	// if this is a new subscription only post the latest
	// and not spam the channel
	if len(seen) == 0 {
		items = items[len(items)-1:]
	}

	for _, item := range items {
		p.createBotPost(subscription.ChannelID, newFeed, item)
	}

	subscription.Seen = mergeSeen(seen, newFeed)
	subscription.XML = ""
	p.updateSubscription(subscription)

	return nil
}

func (p *RSSFeedPlugin) createBotPost(channelID string, feed *gofeed.Feed, feedItem *gofeed.Item) error {
	config := p.getConfiguration()

	title := feedItem.Title
	body := itemBody(feedItem)
	if config.translateEnabled() && needsTranslation(feed.Language, config.TranslateTarget) {
		title, body = p.translateItem(feed, title, body)
	}

	text, showsImage, err := postText(body, config.maxTextLength())
	if err != nil {
		p.API.LogError(err.Error())
		text = ""
	}
	// the text already shows the image, so a second one below it would only repeat it
	image := ""
	if !showsImage {
		image = thumbnailURL(feedItem)
	}

	post := &model.Post{
		UserId:    p.botUserID,
		ChannelId: channelID,
		Type:      model.PostTypeMessageAttachment,
		Props: map[string]interface{}{
			"attachments": []*model.MessageAttachment{
				{
					Title:      title,
					TitleLink:  feedItem.Link,
					Text:       text,
					Timestamp:  feedItem.Published,
					AuthorName: feed.Title,
					AuthorLink: feed.Link,
					ImageURL:   image,
				},
			},
		},
	}

	if _, err := p.API.CreatePost(post); err != nil {
		p.API.LogError(err.Error())
		return err
	}

	return nil
}

// translateItem translates the title and the body of an item. A part that fails to translate
// keeps its original text, so a broken translation service never blocks a post.
func (p *RSSFeedPlugin) translateItem(feed *gofeed.Feed, title, body string) (string, string) {
	config := p.getConfiguration()

	source := primaryLanguage(feed.Language)
	if source == "" {
		source = "auto"
	}
	target := strings.TrimSpace(config.TranslateTarget)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if translated, err := translate(ctx, config.TranslateEndpoint, config.TranslateAPIKey, source, target, "text", title); err != nil {
		p.API.LogError(fmt.Sprintf("failed to translate the title of %s: %s", feed.Link, err.Error()))
	} else {
		title = translated
	}

	if translated, err := translate(ctx, config.TranslateEndpoint, config.TranslateAPIKey, source, target, "html", body); err != nil {
		p.API.LogError(fmt.Sprintf("failed to translate the text of %s: %s", feed.Link, err.Error()))
	} else {
		body = translated
	}

	return title, body
}
