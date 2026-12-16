package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHostPacerSpacesFetchesOfOneSite(t *testing.T) {
	pacer := newHostPacer()
	now := time.Date(2026, 12, 16, 18, 38, 0, 0, time.UTC)

	if wait, limited, ok := pacer.reserve("www.oricon.co.jp", now); !ok || limited || wait != 0 {
		t.Fatalf("first fetch: wait %s, limited %v, ok %v; want 0, false, true", wait, limited, ok)
	}
	// A second feed of the same site shares the gap.
	if wait, _, ok := pacer.reserve("www.oricon.co.jp", now); !ok || wait != hostGap {
		t.Errorf("second fetch: wait %s, ok %v; want %s, true", wait, ok, hostGap)
	}
	// The third waits behind the second.
	if wait, _, _ := pacer.reserve("www.oricon.co.jp", now); wait != 2*hostGap {
		t.Errorf("third fetch: wait %s, want %s", wait, 2*hostGap)
	}
	// Another site does not wait for this one.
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

	// A fetch that succeeds starts the count again.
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

func TestIsTooManyRequests(t *testing.T) {
	for _, tt := range []struct {
		status int
		want   bool
	}{
		{http.StatusTooManyRequests, true},
		{http.StatusServiceUnavailable, false},
		{http.StatusForbidden, false},
	} {
		t.Run(fmt.Sprint(tt.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
			}))
			defer server.Close()
			_, _, err := fetchArticleMetadataAttempts(t.Context(), server.URL, http.DefaultClient, true, userAgent(), 1)
			if err == nil {
				t.Fatal("fetch succeeded")
			}
			if got := isTooManyRequests(err); got != tt.want {
				t.Errorf("isTooManyRequests(%q) = %v, want %v", err, got, tt.want)
			}
			// The message stays the one the log has shown so far.
			if want := fmt.Sprintf("article page answered %d %s", tt.status, http.StatusText(tt.status)); err.Error() != want {
				t.Errorf("error %q, want %q", err, want)
			}
		})
	}
}

func TestPostImageAndIconWithoutAttemptsDoesNotFetch(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
	}))
	defer server.Close()
	item := parse(t, rss1Feed).Items[0]
	item.Link = server.URL + "/article"
	image, _, err := postImageAndIconAttempts(t.Context(), item, server.URL+"/feed.xml", server.URL, true, http.DefaultClient, userAgent(), 0)
	if err != nil || image != "" || requests != 0 {
		t.Errorf("image %q, err %v, requests %d; want \"\", nil, 0", image, err, requests)
	}
}

func TestFetchArticleMetadataAttemptsReadsOnce(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	if _, _, err := fetchArticleMetadataAttempts(t.Context(), server.URL, http.DefaultClient, true, userAgent(), 1); err == nil {
		t.Fatal("fetch succeeded")
	}
	if requests != 1 {
		t.Errorf("%d requests, want 1", requests)
	}
}
