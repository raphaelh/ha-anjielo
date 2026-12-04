package main

// Viewer lease: the talk card proves that someone is actually looking at the
// video (pictures painted on a visible screen) by renewing a lease every few
// seconds, through the integration (POST /api/viewer). RTSP readers that asked
// for it ("?lease=1" in the URL, as the integration's talk cameras do) are
// served only while a lease is active, and closed once none is left.
//
// Why: a phone left on the dashboard, screen locked, does not always tell the
// page it is hidden; its WebRTC session can keep the media open for
// hours.
// A frozen page sends nothing, so the lease runs out on its own.
//
// Readers without "?lease=1" (a hand-written go2rtc config, HA's camera) are
// not affected.

import (
	"log/slog"
	"sync"
	"time"
)

const (
	leaseMin     = 10 * time.Second
	leaseMax     = 5 * time.Minute
	leaseDefault = 90 * time.Second
	// leaseGrace: how long a closed view keeps the lease. A card that closes
	// and reopens at once (page reload, dashboard re-render) is not refused in
	// between: go2rtc, reopening its connection for the new view at that
	// moment, stayed stuck on the refusal ("start from CONN state") and the
	// picture froze until HA restarted.
	leaseGrace = 10 * time.Second
)

type viewerLease struct {
	mu      sync.Mutex
	viewers map[string]time.Time // viewer id -> end of its lease
	now     func() time.Time
}

func newViewerLease() *viewerLease {
	return &viewerLease{viewers: map[string]time.Time{}, now: time.Now}
}

// Renew extends the lease of one viewer (an id the card picks); d <= 0 ends it
// (the card closed its view) after leaseGrace, never later than it would have
// ended. Returns true when this viewer had no lease running (a new view, worth
// a log line; renewals are not).
func (l *viewerLease) Renew(id string, d time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	until, ok := l.viewers[id]
	if d <= 0 {
		if end := now.Add(leaseGrace); ok && end.Before(until) {
			l.viewers[id] = end
		}
		return false
	}
	d = min(max(d, leaseMin), leaseMax)
	l.viewers[id] = now.Add(d)
	return !ok || now.After(until)
}

// Active reports whether at least one viewer holds a lease.
func (l *viewerLease) Active() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for id, until := range l.viewers {
		if now.After(until) {
			delete(l.viewers, id)
		}
	}
	return len(l.viewers) > 0
}

// logLimiter keeps a repeated message to one line per period: the first one
// at once, then a count of the others ("+N in 1m"). A client retrying every
// 5 s for hours wrote ~2,900 lines an hour and pushed the previous day's logs
// out of the Supervisor's journal.
type logLimiter struct {
	mu     sync.Mutex
	period time.Duration
	last   map[string]time.Time
	count  map[string]int
	now    func() time.Time
}

func newLogLimiter(period time.Duration) *logLimiter {
	return &logLimiter{period: period, last: map[string]time.Time{}, count: map[string]int{}, now: time.Now}
}

// Info logs msg under key unless it was logged less than period ago; the
// skipped ones are counted and reported with the next line.
func (ll *logLimiter) Info(key, msg string, args ...any) {
	ll.mu.Lock()
	now := ll.now()
	if t, ok := ll.last[key]; ok && now.Sub(t) < ll.period {
		ll.count[key]++
		ll.mu.Unlock()
		return
	}
	skipped := ll.count[key]
	ll.last[key], ll.count[key] = now, 0
	ll.mu.Unlock()
	if skipped > 0 {
		args = append(args, "repeated", skipped)
	}
	slog.Info(msg, args...)
}

// Reset forgets key: the next line is logged at once (the condition changed).
func (ll *logLimiter) Reset(key string) {
	ll.mu.Lock()
	delete(ll.last, key)
	delete(ll.count, key)
	ll.mu.Unlock()
}
