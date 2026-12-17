package main

import (
	"encoding/json"
	"fmt"

	"github.com/mmcdole/gofeed/v2"
)

// subscriptionsKey は購読の一覧を入れる KV のキー。
const subscriptionsKey = "subscriptions"

// Subscription は 1 つのチャンネルの 1 つのフィードの購読。KV に JSON で保存するので、
// フィールド名を変えない。
type Subscription struct {
	ChannelID string
	URL       string
	// XML は、Seen が無かった版が保存した前回のフィード
	XML string
	// Seen は投稿済み（または投稿しないと決めた）項目のキー。フィードの新しい順
	Seen []string
	// PagesRefused は、記事ページが 401 か 403 を返したこと。サイトが記事ページの取得を
	// 断っていて、時間が経っても解消しないので、以後は記事ページを取得しない。購読し直すと
	// 消える
	PagesRefused bool `json:",omitempty"`
}

// seenKeys は既読の項目のキーを返す。古い版の購読は、保存したフィードの XML から作る。
func (s *Subscription) seenKeys() ([]string, error) {
	if len(s.Seen) > 0 || s.XML == "" {
		return s.Seen, nil
	}

	feed, err := gofeed.ParseString(s.XML)
	if err != nil {
		return nil, err
	}
	return mergeSeen(nil, feed), nil
}

// Subscriptions は購読の一覧。キーは subscriptionKey。
type Subscriptions struct {
	Subscriptions map[string]*Subscription
}

func subscriptionKey(channelID string, url string) string {
	return fmt.Sprintf("%s/%s", channelID, url)
}

// subscribe はチャンネルに購読を足す。既にあれば何もしない。
func (p *RSSFeedPlugin) subscribe(channelID string, url string) error {
	p.subscriptionsLock.Lock()
	defer p.subscriptionsLock.Unlock()

	subscriptions, err := p.loadSubscriptions()
	if err != nil {
		return err
	}

	key := subscriptionKey(channelID, url)
	if _, ok := subscriptions.Subscriptions[key]; ok {
		return nil
	}
	subscriptions.Subscriptions[key] = &Subscription{ChannelID: channelID, URL: url}
	return p.storeSubscriptions(subscriptions)
}

// unsubscribe はチャンネルから購読を除く。無ければ何もしない。
func (p *RSSFeedPlugin) unsubscribe(channelID string, url string) error {
	p.subscriptionsLock.Lock()
	defer p.subscriptionsLock.Unlock()

	subscriptions, err := p.loadSubscriptions()
	if err != nil {
		return err
	}

	key := subscriptionKey(channelID, url)
	if _, ok := subscriptions.Subscriptions[key]; !ok {
		return nil
	}
	delete(subscriptions.Subscriptions, key)
	return p.storeSubscriptions(subscriptions)
}

// updateSubscription は購読を書き換える。フィードを読んでいる間に購読が除かれていたら、
// 書き戻さない。
func (p *RSSFeedPlugin) updateSubscription(subscription *Subscription) error {
	p.subscriptionsLock.Lock()
	defer p.subscriptionsLock.Unlock()

	subscriptions, err := p.loadSubscriptions()
	if err != nil {
		return err
	}

	key := subscriptionKey(subscription.ChannelID, subscription.URL)
	if _, ok := subscriptions.Subscriptions[key]; !ok {
		return nil
	}
	subscriptions.Subscriptions[key] = subscription
	return p.storeSubscriptions(subscriptions)
}

// getSubscriptions は購読の一覧を読む。
func (p *RSSFeedPlugin) getSubscriptions() (*Subscriptions, error) {
	p.subscriptionsLock.Lock()
	defer p.subscriptionsLock.Unlock()
	return p.loadSubscriptions()
}

// loadSubscriptions は購読の一覧を読む。呼ぶ側が subscriptionsLock を持つ。
func (p *RSSFeedPlugin) loadSubscriptions() (*Subscriptions, error) {
	value, appErr := p.API.KVGet(subscriptionsKey)
	if appErr != nil {
		return nil, appErr
	}

	subscriptions := &Subscriptions{}
	if value != nil {
		if err := json.Unmarshal(value, subscriptions); err != nil {
			return nil, fmt.Errorf("failed to read the subscriptions: %w", err)
		}
	}
	if subscriptions.Subscriptions == nil {
		subscriptions.Subscriptions = map[string]*Subscription{}
	}
	return subscriptions, nil
}

// storeSubscriptions は購読の一覧を書く。呼ぶ側が subscriptionsLock を持つ。既読のキーは
// ここにしか無いので、書けなかったことは呼んだ側に返す。呼んだ側が古い既読のキーのまま
// 項目を試し直せば、投稿は失われずに重なるだけで済む。
func (p *RSSFeedPlugin) storeSubscriptions(subscriptions *Subscriptions) error {
	value, err := json.Marshal(subscriptions)
	if err != nil {
		return err
	}
	if appErr := p.API.KVSet(subscriptionsKey, value); appErr != nil {
		return appErr
	}
	return nil
}
