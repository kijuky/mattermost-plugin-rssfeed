package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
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

	// pacer spaces out the article page fetches of each site, for the heartbeat and
	// the image backfill alike.
	pacer *hostPacer

	// backfillLock guards the KV queue of posts that wait for their image (see
	// imageBackfill), which the heartbeat adds to and the backfill worker takes from.
	backfillLock sync.Mutex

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

	// The feeds of one channel are read together and their new items are posted
	// oldest first, so that a channel with several feeds shows the items in
	// publication order instead of in the order the feeds happen to be read.
	byChannel := map[string][]*Subscription{}
	for _, subscription := range dictionaryOfSubscriptions.Subscriptions {
		byChannel[subscription.ChannelID] = append(byChannel[subscription.ChannelID], subscription)
	}

	for _, subscriptions := range byChannel {
		p.processChannel(subscriptions)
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

// channelFeed is one subscription's feed that has been read, kept with the Seen
// keys the new items were counted against, so that Seen can be updated after
// the items were posted.
type channelFeed struct {
	subscription *Subscription
	seen         []string
	posted       []string
	feed         *gofeed.Feed
	items        []*gofeed.Item
}

// pendingItem is a new item waiting to be posted, with the feed it came from.
type pendingItem struct {
	feed *channelFeed
	item *gofeed.Item
}

// sortPending orders the pending items oldest first, so that the items of a
// channel are posted in publication order even though they come from different
// feeds. The sort is stable, so items that cannot be ordered by date keep the
// order they were collected in.
func sortPending(pending []pendingItem) {
	slices.SortStableFunc(pending, func(a, b pendingItem) int {
		return byPublicationDate(a.item, b.item)
	})
}

// byPublicationDate orders items oldest first. An item whose feed gives no date
// cannot be placed on the timeline, so it goes last.
func byPublicationDate(a, b *gofeed.Item) int {
	timeA, timeB := itemTime(a), itemTime(b)
	switch {
	case timeA == nil && timeB == nil:
		return 0
	case timeA == nil:
		return 1
	case timeB == nil:
		return -1
	default:
		return timeA.Compare(*timeB)
	}
}

// processChannel reads the feeds of one channel and posts their new items
// oldest first. A feed that cannot be read is logged and skipped, and the other
// feeds of the channel are still posted.
func (p *RSSFeedPlugin) processChannel(subscriptions []*Subscription) {
	// Reading in URL order keeps a run reproducible: items whose feed gives no
	// date keep the order they were collected in.
	slices.SortFunc(subscriptions, func(a, b *Subscription) int {
		return strings.Compare(a.URL, b.URL)
	})

	feeds := []channelFeed{}
	for _, subscription := range subscriptions {
		seen, feed, err := p.readFeed(subscription)
		if err != nil {
			p.API.LogError(err.Error())
			continue
		}

		items := chronological(newItems(seen, feed))
		if len(items) == 0 {
			continue
		}

		// An item whose post could not be created stays out of seen, so that
		// the next heartbeat tries it again instead of dropping it for good.
		posted := []string{}

		// if this is a new subscription only post the latest
		// and not spam the channel. The items left unposted are still marked
		// as handled, so that they are not posted on a later heartbeat.
		if len(seen) == 0 {
			for _, item := range items[:len(items)-1] {
				posted = append(posted, itemKey(item))
			}
			items = items[len(items)-1:]
		}

		feeds = append(feeds, channelFeed{subscription: subscription, seen: seen, posted: posted, feed: feed, items: items})
	}

	pending := []pendingItem{}
	for i := range feeds {
		for _, item := range feeds[i].items {
			pending = append(pending, pendingItem{feed: &feeds[i], item: item})
		}
	}
	sortPending(pending)

	// The article page fetches are spaced out per site by p.pacer inside createBotPost.
	for _, entry := range pending {
		if err := p.createBotPost(context.Background(), entry.feed.subscription.ChannelID, entry.feed.feed, entry.feed.subscription.URL, entry.item); err != nil {
			continue
		}
		entry.feed.posted = append(entry.feed.posted, itemKey(entry.item))
	}

	for i := range feeds {
		feeds[i].subscription.Seen = markPosted(feeds[i].seen, feeds[i].posted, feeds[i].feed)
		feeds[i].subscription.XML = ""
		if err := p.updateSubscription(feeds[i].subscription); err != nil {
			p.API.LogError(err.Error())
		}
	}
}

// readFeed fetches the feed of one subscription and returns the Seen keys the
// new items are counted against, together with the parsed feed.
func (p *RSSFeedPlugin) readFeed(subscription *Subscription) ([]string, *gofeed.Feed, error) {
	if len(subscription.URL) == 0 {
		return nil, nil, errors.New("no url supplied")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	newFeed, err := fetchFeed(ctx, subscription.URL, p.getConfiguration().AllowHTTP, p.getConfiguration().fetchUserAgent())
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read feed %s: %w", subscription.URL, err)
	}

	seen, err := subscription.seenKeys()
	if err != nil {
		return nil, nil, err
	}

	return seen, newFeed, nil
}

func (p *RSSFeedPlugin) createBotPost(ctx context.Context, channelID string, feed *gofeed.Feed, feedURL string, feedItem *gofeed.Item) error {
	config := p.getConfiguration()

	title := feedItem.Title
	body := itemBody(feedItem, config.titleSimilarityThreshold())
	if config.translateEnabled() && needsTranslation(feed.Language, config.TranslateTarget) {
		title, body = p.translateItem(ctx, feed, title, body)
	}
	// The title is cut after translation, so the posted title never grows past the
	// setting no matter what language the translation comes back in.
	title = postTitle(title, config.maxTitleLength())

	text, err := postText(body, config.maxTextLength())
	if err != nil {
		p.API.LogError(err.Error())
		text = ""
	}
	// Keep the summary text-only and show one selected image at the end of the attachment.
	// Current Mattermost Mobile clients translate ImageURL into an image block when
	// MmBlocksEnabled is on, and the block renderer measures the loaded image itself.
	// An article page that cannot be read is logged with what the page answered. A post
	// that ends up without an image is logged too, so a missing image leaves a trace.
	// A feed may link to its article over http even though the site serves https, and some
	// feeds (for example the Ministry of Defense) link with a path relative to the feed.
	// The posted link and the article fetch both use the absolute https form, while the
	// item itself keeps its original link so the seen key (itemKey) is unchanged.
	fetchItem := *feedItem
	fetchItem.Link = articleLink(feedURL, feedItem.Link, config.AllowHTTP)
	client := ogImageClientWithHTTP(config.AllowHTTP)
	// The article page is fetched at the pace its site allows (see hostPacer). A site
	// that has answered 429 is read once, and when its next fetch is not due yet, not at
	// all: the post is made at once, and the image is added to it later (see
	// imageBackfill).
	host := ""
	if articleURL, err := url.Parse(fetchItem.Link); err == nil && fetchItem.Link != "" && isAllowedHTTPURL(articleURL, config.AllowHTTP) {
		host = articleURL.Host
	}
	attempts := 0
	deferred := false
	if host != "" {
		wait, limited, ok := p.pacer.reserve(host, time.Now())
		switch {
		case !ok:
			deferred = true
		case limited:
			attempts = 1
		default:
			attempts = ogImageAttempts
		}
		time.Sleep(wait)
	}
	image, authorIcon, err := postImageAndIconAttempts(ctx, &fetchItem, feedURL, feed.Link, config.AllowHTTP, client, config.fetchUserAgent(), attempts)
	if err != nil {
		p.API.LogWarn("failed to fetch metadata from an article page",
			"url", fetchItem.Link,
			"error", err.Error())
	}
	if host != "" && attempts > 0 {
		if isTooManyRequests(err) {
			p.pacer.tooManyRequests(host, time.Now())
			deferred = true
		} else if err == nil {
			p.pacer.succeeded(host)
		}
	}
	// Neither the feed, the article page, nor the item body carried an image. Many feeds
	// carry no images at all, so this is informational, logged after the post succeeds
	// so the log never claims a post that was not made.
	postedWithoutImage := err == nil && !deferred && image == ""
	footer := itemDate(feedItem)
	if !feedItemHasClock(feedItem) && host != "" && p.reserveFetch(host) {
		dateCtx, cancel := context.WithTimeout(ctx, ogImageTimeout)
		responseDate, dateErr := fetchArticleDateHeader(dateCtx, fetchItem.Link, client, config.fetchUserAgent())
		cancel()
		if dateErr != nil {
			p.API.LogWarn("failed to fetch the Date header of an article page",
				"url", fetchItem.Link,
				"error", dateErr.Error())
		} else {
			footer = itemDateWithResponseDate(feedItem, responseDate)
		}
	}
	post := &model.Post{
		UserId:    p.botUserID,
		ChannelId: channelID,
		Type:      model.PostTypeMessageAttachment,
		Props: map[string]interface{}{
			"attachments": []*model.MessageAttachment{
				{
					Title:      encodeAttachmentText(title),
					TitleLink:  fetchItem.Link,
					Text:       text,
					Timestamp:  feedItem.Published,
					AuthorName: encodeAttachmentText(feed.Title),
					AuthorLink: feed.Link,
					AuthorIcon: authorIcon,
					ImageURL:   image,
					Footer:     footer,
				},
			},
		},
	}

	created, appErr := p.API.CreatePost(post)
	if appErr != nil {
		p.API.LogError(appErr.Error())
		return appErr
	}
	if deferred && image == "" {
		p.queueImageBackfill(imageBackfill{
			PostID: created.Id,
			Link:   fetchItem.Link,
			Host:   host,
			Added:  created.CreateAt,
		})
	}
	if postedWithoutImage {
		p.API.LogInfo("posted an item without an image",
			"url", fetchItem.Link,
			"feed", feedURL)
	}

	return nil
}

// reserveFetch waits until host may be fetched again and reports true, or reports false at
// once when the site has answered 429 and its next fetch is not due yet.
func (p *RSSFeedPlugin) reserveFetch(host string) bool {
	wait, _, ok := p.pacer.reserve(host, time.Now())
	time.Sleep(wait)
	return ok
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

	// An item whose summary repeats its title has no body left to translate, and
	// sending empty text would only get an error back from the service.
	if strings.TrimSpace(body) != "" {
		if translated, err := translate(ctx, config.TranslateEndpoint, config.TranslateAPIKey, source, target, "html", body); err != nil {
			p.API.LogError(fmt.Sprintf("failed to translate the text of %s: %s", feed.Link, err.Error()))
		} else {
			body = translated
		}
	}

	return title, body
}
