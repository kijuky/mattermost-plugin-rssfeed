package main

import (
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
}

func main() {
	plugin.ClientMain(&RSSFeedPlugin{})
}
