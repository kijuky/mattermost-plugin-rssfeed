package main

import (
	"context"
	"net/url"
	"time"

	"github.com/mattermost/mattermost/server/public/model"
	"github.com/mmcdole/gofeed/v2"
)

// createBotPost は購読のフィードの項目を 1 件投稿する。記事ページの取得を断られたら、購読に
// 印を付ける（Subscription.PagesRefused）。呼んだ側が購読を保存する。
func (p *RSSFeedPlugin) createBotPost(ctx context.Context, subscription *Subscription, feed *gofeed.Feed, item *gofeed.Item) error {
	channelID, feedURL := subscription.ChannelID, subscription.URL
	config := p.getConfiguration()
	title, text := p.postContent(ctx, config, feed, item)

	fetcher := p.articleFetcher(config)
	if subscription.PagesRefused {
		fetcher.fetchPages = false
	}

	// 投稿のリンクと記事ページの取得には、絶対 URL で https にしたリンクを使う。item 自身の
	// リンクは変えない。既読のキー（itemKey）が変わるため。
	article := *item
	article.Link = articleLink(feedURL, item.Link, config.AllowHTTP)
	media, host, deferred, mediaErr := p.readArticle(ctx, fetcher, &article, feedURL, feed.Link)

	post := &model.Post{
		UserId:    p.botUserID,
		ChannelId: channelID,
		Type:      model.PostTypeMessageAttachment,
		Props: map[string]any{
			model.PostPropsAttachments: []*model.MessageAttachment{
				{
					Title:      encodeAttachmentText(title),
					TitleLink:  article.Link,
					Text:       text,
					Timestamp:  item.PublishedRaw,
					AuthorName: encodeAttachmentText(feed.Title),
					AuthorLink: feed.Link,
					AuthorIcon: media.icon,
					// 本文には画像を入れず、選んだ 1 枚を添付の末尾に出す。モバイルの
					// クライアントは ImageURL を画像のブロックにして、大きさを自分で測る。
					ImageURL: media.image,
					Footer:   itemDate(item, media.date),
				},
			},
		},
	}

	created, appErr := p.API.CreatePost(post)
	if appErr != nil {
		p.API.LogError("failed to create a post", "url", article.Link, "error", appErr.Error())
		return appErr
	}

	// ログは投稿の後に出す。投稿できなかった項目をログに書かないため。
	if isRefusal(mediaErr) {
		// 断られた記事ページは、項目ごとではなく購読で 1 回だけ記録する
		subscription.PagesRefused = true
		fetcher.fetchPages = false
		p.API.LogWarn("stopped fetching the article pages of a feed because the site refuses them; subscribe to the feed again to fetch them again",
			"feed", feedURL,
			"url", article.Link,
			"error", mediaErr.Error())
		mediaErr = nil
	}
	for _, rejected := range media.rejectedImages {
		p.API.LogInfo("an image candidate is not valid; tried the next one", "url", article.Link, "error", rejected.Error())
	}
	switch {
	case deferred && !media.thumbnail:
		// 記事ページの og:image と twitter:image をまだ見ていない。本文の画像で代えたか、
		// 画像なしで投稿してあり、後で選び直す
		p.queueImageBackfill(imageBackfill{
			PostID:   created.Id,
			Link:     article.Link,
			Host:     host,
			Fallback: media.image,
			Added:    created.CreateAt,
		}, mediaErr)
	case media.image != "":
		if mediaErr != nil {
			// 画像はあるが、記事ページのアイコンと日付は取れなかった
			p.API.LogWarn("failed to fetch the article page", "url", article.Link, "error", mediaErr.Error())
		}
	case mediaErr != nil:
		p.API.LogWarn("posted an item without an image because the article page cannot be fetched",
			"url", article.Link,
			"feed", feedURL,
			"error", mediaErr.Error())
	case len(media.rejectedImages) > 0:
		p.API.LogWarn("posted an item without an image because no image candidate is valid",
			"url", article.Link,
			"feed", feedURL)
	case !fetcher.fetchPages:
		// 設定か、サイトに断られて記事ページを取得しないので、画像はフィードと本文のものしか無い
		p.API.LogInfo("posted an item without an image because the feed names none and article pages are not fetched",
			"url", article.Link,
			"feed", feedURL)
	default:
		// フィードも記事ページも画像を示していない。画像を出さないサイトでは普通のこと
		p.API.LogInfo("posted an item without an image because the feed and the article page name none",
			"url", article.Link,
			"feed", feedURL)
	}

	return nil
}

// postContent は投稿のタイトルと本文を返す。
func (p *RSSFeedPlugin) postContent(ctx context.Context, config *configuration, feed *gofeed.Feed, item *gofeed.Item) (string, string) {
	title := item.Title
	body := itemBody(item, config.titleSimilarityThreshold())
	if config.translateEnabled() && needsTranslation(feed.Language, config.TranslateTarget) {
		title, body = p.translateItem(ctx, config, feed, title, body)
	}
	// タイトルは訳した後に切る。訳文の言語によらず、設定の長さを超えないように。
	title = postTitle(title, config.maxTitleLength())

	text, err := postText(body, config.maxTextLength())
	if err != nil {
		p.API.LogError("failed to convert the text of an item", "url", item.Link, "error", err.Error())
		text = ""
	}
	return title, text
}

// readArticle は記事ページを取得し、投稿の画像とアイコンを選ぶ。次の場合は deferred を返す。
// 呼んだ側は、フィードの画像か本文の画像があればそれで、無ければ画像なしで投稿し、記事ページの
// 画像は後で取得し直す（imageBackfill）。
//   - ホストが 429 後の待機時間内で、記事ページを取得しなかった
//   - 記事ページの取得が、時間が経てば解消するエラー（isTransient）で失敗した
//
// host は記事ページのホストで、取得できないリンクか、設定で記事ページを取得しないときは空。
func (p *RSSFeedPlugin) readArticle(ctx context.Context, fetcher articleFetcher, item *gofeed.Item, feedURL, feedLink string) (media postMedia, host string, deferred bool, err error) {
	if articleURL, parseErr := url.Parse(item.Link); parseErr == nil && fetcher.fetchPages && isAllowedHTTPURL(articleURL, fetcher.allowHTTP) {
		host = articleURL.Host
	}

	attempts := 0
	if host != "" {
		wait, limited, ok := p.pacer.reserve(host, time.Now())
		switch {
		case !ok:
			deferred = true
		case limited:
			// 429 を返したサイトは数分は断り続けるので、数秒おきの取り直しは数えられる
			// 要求を増やすだけ
			attempts = 1
		default:
			attempts = articleFetchAttempts
		}
		time.Sleep(wait)
	}

	media, err = selectPostMedia(ctx, fetcher, item, feedURL, feedLink, attempts)
	if attempts > 0 {
		// 429 ならホストに待機時間を設定する
		p.pacer.record(host, err, time.Now())
		if err != nil && isTransient(err) {
			// 時間が経てば取得できる。画像は後で取得し直す
			deferred = true
		}
	}
	return media, host, deferred, err
}
