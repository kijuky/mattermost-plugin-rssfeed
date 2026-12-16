package main

import (
	"testing"
	"time"
)

func TestHostPacerSpacesFetchesOfOneSite(t *testing.T) {
	pacer := newHostPacer()
	now := time.Date(2026, 12, 16, 18, 38, 0, 0, time.UTC)

	if wait, limited, ok := pacer.reserve("www.oricon.co.jp", now); !ok || limited || wait != 0 {
		t.Fatalf("first fetch: wait %s, limited %v, ok %v; want 0, false, true", wait, limited, ok)
	}
	// 同じサイトの 2 つ目のフィードは間隔を分け合う
	if wait, _, ok := pacer.reserve("www.oricon.co.jp", now); !ok || wait != hostGap {
		t.Errorf("second fetch: wait %s, ok %v; want %s, true", wait, ok, hostGap)
	}
	// 3 つ目は 2 つ目の後ろで待つ
	if wait, _, _ := pacer.reserve("www.oricon.co.jp", now); wait != 2*hostGap {
		t.Errorf("third fetch: wait %s, want %s", wait, 2*hostGap)
	}
	// 別のサイトは待たない
	if wait, _, _ := pacer.reserve("example.com", now); wait != 0 {
		t.Errorf("other site: wait %s, want 0", wait)
	}
}

func TestHostPacerSlowsDownASiteThatAnswered429(t *testing.T) {
	pacer := newHostPacer()
	now := time.Date(2026, 12, 16, 18, 38, 0, 0, time.UTC)
	pacer.tooManyRequests("www.oricon.co.jp", now)

	if _, limited, ok := pacer.reserve("www.oricon.co.jp", now.Add(limitedHostPause-time.Second)); ok || !limited {
		t.Errorf("during the pause: limited %v, ok %v; want true, false", limited, ok)
	}
	at := now.Add(limitedHostPause)
	if wait, limited, ok := pacer.reserve("www.oricon.co.jp", at); !ok || !limited || wait != 0 {
		t.Errorf("after the pause: wait %s, limited %v, ok %v; want 0, true, true", wait, limited, ok)
	}
	if _, _, ok := pacer.reserve("www.oricon.co.jp", at.Add(limitedHostGap-time.Second)); ok {
		t.Error("a fetch within limitedHostGap was allowed")
	}
	if _, _, ok := pacer.reserve("www.oricon.co.jp", at.Add(limitedHostGap)); !ok {
		t.Error("a fetch after limitedHostGap was refused")
	}
}

func TestHostPacerDoublesThePauseOf429InARow(t *testing.T) {
	pacer := newHostPacer()
	now := time.Date(2026, 12, 16, 18, 38, 0, 0, time.UTC)
	host := "www.oricon.co.jp"

	pause := limitedHostPause
	for range 6 {
		pacer.tooManyRequests(host, now)
		if _, _, ok := pacer.reserve(host, now.Add(pause-time.Second)); ok {
			t.Fatalf("a fetch within the pause of %s was allowed", pause)
		}
		if _, _, ok := pacer.reserve(host, now.Add(pause)); !ok {
			t.Fatalf("a fetch after the pause of %s was refused", pause)
		}
		pause = min(2*pause, maxLimitedHostPause)
	}

	// 成功すると数え直す
	pacer.succeeded(host)
	pacer.tooManyRequests(host, now)
	if _, _, ok := pacer.reserve(host, now.Add(limitedHostPause)); !ok {
		t.Errorf("after a success, the pause is not back to %s", limitedHostPause)
	}
}

func TestHostPacerMarkLimitedDoesNotPause(t *testing.T) {
	pacer := newHostPacer()
	now := time.Date(2026, 12, 16, 18, 38, 0, 0, time.UTC)
	pacer.markLimited("www.oricon.co.jp")
	if _, limited, ok := pacer.reserve("www.oricon.co.jp", now); !ok || !limited {
		t.Errorf("limited %v, ok %v; want true, true", limited, ok)
	}
}

func TestHostPacerRecord(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	pacer := newHostPacer()

	if pacer.record("example.com", nil, now) {
		t.Error("a success is not a 429")
	}
	if !pacer.record("example.com", &statusError{status: "429 Too Many Requests", code: 429}, now) {
		t.Error("a 429 is a 429")
	}
	if _, _, ok := pacer.reserve("example.com", now.Add(time.Minute)); ok {
		t.Error("a site that answered 429 is paused")
	}
	if pacer.record("example.com", &statusError{status: "503 Service Unavailable", code: 503}, now) {
		t.Error("a 503 is not a 429")
	}
}
