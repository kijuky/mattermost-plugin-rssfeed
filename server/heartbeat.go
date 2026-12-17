package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mmcdole/gofeed/v2"
	"github.com/robfig/cron/v3"
)

// feedReadTimeout はフィード 1 つの取得の上限。
const feedReadTimeout = 60 * time.Second

// defaultHeartbeat は、Heartbeat の設定が空か読めないときの間隔。
const defaultHeartbeat = 5 * time.Minute

// runHeartbeat は stop が閉じるまで、Heartbeat の設定の間隔でフィードを読む。間隔は毎回
// 読み直すので、設定の変更はプラグインを再起動しなくても効く。
func (p *RSSFeedPlugin) runHeartbeat(stop <-chan struct{}) {
	for {
		p.checkFeeds()

		// 間隔はフィードを読み終えてから計算する。cron 式のとき、読むのにかかった時間だけ
		// 次の実行がずれていかないように。
		interval, err := heartbeatDuration(p.getConfiguration().Heartbeat, time.Now())
		if err != nil {
			p.API.LogError(err.Error())
		}
		timer := time.NewTimer(interval)
		select {
		case <-stop:
			timer.Stop()
			return
		case <-p.configChanged:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// heartbeatDuration は Heartbeat の設定から、次にフィードを読むまでの待ちを返す。正の整数は
// 分で、元からの意味を保つ。それ以外は cron 式（5 つの欄か、"@hourly"・"@every 10m" などの
// 記述子）として読み、次の実行までの時間を返す。読めない値は既定の間隔にする。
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

	if wait := schedule.Next(now).Sub(now); wait > 0 {
		return wait, nil
	}
	return defaultHeartbeat, fmt.Errorf("heartbeat cron expression %q has no future run time", value)
}

// checkFeeds はすべての購読を読み、新しい項目を投稿する。フィードはチャンネルごとにまとめて
// 読み、新しい項目を古い順に投稿する。複数のフィードを持つチャンネルで、項目がフィードを
// 読んだ順ではなく公開の順に並ぶように。
func (p *RSSFeedPlugin) checkFeeds() {
	subscriptions, err := p.getSubscriptions()
	if err != nil {
		p.API.LogError("failed to read the subscriptions", "error", err.Error())
		return
	}

	byChannel := map[string][]*Subscription{}
	for _, subscription := range subscriptions.Subscriptions {
		byChannel[subscription.ChannelID] = append(byChannel[subscription.ChannelID], subscription)
	}

	for _, channelSubscriptions := range byChannel {
		p.processChannel(channelSubscriptions)
	}
}

// channelFeed は読んだフィード 1 つと、その新しい項目。
type channelFeed struct {
	subscription *Subscription
	feed         *gofeed.Feed
	// seen は新しい項目を数えたときの既読のキー
	seen []string
	// posted は今回既読にする項目のキー
	posted []string
	// items は投稿する項目
	items []*gofeed.Item
}

// pendingItem は投稿を待つ項目と、それが来たフィード。
type pendingItem struct {
	feed *channelFeed
	item *gofeed.Item
}

// sortPending は投稿を待つ項目を古い順に並べる。安定ソートなので、日時の無い項目は集めた順を
// 保つ。
func sortPending(pending []pendingItem) {
	slices.SortStableFunc(pending, func(a, b pendingItem) int {
		return byPublicationDate(a.item, b.item)
	})
}

// processChannel は 1 つのチャンネルのフィードを読み、新しい項目を古い順に投稿する。読めない
// フィードはログに出して飛ばし、ほかのフィードは投稿する。
func (p *RSSFeedPlugin) processChannel(subscriptions []*Subscription) {
	// URL の順に読み、日時の無い項目の順を実行ごとに変えない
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

		// 投稿に失敗した項目は既読にせず、次の定期実行で試し直す
		posted := []string{}

		// 新しい購読では、チャンネルを埋めないよう最新の 1 件だけを投稿する。残りは投稿しない
		// まま既読にし、後の定期実行でも投稿しない。
		if len(seen) == 0 {
			for _, item := range items[:len(items)-1] {
				posted = append(posted, itemKey(item))
			}
			items = items[len(items)-1:]
		}

		feeds = append(feeds, channelFeed{subscription: subscription, feed: feed, seen: seen, posted: posted, items: items})
	}

	pending := []pendingItem{}
	for i := range feeds {
		for _, item := range feeds[i].items {
			pending = append(pending, pendingItem{feed: &feeds[i], item: item})
		}
	}
	sortPending(pending)

	for _, entry := range pending {
		if err := p.createBotPost(context.Background(), entry.feed.subscription, entry.feed.feed, entry.item); err != nil {
			continue
		}
		entry.feed.posted = append(entry.feed.posted, itemKey(entry.item))
		// 投稿するたびに保存する。途中でプラグインが止まっても（版の入れ替えなど）、投稿した
		// 項目を次の定期実行で投稿し直さないため。
		p.storeSeen(entry.feed)
	}

	// 1 件も投稿できなかったフィードも保存する。新しい購読で投稿しないと決めた項目を既読にし、
	// フィードから消えたキーを maxSeen 件に切り詰めるため
	for i := range feeds {
		p.storeSeen(&feeds[i])
	}
}

// storeSeen は、フィードの既読のキーと購読の状態（PagesRefused など）を KV に保存する。
func (p *RSSFeedPlugin) storeSeen(feed *channelFeed) {
	feed.subscription.Seen = markPosted(feed.seen, feed.posted, feed.feed)
	// 古い版が保存したフィードの XML は、Seen に移したので捨てる
	feed.subscription.XML = ""
	if err := p.updateSubscription(feed.subscription); err != nil {
		p.API.LogError("failed to store the subscription", "url", feed.subscription.URL, "error", err.Error())
	}
}

// readFeed は購読のフィードを読み、新しい項目を数えるための既読のキーとともに返す。
func (p *RSSFeedPlugin) readFeed(subscription *Subscription) ([]string, *gofeed.Feed, error) {
	if subscription.URL == "" {
		return nil, nil, fmt.Errorf("a subscription of channel %s has no url", subscription.ChannelID)
	}

	ctx, cancel := context.WithTimeout(context.Background(), feedReadTimeout)
	defer cancel()

	config := p.getConfiguration()
	feed, err := fetchFeed(ctx, subscription.URL, config.AllowHTTP, config.fetchUserAgent())
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read feed %s: %w", subscription.URL, err)
	}

	seen, err := subscription.seenKeys()
	if err != nil {
		return nil, nil, err
	}

	return seen, feed, nil
}
