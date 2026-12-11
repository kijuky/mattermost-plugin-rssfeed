package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	html2md "github.com/JohannesKaufmann/html-to-markdown"
	"github.com/mattermost/mattermost-server/v6/model"
	"github.com/mattermost/mattermost-server/v6/plugin"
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

// ServeHTTP hook from mattermost plugin
func (p *RSSFeedPlugin) ServeHTTP(c *plugin.Context, w http.ResponseWriter, r *http.Request) {
	switch path := r.URL.Path; path {
	case "/images/rss.png":
		data, err := os.ReadFile(string("plugins/rssfeed/assets/rss.png"))
		if err == nil {
			w.Header().Set("Content-Type", "image/png")
			w.Write(data)
		} else {
			w.WriteHeader(404)
			w.Write([]byte("404 Something went wrong - " + http.StatusText(404)))
			p.API.LogInfo("/images/rss.png err = ", err.Error())
		}
	default:
		w.Header().Set("Content-Type", "application/json")
		http.NotFound(w, r)
	}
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

	newFeed, feedXml, err := fetchFeed(ctx, subscription.URL)
	if err != nil {
		return fmt.Errorf("failed to read feed %s: %w", subscription.URL, err)
	}

	// retrieve old xml feed from database
	var oldFeed *gofeed.Feed
	if len(subscription.XML) == 0 {
		oldFeed = &gofeed.Feed{}
	} else {
		oldFeed, err = gofeed.NewParser().ParseString(subscription.XML)
		if err != nil {
			return err
		}
	}
	items := newItems(oldFeed, newFeed)

	// if this is a new subscription only post the latest
	// and not spam the channel
	if len(oldFeed.Items) == 0 && len(items) > 0 {
		items = items[:1]
	}

	// feeds list the newest item first, so post in reverse to keep the channel chronological
	slices.Reverse(items)

	for _, item := range items {
		p.createBotPost(subscription.ChannelID, newFeed, item)
	}

	if len(items) > 0 {
		subscription.XML = feedXml
		p.updateSubscription(subscription)
	}

	return nil
}

func (p *RSSFeedPlugin) createBotPost(channelID string, feed *gofeed.Feed, feedItem *gofeed.Item) error {
	converter := html2md.NewConverter("", true, nil)

	description, err := converter.ConvertString(feedItem.Description)
	if err != nil {
		p.API.LogError(err.Error())
		description = ""
	}

	content, err := converter.ConvertString(feedItem.Content)
	if err != nil {
		p.API.LogError(err.Error())
		content = ""
	}
	post := &model.Post{
		UserId:    p.botUserID,
		ChannelId: channelID,
		Type:      model.PostTypeSlackAttachment,
		Props: map[string]interface{}{
			"attachments": []*model.SlackAttachment{
				{
					Title:      feedItem.Title,
					TitleLink:  feedItem.Link,
					Text:       description + "\n" + content,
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
