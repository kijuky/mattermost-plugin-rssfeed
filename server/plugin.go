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
	"github.com/robfig/cron/v3"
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
	// The heartbeat interval is read on every pass of the loop, so that a
	// change in the System Console takes effect without restarting the
	// plugin, like the other settings do. A change made while feeds are
	// being fetched is applied once the current fetch has completed, and
	// when several changes were made while fetching, only the latest one
	// is read.
	var heartbeatTime time.Duration
	for p.processHeartBeatFlag {
		//p.API.LogDebug("Heartbeat")

		newHeartbeatTime, err := p.getHeartbeatInterval()
		if err != nil {
			p.API.LogError(err.Error())
		}
		heartbeatTime = newHeartbeatTime

		err = p.processHeartBeat()
		if err != nil {
			p.API.LogError(err.Error())
		}

		// Sleep until the next check is due, but wake up as soon as the
		// configuration changes, so that a shorter interval takes effect
		// at once instead of at the next pass.
		timer := time.NewTimer(heartbeatTime)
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

// defaultHeartbeat is the interval used when the setting is empty or
// cannot be interpreted.
const defaultHeartbeat = 5 * time.Minute

// heartbeatDuration interprets the Heartbeat setting and returns how long
// the heartbeat loop should wait until the next feed check. A positive
// integer means that many minutes, which keeps the setting compatible with
// its original meaning. Any other value is parsed as a cron expression
// (five fields, or a descriptor such as "@hourly" or "@every 10m"), and
// the wait is the time until its next run. An unparsable value falls back
// to the default interval.
func heartbeatDuration(value string, now time.Time) (time.Duration, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return defaultHeartbeat, nil
	}

	if minutes, err := strconv.Atoi(value); err == nil {
		if minutes <= 0 {
			return defaultHeartbeat, fmt.Errorf("heartbeat must be a positive number of minutes or a cron expression, but the configuration says %q", value)
		}
		return time.Duration(minutes) * time.Minute, nil
	}

	schedule, err := cron.ParseStandard(value)
	if err != nil {
		return defaultHeartbeat, fmt.Errorf("heartbeat must be a positive number of minutes or a cron expression, but the configuration says %q", value)
	}

	next := schedule.Next(now)
	if wait := next.Sub(now); wait > 0 {
		return wait, nil
	}
	return defaultHeartbeat, fmt.Errorf("heartbeat cron expression %q has no future run time", value)
}

// getHeartbeatInterval returns how long the heartbeat loop should wait
// until the next feed check, according to the current configuration.
func (p *RSSFeedPlugin) getHeartbeatInterval() (time.Duration, error) {
	return heartbeatDuration(p.getConfiguration().Heartbeat, time.Now())
}

func (p *RSSFeedPlugin) processSubscription(subscription *Subscription) error {
	if len(subscription.URL) == 0 {
		return errors.New("no url supplied")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	newFeed, err := fetchFeed(ctx, subscription.URL, p.getConfiguration().AllowHTTP)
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

	// An item whose post could not be created stays out of seen, so that the next
	// heartbeat tries it again instead of dropping it for good.
	posted := []string{}

	// if this is a new subscription only post the latest
	// and not spam the channel. The items left unposted are still marked as
	// handled, so that they are not posted on a later heartbeat.
	if len(seen) == 0 {
		for _, item := range items[:len(items)-1] {
			posted = append(posted, itemKey(item))
		}
		items = items[len(items)-1:]
	}

	// itemGap is the pause between two items of one feed. A site that rate-limits its
	// article pages answers a burst of requests with a 429, so the posts of one feed are
	// spaced out. The pause runs even after the context ends: the seen list is saved only
	// after the loop, and leaving it early would post the items it already posted again on
	// the next check.
	const itemGap = time.Second

	for i, item := range items {
		if i > 0 {
			time.Sleep(itemGap)
		}
		if err := p.createBotPost(ctx, subscription.ChannelID, newFeed, subscription.URL, item); err != nil {
			continue
		}
		posted = append(posted, itemKey(item))
	}

	subscription.Seen = markPosted(seen, posted)
	subscription.XML = ""
	if err := p.updateSubscription(subscription); err != nil {
		return err
	}

	return nil
}

func (p *RSSFeedPlugin) createBotPost(ctx context.Context, channelID string, feed *gofeed.Feed, feedURL string, feedItem *gofeed.Item) error {
	config := p.getConfiguration()

	title := feedItem.Title
	body := itemBody(feedItem)
	if config.translateEnabled() && needsTranslation(feed.Language, config.TranslateTarget) {
		title, body = p.translateItem(ctx, feed, title, body)
	}

	text, showsImage, err := postText(body, config.maxTextLength())
	if err != nil {
		p.API.LogError(err.Error())
		text = ""
	}
	// the text already shows the image, so a second one below it would only repeat it
	image := ""
	if !showsImage {
		image = thumbnailURL(feedItem, feedURL)
	}
	// the feed may leave the image to the article page, which names it in its head
	if image == "" && feedItem.Link != "" {
		fetchCtx, cancel := context.WithTimeout(ctx, ogImageTimeout)
		defer cancel()
		fetched, err := fetchOGImage(fetchCtx, feedItem.Link)
		if err != nil {
			p.API.LogWarn("failed to fetch the image of an article page",
				"url", feedItem.Link,
				"error", err.Error())
		}
		image = fetched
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
					Footer:     itemDate(feedItem),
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
func (p *RSSFeedPlugin) translateItem(ctx context.Context, feed *gofeed.Feed, title, body string) (string, string) {
	config := p.getConfiguration()

	source := primaryLanguage(feed.Language)
	if source == "" {
		source = "auto"
	}
	target := strings.TrimSpace(config.TranslateTarget)

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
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
