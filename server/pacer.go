package main

import (
	"errors"
	"sync"
	"time"
)

// hostGap is the pause between two article page fetches from the same site. A site that
// rate-limits its article pages answers a burst of requests with a 429, so the fetches
// are spaced out. The gap is counted per site rather than per feed, so two feeds of one
// site share it.
const hostGap = time.Second

// limitedHostGap is the pause between two article page fetches from a site that has
// answered 429. Such a site (ORICON NEWS behind Cloudflare, for example) keeps refusing
// for minutes while requests go on arriving above its rate, so a retry a few seconds
// later does not help; the fetches are spread out over time instead. ORICON answered
// 429 to the 17th fetch of a burst, so one fetch a minute stays well below it.
const limitedHostGap = time.Minute

// limitedHostPause is how long a site that has just answered 429 is left alone before
// the next fetch. Each 429 in a row doubles it, up to maxLimitedHostPause; a fetch that
// succeeds starts the count again.
const limitedHostPause = 10 * time.Minute

const maxLimitedHostPause = 2 * time.Hour

// hostPacer spaces out the article page fetches of each site. A site that has never
// answered 429 is fetched at once, after at most hostGap. A site that has answered 429
// is fetched at most once every limitedHostGap, and not at all for a while after a 429;
// the caller defers what cannot be fetched now (see imageBackfill). Both the heartbeat
// and the backfill worker use one pacer, so it is safe for concurrent use.
type hostPacer struct {
	mu    sync.Mutex
	hosts map[string]*hostPace
}

type hostPace struct {
	// next is the earliest time the next fetch may start
	next time.Time
	// limited is set once the site has answered 429, and stays set while the plugin runs
	limited bool
	// pause is the wait after the latest 429, doubled by each 429 in a row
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

// reserve claims the next fetch from host and returns how long the caller must wait
// before starting it, and whether the site has answered 429 since the plugin started. It
// returns ok false, and claims nothing, when the site has answered 429 and its next fetch
// is not due yet: the caller then fetches nothing now.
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

// markLimited makes host fetched at the slow pace from now on without pausing it. The
// backfill worker uses it for the sites of the queued items, which answered 429 before
// the plugin last started.
func (p *hostPacer) markLimited(host string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pace(host).limited = true
}

// tooManyRequests records that host answered 429: it is fetched at the slow pace from
// now on, and not at all for a pause that doubles with each 429 in a row.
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

// succeeded records that a fetch from host was answered, so the next 429 pauses it for
// limitedHostPause again rather than for a doubled pause.
func (p *hostPacer) succeeded(host string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pace(host).pause = 0
}

// statusError is an article page that answered with a status other than 2xx
type statusError struct {
	status string
	code   int
}

func (e *statusError) Error() string {
	return "article page answered " + e.status
}

// isTooManyRequests reports whether err is an article page that answered 429
func isTooManyRequests(err error) bool {
	var statusErr *statusError
	return errors.As(err, &statusErr) && statusErr.code == 429
}
