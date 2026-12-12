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

	// configChanged is signalled when the configuration changes, so that
	// the heartbeat loop can wake up and read the new heartbeat time
	// instead of waiting for the interval it is sleeping on.
	configChanged chan struct{}
}

func (p *RSSFeedPlugin) setupHeartBeat() {
	// The heartbeat time is read on every pass of the loop, so that a
	// change in the System Console takes effect without restarting the
	// plugin, like the other settings do.
	var heartbeatTime int
	for p.processHeartBeatFlag {
		//p.API.LogDebug("Heartbeat")

		newHeartbeatTime, err := p.getHeartbeatTime()
		if err != nil {
			p.API.LogError(err.Error())
		}
		heartbeatTime = newHeartbeatTime

		err = p.processHeartBeat()
		if err != nil {
			p.API.LogError(err.Error())
		}

		// Sleep for the configured interval, but wake up as soon as the
		// configuration changes, so that a shorter interval takes effect
		// at once instead of at the next pass.
		timer := time.NewTimer(time.Duration(heartbeatTime) * time.Minute)
		select {
		case <-p.configChanged:
		case <-timer.C:
		}
		timer.Stop()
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
		if heartbeatTime <= 0 {
			// A non-positive interval would make the wait time zero and
			// the heartbeat loop would run without pausing, fetching all
			// the subscribed feeds over and over. Treat it like an
			// unparsable value and fall back to the default.
			return 5, fmt.Errorf("heartbeat time must be a positive number of minutes, but the configuration says %q", config.Heartbeat)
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
	text, showsImage, err := postText(itemBody(feedItem), p.getConfiguration().maxTextLength())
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
					Title:      feedItem.Title,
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
