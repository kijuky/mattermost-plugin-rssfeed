package main

import (
	"net/http"
	"sync"

	"github.com/mattermost/mattermost/server/public/plugin"
)

// RSSFeedPlugin は、購読したフィードの新しい項目をチャンネルに投稿するプラグイン。
type RSSFeedPlugin struct {
	plugin.MattermostPlugin

	// configuration は getConfiguration・setConfiguration を通して読み書きする
	configurationLock sync.RWMutex
	configuration     *configuration

	botUserID string

	// pacer は記事ページの取得の間隔をホストごとに管理する。定期実行とバックフィルの両方が使う。
	pacer *hostPacer

	// subscriptionsLock は KV の購読の一覧の読み書きを守る。一覧は 1 つの値なので、定期実行の
	// 更新とコマンドの購読が重なると、片方の書き込みが消える。
	subscriptionsLock sync.Mutex

	// backfillLock は KV のバックフィルキューの読み書きを守る。定期実行が足し、バックフィルが取り出す。
	backfillLock sync.Mutex

	// configChanged は設定が変わったことを定期実行のループに知らせる。短くした間隔を、今の待ちが
	// 終わるのを待たずに効かせるため。
	configChanged chan struct{}

	// stop はプラグインの停止で閉じ、定期実行とバックフィルのループを終わらせる。
	stop chan struct{}

	// articleClient は記事ページと画像の取得に使うクライアント。nil なら設定から作る
	// （newArticleClient）。テストがループバックのサーバーに取得させるときだけ差し替える。
	articleClient *http.Client
}

// articleFetcher は、今の設定で記事ページと画像を取得する articleFetcher を返す。
func (p *RSSFeedPlugin) articleFetcher(config *configuration) articleFetcher {
	fetcher := newArticleFetcher(config)
	if p.articleClient != nil {
		fetcher.client = p.articleClient
	}
	return fetcher
}

func main() {
	plugin.ClientMain(&RSSFeedPlugin{})
}
