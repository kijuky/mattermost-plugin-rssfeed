package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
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
		p.createBotPost(ctx, subscription.ChannelID, newFeed, subscription.URL, item)
	}

	subscription.Seen = mergeSeen(seen, newFeed)
	subscription.XML = ""
	p.updateSubscription(subscription)

	return nil
}

func (p *RSSFeedPlugin) createBotPost(ctx context.Context, channelID string, feed *gofeed.Feed, feedURL string, feedItem *gofeed.Item) error {
	text, showsImage, err := postText(itemBody(feedItem), p.getConfiguration().maxTextLength())
	if err != nil {
		p.API.LogError(err.Error())
		text = ""
	}
	// the text already shows the image when it fits, so a second one below it would only
	// repeat it. The image goes into the text as Markdown rather than the attachment's
	// image_url, because Android only draws an attachment image the post metadata lists,
	// and the server lists none for attachment images.
	image := ""
	if !showsImage {
		image = thumbnailURL(feedItem, feedURL)
	}
	// the feed may leave the image to the article page, which names it in its head
	if image == "" && feedItem.Link != "" {
		fetchCtx, cancel := context.WithTimeout(ctx, ogImageTimeout)
		defer cancel()
		image = fetchOGImage(fetchCtx, feedItem.Link)
	}
	if image != "" {
		text = appendImage(text, image)
	}

	post := &model.Post{
		UserId:    p.botUserID,
		ChannelId: channelID,
		Type:      model.PostTypeMessageAttachment,
		Props: map[string]interface{}{
			"attachments": []*model.MessageAttachment{
				{
					Title:      feedItem.Title,
					TitleLink:  feedItem.Link,
					Text:       text,
					Timestamp:  feedItem.Published,
					AuthorName: feed.Title,
					AuthorLink: feed.Link,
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
