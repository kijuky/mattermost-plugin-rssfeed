package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
)

// commandHelp は /feed help で出す説明。
const commandHelp = "###### Mattermost RSSFeed Plugin - Slash Command Help\n" +
	"* `/feed subscribe url` or `/feed sub url` - Connect your Mattermost channel to an RSS feed\n" +
	"* `/feed list` - Lists the RSS feeds you have subscribed to\n" +
	"* `/feed unsubscribe url` or `/feed unsub url` - Unsubscribes the Mattermost channel from the RSS feed"

// subscribeTimeout は /feed subscribe がフィードを待つ上限。答えの遅いフィードがある
// （books.rakuten.co.jp は約 10 秒かかった）ので、ふつうの要求より長くする。
const subscribeTimeout = 30 * time.Second

func getCommand() *model.Command {
	return &model.Command{
		Trigger:          "feed",
		DisplayName:      "RSSFeed",
		Description:      "Allows user to subscribe to an RSS feed.",
		AutoComplete:     true,
		AutoCompleteDesc: "Available commands: list, subscribe, sub, unsubscribe, unsub, help",
		AutoCompleteHint: "[command]",
	}
}

// ephemeral はコマンドを打った人にだけ見える応答を返す。
func ephemeral(text string) *model.CommandResponse {
	return &model.CommandResponse{
		ResponseType: model.CommandResponseTypeEphemeral,
		Text:         text,
		Type:         model.PostTypeDefault,
	}
}

// ExecuteCommand は /feed を実行する。
func (p *RSSFeedPlugin) ExecuteCommand(c *plugin.Context, args *model.CommandArgs) (*model.CommandResponse, *model.AppError) {
	fields := strings.Fields(args.Command)
	if len(fields) == 0 || fields[0] != "/feed" {
		return &model.CommandResponse{}, nil
	}
	action := ""
	if len(fields) > 1 {
		action = fields[1]
	}
	var parameters []string
	if len(fields) > 2 {
		parameters = fields[2:]
	}

	switch action {
	case "list":
		return p.executeList(args.ChannelId), nil
	case "subscribe", "sub":
		feedURL, response := oneURL(parameters)
		if response != nil {
			return response, nil
		}
		return p.executeSubscribe(args.ChannelId, feedURL), nil
	case "unsubscribe", "unsub":
		feedURL, response := oneURL(parameters)
		if response != nil {
			return response, nil
		}
		return p.executeUnsubscribe(args.ChannelId, feedURL), nil
	default:
		return ephemeral(commandHelp), nil
	}
}

// oneURL は引数がちょうど 1 つの URL であることを確かめる。そうでなければ応答を返す。
func oneURL(parameters []string) (string, *model.CommandResponse) {
	switch len(parameters) {
	case 0:
		return "", ephemeral("Please specify a url.")
	case 1:
		return parameters[0], nil
	default:
		return "", ephemeral("Please specify a valid url.")
	}
}

func (p *RSSFeedPlugin) executeList(channelID string) *model.CommandResponse {
	subscriptions, err := p.getSubscriptions()
	if err != nil {
		p.API.LogError("failed to read the subscriptions", "error", err.Error())
		return ephemeral(err.Error())
	}

	text := "### Subscriptions in this channel\n"
	for _, subscription := range subscriptions.Subscriptions {
		if subscription.ChannelID != channelID {
			continue
		}
		text += fmt.Sprintf("* `%s`", subscription.URL)
		if subscription.PagesRefused {
			text += " (the site refuses article pages; subscribe again to fetch them)"
		}
		text += "\n"
	}
	return ephemeral(text)
}

func (p *RSSFeedPlugin) executeSubscribe(channelID, feedURL string) *model.CommandResponse {
	config := p.getConfiguration()
	if err := feedURLAllowed(feedURL, config.AllowHTTP); err != nil {
		return ephemeral(err.Error())
	}

	// 読めないフィードを購読すると、定期実行のたびにエラーが出るだけなので、先に読んで確かめる
	ctx, cancel := context.WithTimeout(context.Background(), subscribeTimeout)
	defer cancel()
	if _, err := fetchFeed(ctx, feedURL, config.AllowHTTP, config.fetchUserAgent()); err != nil {
		return ephemeral(fmt.Sprintf("Could not read a feed from %s: %s", feedURL, err.Error()))
	}

	if err := p.subscribe(channelID, feedURL); err != nil {
		p.API.LogError("failed to subscribe", "url", feedURL, "error", err.Error())
		return ephemeral(err.Error())
	}
	return ephemeral(fmt.Sprintf("Successfully subscribed to %s.", feedURL))
}

func (p *RSSFeedPlugin) executeUnsubscribe(channelID, feedURL string) *model.CommandResponse {
	if err := p.unsubscribe(channelID, feedURL); err != nil {
		p.API.LogError("failed to unsubscribe", "url", feedURL, "error", err.Error())
		return ephemeral("Encountered an error trying to unsubscribe. Please try again.")
	}
	return ephemeral(fmt.Sprintf("Successfully unsubscribed from %s.", feedURL))
}
