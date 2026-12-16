package main

import (
	"testing"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
)

// fakeKV は KV とログだけを持つ plugin.API。ほかのメソッドを呼ぶと panic する。
type fakeKV struct {
	plugin.API
	values map[string][]byte
}

func (f *fakeKV) KVGet(key string) ([]byte, *model.AppError) {
	return f.values[key], nil
}

func (f *fakeKV) KVSet(key string, value []byte) *model.AppError {
	f.values[key] = value
	return nil
}

func (f *fakeKV) LogError(string, ...any) {}

func newFakeKVPlugin(values map[string][]byte) *RSSFeedPlugin {
	p := &RSSFeedPlugin{}
	p.SetAPI(&fakeKV{values: values})
	return p
}

func TestSubscribeAndUnsubscribe(t *testing.T) {
	p := newFakeKVPlugin(map[string][]byte{})

	for range 2 {
		if err := p.subscribe("channel", "https://example.com/feed.xml"); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.subscribe("channel", "https://example.com/other.xml"); err != nil {
		t.Fatal(err)
	}
	subscriptions, err := p.getSubscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(subscriptions.Subscriptions) != 2 {
		t.Errorf("%d subscriptions, want 2: the same feed is subscribed once", len(subscriptions.Subscriptions))
	}

	if err := p.unsubscribe("channel", "https://example.com/feed.xml"); err != nil {
		t.Fatal(err)
	}
	subscriptions, err = p.getSubscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := subscriptions.Subscriptions[subscriptionKey("channel", "https://example.com/other.xml")]; !ok || len(subscriptions.Subscriptions) != 1 {
		t.Errorf("subscriptions = %v, want only the other feed", subscriptions.Subscriptions)
	}
}

// フィードを読んでいる間に除かれた購読は、既読のキーを書き戻しても生き返らない。
func TestUpdateSubscriptionDoesNotRestoreAnUnsubscribedFeed(t *testing.T) {
	p := newFakeKVPlugin(map[string][]byte{})
	if err := p.updateSubscription(&Subscription{ChannelID: "channel", URL: "https://example.com/feed.xml", Seen: []string{"guid:1"}}); err != nil {
		t.Fatal(err)
	}
	subscriptions, err := p.getSubscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(subscriptions.Subscriptions) != 0 {
		t.Errorf("subscriptions = %v, want none", subscriptions.Subscriptions)
	}
}

func TestLoadSubscriptions(t *testing.T) {
	// 読めない JSON はエラーにする。空の一覧として扱うと、次の書き込みで全部の購読が消える
	p := newFakeKVPlugin(map[string][]byte{subscriptionsKey: []byte("{")})
	if _, err := p.getSubscriptions(); err == nil {
		t.Error("broken JSON: want an error, got none")
	}

	p = newFakeKVPlugin(map[string][]byte{subscriptionsKey: []byte(`{"Subscriptions":null}`)})
	if err := p.subscribe("channel", "https://example.com/feed.xml"); err != nil {
		t.Errorf("a null map: subscribe failed: %s", err)
	}
}
