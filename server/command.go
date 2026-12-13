package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mattermost/mattermost/server/public/plugin"
	"github.com/mattermost/mattermost/server/public/shared/mlog"
)

// COMMAND_HELP is the text you see when you type /feed help
const COMMAND_HELP = `* |/feed subscribe url| or |/feed sub url| - Connect your Mattermost channel to an RSS feed 
* |/feed list| - Lists the RSS feeds you have subscribed to
* |/feed unsubscribe url| or |/feed unsub url| - Unsubscribes the Mattermost channel from the RSS feed`

// subscribeTimeout limits how long /feed subscribe waits for the feed. Some feeds answer
// slowly (books.rakuten.co.jp took about 10 seconds), so the wait is longer than a normal
// request needs.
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

func getCommandResponse(responseType, text string) *model.CommandResponse {
	return &model.CommandResponse{
		ResponseType: responseType,
		Text:         text,
		Type:         model.PostTypeDefault,
	}
}

// feedURLAllowed refuses feed URLs that would be read over plain http, unless the System
// Console setting AllowHTTP is checked. http feeds travel without encryption, so they are
// not accepted by default.
func feedURLAllowed(rawURL string, allowHTTP bool) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("not a valid URL: %s", rawURL)
	}
	if u.Scheme == "http" && !allowHTTP {
		return errors.New("feeds over http are not accepted; use an https URL, or check \"Accept feed URLs that use http\" in the RSSFeed plugin settings")
	}
	return nil
}

// ExecuteCommand will execute commands ...
func (p *RSSFeedPlugin) ExecuteCommand(c *plugin.Context, args *model.CommandArgs) (*model.CommandResponse, *model.AppError) {

	split := strings.Fields(args.Command)
	command := split[0]
	parameters := []string{}
	action := ""
	if len(split) > 1 {
		action = split[1]
	}
	if len(split) > 2 {
		parameters = split[2:]
	}

	if command != "/feed" {
		return &model.CommandResponse{}, nil
	}

	switch action {
	case "list":
		txt := "### Subscriptions in this channel\n"
		subscriptions, err := p.getSubscriptions()
		if err != nil {
			return getCommandResponse(model.CommandResponseTypeEphemeral, err.Error()), nil
		}

		for _, value := range subscriptions.Subscriptions {
			if value.ChannelID == args.ChannelId {
				txt += fmt.Sprintf("* `%s`\n", value.URL)
			}
		}
		return getCommandResponse(model.CommandResponseTypeEphemeral, txt), nil
	case "subscribe", "sub":

		if len(parameters) == 0 {
			return getCommandResponse(model.CommandResponseTypeEphemeral, "Please specify a url."), nil
		} else if len(parameters) > 1 {
			return getCommandResponse(model.CommandResponseTypeEphemeral, "Please specify a valid url."), nil
		}

		url := parameters[0]

		if err := feedURLAllowed(url, p.getConfiguration().AllowHTTP); err != nil {
			return getCommandResponse(model.CommandResponseTypeEphemeral, err.Error()), nil
		}

		ctx, cancel := context.WithTimeout(context.Background(), subscribeTimeout)
		defer cancel()

		if _, err := fetchFeed(ctx, url, p.getConfiguration().AllowHTTP); err != nil {
			return getCommandResponse(model.CommandResponseTypeEphemeral, fmt.Sprintf("Could not read a feed from %s: %s", url, err.Error())), nil
		}

		if err := p.subscribe(ctx, args.ChannelId, url); err != nil {
			return getCommandResponse(model.CommandResponseTypeEphemeral, err.Error()), nil
		}

		return getCommandResponse(model.CommandResponseTypeEphemeral, fmt.Sprintf("Successfully subscribed to %s.", url)), nil
	case "unsubscribe", "unsub":
		if len(parameters) == 0 {
			return getCommandResponse(model.CommandResponseTypeEphemeral, "Please specify a url."), nil
		} else if len(parameters) > 1 {
			return getCommandResponse(model.CommandResponseTypeEphemeral, "Please specify a valid url."), nil
		}

		url := parameters[0]

		if err := p.unsubscribe(args.ChannelId, url); err != nil {
			mlog.Error(err.Error())
			return getCommandResponse(model.CommandResponseTypeEphemeral, "Encountered an error trying to unsubscribe. Please try again."), nil
		}

		return getCommandResponse(model.CommandResponseTypeEphemeral, fmt.Sprintf("Succesfully unsubscribed from %s.", url)), nil
	case "help":
		text := "###### Mattermost RSSFeed Plugin - Slash Command Help\n" + strings.Replace(COMMAND_HELP, "|", "`", -1)
		return getCommandResponse(model.CommandResponseTypeEphemeral, text), nil
	default:
		text := "###### Mattermost RSSFeed Plugin - Slash Command Help\n" + strings.Replace(COMMAND_HELP, "|", "`", -1)
		return getCommandResponse(model.CommandResponseTypeEphemeral, text), nil
	}
}
