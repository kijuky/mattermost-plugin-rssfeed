package main

import (
	"os"
	"path/filepath"

	"github.com/mattermost/mattermost/server/public/model"
)

const botName = "rssfeedbot"
const botDisplayName = "RSSFeed Plugin"

func (p *RSSFeedPlugin) OnActivate() error {
	botUserID, err := p.ensureBotExists()
	if err != nil {
		p.API.LogError("Failed to find "+botDisplayName+" user", "err", err)
		return err
	}
	p.botUserID = botUserID

	if err := p.API.RegisterCommand(getCommand()); err != nil {
		p.API.LogError("Failed to register the /feed command", "err", err.Error())
	}
	p.configChanged = make(chan struct{}, 1)
	p.pacer = newHostPacer()
	p.stop = make(chan struct{})
	go p.runHeartbeat(p.stop)
	go p.runImageBackfill(p.stop)

	return nil
}

func (p *RSSFeedPlugin) OnDeactivate() error {
	if p.stop != nil {
		close(p.stop)
	}
	return nil
}

// ensureBotExists はボットを作り、既にあればそれを探して、ユーザー ID を返す。
func (p *RSSFeedPlugin) ensureBotExists() (string, *model.AppError) {
	bot, createErr := p.API.CreateBot(&model.Bot{
		Username:    botName,
		DisplayName: botDisplayName,
		Description: "Allows users to subscribe to RSS feeds.",
	})
	if createErr == nil {
		if err := p.setBotProfileImage(bot.UserId); err != nil {
			p.API.LogError("Failed to set profile image for bot", "err", err)
		}
		return bot.UserId, nil
	}

	// 作れないのは、既にあるから
	user, err := p.API.GetUserByUsername(botName)
	if err != nil || user == nil {
		return "", err
	}
	bot, err = p.API.GetBot(user.Id, true)
	if err != nil {
		return "", err
	}
	return bot.UserId, nil
}

func (p *RSSFeedPlugin) setBotProfileImage(botUserID string) *model.AppError {
	bundlePath, err := p.API.GetBundlePath()
	if err != nil {
		return &model.AppError{Message: err.Error()}
	}

	profileImage, err := os.ReadFile(filepath.Join(bundlePath, "assets", "rss.png"))
	if err != nil {
		return &model.AppError{Message: err.Error()}
	}

	return p.API.SetProfileImage(botUserID, profileImage)
}
