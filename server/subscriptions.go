package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/mmcdole/gofeed"
)

// Subscription Object
type Subscription struct {
	ChannelID string
	URL       string
	// XML is the last feed, saved by versions that did not have Seen
	XML string
	// Seen holds the keys of the items that have already been handled, newest feed first
	Seen []string
}

// seenKeys returns the keys of the items that have already been handled
func (s *Subscription) seenKeys() ([]string, error) {
	if len(s.Seen) > 0 || s.XML == "" {
		return s.Seen, nil
	}

	feed, err := gofeed.NewParser().ParseString(s.XML)
	if err != nil {
		return nil, err
	}
	return mergeSeen(nil, feed), nil
}

const SUBSCRIPTIONS_KEY = "subscriptions"

// Subscriptions map to key value pairs
type Subscriptions struct {
	Subscriptions map[string]*Subscription
}

// Subscribe prosses the /feed subscribe <channel> <url>
func (p *RSSFeedPlugin) subscribe(ctx context.Context, channelID string, url string) error {
	sub := &Subscription{
		ChannelID: channelID,
		URL:       url,
		XML:       "",
	}

	key := getKey(channelID, url)
	if err := p.addSubscription(key, sub); err != nil {
		p.API.LogError(err.Error())
		return err
	}

	return nil
}

func (p *RSSFeedPlugin) addSubscription(key string, sub *Subscription) error {
	currentSubscriptions, err := p.getSubscriptions()
	if err != nil {
		p.API.LogError(err.Error())
		return err
	}

	// check if url already exists
	_, ok := currentSubscriptions.Subscriptions[key]
	if !ok {
		currentSubscriptions.Subscriptions[key] = &Subscription{ChannelID: sub.ChannelID, URL: sub.URL}
		err = p.storeSubscriptions(currentSubscriptions)
		if err != nil {
			p.API.LogError(err.Error())
			return err
		}

	}

	return nil
}

func (p *RSSFeedPlugin) getSubscriptions() (*Subscriptions, error) {
	var subscriptions *Subscriptions

	value, err := p.API.KVGet(SUBSCRIPTIONS_KEY)
	if err != nil {
		p.API.LogError(err.Error())
		return nil, err
	}

	if value == nil {
		subscriptions = &Subscriptions{Subscriptions: map[string]*Subscription{}}
	} else {
		json.NewDecoder(bytes.NewReader(value)).Decode(&subscriptions)
	}

	return subscriptions, nil
}

func (p *RSSFeedPlugin) storeSubscriptions(s *Subscriptions) error {
	b, err := json.Marshal(s)
	if err != nil {
		p.API.LogError(err.Error())
		return err
	}

	// The keys of handled items live only in this store, so a failed write must be
	// reported: the caller then keeps the old seen keys and tries the items again,
	// which repeats a post rather than losing it.
	if err := p.API.KVSet(SUBSCRIPTIONS_KEY, b); err != nil {
		p.API.LogError("failed to store subscriptions: " + err.Error())
		return err
	}
	return nil
}

func (p *RSSFeedPlugin) unsubscribe(channelID string, url string) error {

	currentSubscriptions, err := p.getSubscriptions()
	if err != nil {
		p.API.LogError(err.Error())
		return err
	}

	key := getKey(channelID, url)
	_, ok := currentSubscriptions.Subscriptions[key]
	if ok {
		delete(currentSubscriptions.Subscriptions, key)
		if err := p.storeSubscriptions(currentSubscriptions); err != nil {
			p.API.LogError(err.Error())
			return err
		}
	}

	return nil
}

func (p *RSSFeedPlugin) updateSubscription(subscription *Subscription) error {
	currentSubscriptions, err := p.getSubscriptions()
	if err != nil {
		p.API.LogError(err.Error())
		return err
	}

	key := getKey(subscription.ChannelID, subscription.URL)
	_, ok := currentSubscriptions.Subscriptions[key]
	if ok {
		currentSubscriptions.Subscriptions[key] = subscription
		if err := p.storeSubscriptions(currentSubscriptions); err != nil {
			p.API.LogError(err.Error())
			return err
		}
	}
	return nil
}

func getKey(channelID string, url string) string {
	return fmt.Sprintf("%s/%s", channelID, url)
}
