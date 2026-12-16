package main

import (
	"sync"
	"time"
)

// hostGap は同じサイトの記事ページを続けて取得するときの間隔。記事ページにレート制限を
// かけるサイトは、まとまった要求に 429 を返す。フィードごとではなくサイトごとに数えるので、
// 同じサイトの 2 つのフィードは間隔を分け合う。
const hostGap = time.Second

// limitedHostGap は、429 を返したサイトの記事ページの取得の間隔。そうしたサイト（Cloudflare の
// 後ろの ORICON NEWS など）は、上限を超えて要求が来続ける間は数分断り続けるので、数秒後の
// 取り直しでは通らない。時間をかけて散らす。ORICON はまとめて取ると 17 件目で 429 を返した
// ので、1 分に 1 件なら十分に下回る。
const limitedHostGap = time.Minute

// limitedHostPause は、429 を返したばかりのサイトを休ませる時間。429 が続くたびに倍にし、
// maxLimitedHostPause で止める。取得に成功すると数え直す。
const limitedHostPause = 10 * time.Minute

const maxLimitedHostPause = 2 * time.Hour

// hostPacer は記事ページの取得の間隔をサイトごとに数える。429 を返したことの無いサイトは、
// 長くても hostGap 待てば取得できる。429 を返したサイトは limitedHostGap に 1 回までで、429 の
// 直後はしばらく取得しない。今取得できない分は、呼んだ側が後回しにする（imageBackfill）。
// 心拍とバックフィルが 1 つの hostPacer を同時に使う。
type hostPacer struct {
	mu    sync.Mutex
	hosts map[string]*hostPace
}

type hostPace struct {
	// next は次の取得を始めてよい時刻
	next time.Time
	// limited はサイトが 429 を返したら立ち、プラグインが動いている間は立ったまま
	limited bool
	// pause は最後の 429 の後の休み。429 が続くたびに倍になる
	pause time.Duration
}

func newHostPacer() *hostPacer {
	return &hostPacer{hosts: map[string]*hostPace{}}
}

func (p *hostPacer) pace(host string) *hostPace {
	pace, ok := p.hosts[host]
	if !ok {
		pace = &hostPace{}
		p.hosts[host] = pace
	}
	return pace
}

// reserve は host の次の取得を予約し、取得を始めるまでの待ちと、プラグインの起動後にサイトが
// 429 を返したかどうかを返す。429 を返したサイトで次の取得の番がまだなら、何も予約せずに
// ok false を返す。
func (p *hostPacer) reserve(host string, now time.Time) (wait time.Duration, limited, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pace := p.pace(host)
	if pace.limited {
		if now.Before(pace.next) {
			return 0, true, false
		}
		pace.next = now.Add(limitedHostGap)
		return 0, true, true
	}
	start := now
	if pace.next.After(now) {
		start = pace.next
	}
	pace.next = start.Add(hostGap)
	return start.Sub(now), false, true
}

// markLimited は、休ませずに、host をこれからゆっくり取得するようにする。バックフィルの列に
// あるサイトは、プラグインの前回の起動の間に 429 を返している。
func (p *hostPacer) markLimited(host string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pace(host).limited = true
}

// record は host の取得の結果を記録し、429 だったかどうかを返す。
func (p *hostPacer) record(host string, err error, now time.Time) bool {
	switch {
	case isTooManyRequests(err):
		p.tooManyRequests(host, now)
		return true
	case err == nil:
		p.succeeded(host)
	}
	return false
}

// tooManyRequests は host が 429 を返したことを記録する。これからはゆっくり取得し、429 が
// 続くたびに倍になる間は取得しない。
func (p *hostPacer) tooManyRequests(host string, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pace := p.pace(host)
	pace.limited = true
	if pace.pause == 0 {
		pace.pause = limitedHostPause
	} else {
		pace.pause = min(2*pace.pause, maxLimitedHostPause)
	}
	pace.next = now.Add(pace.pause)
}

// succeeded は host の取得が答えられたことを記録する。次の 429 の休みは、倍ではなく
// limitedHostPause に戻る。
func (p *hostPacer) succeeded(host string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pace(host).pause = 0
}
