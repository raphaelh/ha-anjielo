package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	rbase "github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
)

// fakeClock: a settable now() for the lease.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestViewerLease(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	l := newViewerLease()
	l.now = clk.now
	if l.Active() {
		t.Fatal("active with no viewer")
	}
	if !l.Renew("a", 90*time.Second) {
		t.Fatal("first renewal must report a new view")
	}
	if l.Renew("a", 90*time.Second) {
		t.Fatal("a renewal is not a new view")
	}
	clk.add(80 * time.Second)
	if !l.Active() {
		t.Fatal("lease ended early")
	}
	l.Renew("b", time.Second) // clamped to leaseMin: ends at 90 s, like a
	clk.add(15 * time.Second)
	if l.Active() {
		t.Fatal("expired leases still active")
	}
	l.Renew("c", time.Hour) // clamped to leaseMax
	clk.add(leaseMax + time.Second)
	if l.Active() {
		t.Fatal("lease longer than leaseMax")
	}
	l.Renew("d", time.Minute)
	l.Renew("d", 0) // view closed: ends after leaseGrace
	clk.add(leaseGrace + time.Second)
	if l.Active() {
		t.Fatal("ended lease still active")
	}
}

// A closed view keeps the lease for leaseGrace: a card that closes and reopens
// at once (page reload, dashboard re-render) must not be refused in between,
// or go2rtc, reopening its connection at that moment, stays stuck
// ("start from CONN state") and the picture freezes until HA restarts.
func TestViewerLeaseGraceOnClose(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	l := newViewerLease()
	l.now = clk.now
	l.Renew("a", time.Minute)
	l.Renew("a", 0)
	clk.add(leaseGrace - time.Second)
	if !l.Active() {
		t.Fatal("closed view refused within the grace period")
	}
	if !l.Renew("b", time.Minute) {
		t.Fatal("another viewer is a new view")
	}
	l.Renew("b", 0)
	clk.add(leaseGrace + time.Second)
	if l.Active() {
		t.Fatal("lease still active after the grace period")
	}

	// Closing never lengthens a lease that ends sooner.
	l.Renew("c", time.Minute)
	clk.add(time.Minute - 3*time.Second)
	l.Renew("c", 0)
	clk.add(4 * time.Second)
	if l.Active() {
		t.Fatal("closing lengthened the lease")
	}
}

func TestLogLimiter(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	ll := newLogLimiter(time.Minute)
	ll.now = clk.now
	for i := 0; i < 5; i++ {
		ll.Info("k", "msg")
	}
	if ll.count["k"] != 4 {
		t.Fatalf("skipped = %d, want 4", ll.count["k"])
	}
	clk.add(time.Minute)
	ll.Info("k", "msg")
	if ll.count["k"] != 0 {
		t.Fatal("count not reset after the period")
	}
	ll.Reset("k")
	if _, ok := ll.last["k"]; ok {
		t.Fatal("Reset kept the key")
	}
}

// rtspDescribe: DESCRIBE on a path (with an optional query), as go2rtc does.
func rtspDescribe(t *testing.T, addr, pathQuery string) (*gortsplib.Client, error) {
	t.Helper()
	u, err := rbase.ParseURL("rtsp://" + addr + "/" + pathQuery)
	if err != nil {
		t.Fatal(err)
	}
	tcp := gortsplib.ProtocolTCP
	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host, Protocol: &tcp}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	desc, _, err := c.Describe(u)
	if err != nil {
		c.Close()
		return nil, err
	}
	if err := c.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		c.Close()
		return nil, err
	}
	if _, err := c.Play(nil); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func is503(err error) bool {
	var e liberrors.ErrClientBadStatusCode
	return errors.As(err, &e) && e.Code == rbase.StatusServiceUnavailable
}

// "?lease=1" readers: refused without a lease (device untouched), served with
// one, closed when it runs out. Plain readers are not affected. Everything is
// refused while the intercom is offline.
func TestRTSPViewerLease(t *testing.T) {
	old := leaseReap
	leaseReap = 50 * time.Millisecond
	defer func() { leaseReap = old }()

	m, src := newFakeMedia(synthNALs())
	m.Linger = 100 * time.Millisecond
	addr := freePort(t)
	rs, err := newRTSPServer(m, addr, "")
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	clk := &fakeClock{t: time.Unix(1000, 0)}
	lease := newViewerLease()
	lease.now = clk.now
	var online atomic.Bool
	online.Store(true)
	rs.setGuards(lease, online.Load)

	if _, err := rtspDescribe(t, addr, rtspPathTalk+"?lease=1"); err == nil || !is503(err) {
		t.Fatalf("lease reader without a lease: %v, want 503", err)
	}
	// The integration's viewing session token ("&s=") does not hide the lease.
	if _, err := rtspDescribe(t, addr, rtspPathTalk+"?lease=1&s=3"); err == nil || !is503(err) {
		t.Fatalf("lease reader with a session token, without a lease: %v, want 503", err)
	}
	if n := src.opens.Load(); n != 0 {
		t.Fatalf("refused reader opened the media (%d opens)", n)
	}

	plain, err := rtspDescribe(t, addr, rtspPathVideo)
	if err != nil {
		t.Fatalf("plain reader refused: %v", err)
	}

	lease.Renew("phone", time.Minute)
	c, err := rtspDescribe(t, addr, rtspPathTalk+"?lease=1")
	if err != nil {
		t.Fatalf("lease reader with a lease: %v", err)
	}
	closed := make(chan error, 1)
	go func() { closed <- c.Wait() }()
	select {
	case err := <-closed:
		t.Fatalf("lease reader closed while the lease runs: %v", err)
	case <-time.After(300 * time.Millisecond):
	}

	clk.add(2 * time.Minute) // nobody renewed: the lease runs out
	select {
	case <-closed: //nolint:errcheck // only the closing matters here
	case <-time.After(3 * time.Second):
		t.Fatal("lease reader not closed after the lease ended")
	}
	c.Close()

	plainDone := make(chan error, 1)
	go func() { plainDone <- plain.Wait() }()
	select {
	case err := <-plainDone:
		t.Fatalf("plain reader closed by the lease: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	plain.Close()

	online.Store(false)
	if _, err := rtspDescribe(t, addr, rtspPathVideo); err == nil || !is503(err) {
		t.Fatalf("reader while offline: %v, want 503", err)
	}
}

func TestAPIViewer(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	lease := newViewerLease()
	lease.now = clk.now
	hub := NewHub()
	a := &apiServer{cfg: &Config{}, h: NewHandler(&Config{}, hub), hub: hub, token: "tk", lease: lease}
	srv := httptest.NewServer(a.handler())
	defer srv.Close()
	post := func(body string) int {
		req, _ := http.NewRequest("POST", srv.URL+"/api/viewer", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer tk")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if c := post(`{"id":"p","seconds":90}`); c != http.StatusNoContent || !lease.Active() {
		t.Fatalf("renew: %d active=%t", c, lease.Active())
	}
	if c := post(`{"id":"p","seconds":0}`); c != http.StatusNoContent || !lease.Active() {
		t.Fatalf("end: %d active=%t, want the grace period", c, lease.Active())
	}
	clk.add(leaseGrace + time.Second)
	if lease.Active() {
		t.Fatal("lease still active after the grace period")
	}
	if c := post(`{"seconds":5}`); c != http.StatusBadRequest {
		t.Fatalf("no id: %d", c)
	}

	req, _ := http.NewRequest("GET", srv.URL+"/api/info", nil)
	req.Header.Set("Authorization", "Bearer tk")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var info map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&info)
	resp.Body.Close()
	if info["viewer_lease"] != true {
		t.Fatalf("/api/info: viewer_lease = %v", info["viewer_lease"])
	}
}

// A lease while the intercom is offline asks for a connection attempt now;
// not when online, nor when the lease ends.
func TestAPIViewerWakes(t *testing.T) {
	hub := NewHub()
	h := NewHandler(&Config{}, hub)
	wakes := 0
	a := &apiServer{cfg: &Config{}, h: h, hub: hub, token: "tk", lease: newViewerLease(),
		wake: func() bool { wakes++; return true }}
	srv := httptest.NewServer(a.handler())
	defer srv.Close()
	post := func(body string) {
		req, _ := http.NewRequest("POST", srv.URL+"/api/viewer", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer tk")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	h.SetAvailability("offline")
	post(`{"id":"p","seconds":10}`)
	post(`{"id":"p","seconds":0}`)
	if wakes != 1 {
		t.Fatalf("offline: %d wakes, want 1", wakes)
	}
	h.SetAvailability("online")
	post(`{"id":"p","seconds":60}`)
	if wakes != 1 {
		t.Fatalf("online: %d wakes, want still 1", wakes)
	}
}

func TestAPITalkEnd(t *testing.T) {
	for _, wired := range []bool{true, false} {
		hub := NewHub()
		calls := 0
		a := &apiServer{cfg: &Config{}, h: NewHandler(&Config{}, hub), hub: hub, token: "tk"}
		if wired {
			a.endCalls = func() int { calls++; return 1 }
		}
		srv := httptest.NewServer(a.handler())
		req, _ := http.NewRequest("POST", srv.URL+"/api/talk/end", nil)
		req.Header.Set("Authorization", "Bearer tk")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		want := http.StatusNoContent
		if !wired {
			want = http.StatusNotFound
		}
		if resp.StatusCode != want || calls != map[bool]int{true: 1, false: 0}[wired] {
			t.Fatalf("wired %t: HTTP %d, calls %d", wired, resp.StatusCode, calls)
		}
		req, _ = http.NewRequest("GET", srv.URL+"/api/info", nil)
		req.Header.Set("Authorization", "Bearer tk")
		resp, err = http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var info map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&info)
		resp.Body.Close()
		srv.Close()
		if info["talk_end"] != wired {
			t.Fatalf("/api/info: talk_end = %v, want %t", info["talk_end"], wired)
		}
	}
}
