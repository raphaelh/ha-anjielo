package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image/jpeg"
	"strings"
	"sync"
	"testing"
	"time"
)

// A photo subscriber also gets the degraded stream (never sent to viewers):
// from its SPS, then everything that follows.
func TestAcquireAllGetsDegradedStream(t *testing.T) {
	m, _ := newFakeMedia(synthNALs())
	m.mu.Lock()
	m.state = mediaOpen // no source: NALs are pushed by hand
	m.mu.Unlock()
	viewer, err := m.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	photo, err := m.AcquireAll(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	hd := synthNALs()
	for _, b := range hd[:3] {
		m.push(b)
	}
	sdSPS := append(append([]byte{}, sc...), 0x67, 0x64, 0x00, 0x1e, 0x99)
	m.push(sdSPS)
	m.push(hd[1]) // PPS
	m.push(hd[2]) // IDR

	drain := func(s *subscriber) [][]byte {
		var got [][]byte
		for {
			select {
			case b := <-s.ch:
				got = append(got, b)
			default:
				return got
			}
		}
	}
	if v := drain(viewer); len(v) != 3 {
		t.Fatalf("viewer got %d NALs, want the 3 of the HD stream only", len(v))
	}
	p := drain(photo)
	if len(p) != 6 || !bytes.Equal(p[3], sdSPS) {
		t.Fatalf("photo subscriber got %d NALs, want HD then degraded (6)", len(p))
	}
	// A photo subscriber arriving while the stream is degraded starts on the
	// degraded stream's cached picture.
	late, _ := m.AcquireAll(context.Background(), 0)
	if l := drain(late); len(l) != 3 || !bytes.Equal(l[0], sdSPS) {
		t.Fatalf("late photo subscriber got %d NALs, want the degraded picture (3)", len(l))
	}
}

func decodeSize(t *testing.T, b []byte) (int, int) {
	t.Helper()
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Width, cfg.Height
}

// A series: one photo per interval, full size, all from one media session.
func TestPhotoSeries(t *testing.T) {
	m, src := newFakeMedia(testH264(t))
	src.fps = 25
	snap := NewSnapshotter(m, "ffmpeg", 10*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	started := time.Now()
	photos, err := snap.Series(ctx, 3, 400*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(photos) != 3 {
		t.Fatalf("%d photos, want 3", len(photos))
	}
	if d := time.Since(started); d > 5*time.Second {
		t.Fatalf("series took %v", d)
	}
	for i, p := range photos {
		if w, h := decodeSize(t, p.jpeg); w != 640 || h != 360 || p.w != w || p.h != h {
			t.Fatalf("photo %d: %dx%d (announced %dx%d), want 640x360", i, w, h, p.w, p.h)
		}
		if i > 0 && bytes.Equal(p.jpeg, photos[i-1].jpeg) {
			t.Fatalf("photos %d and %d are the same picture", i-1, i)
		}
		if i > 0 && !p.at.After(photos[i-1].at) {
			t.Fatalf("photo %d not later than photo %d", i, i-1)
		}
	}
	if src.opens.Load() != 1 {
		t.Fatalf("opens=%d, want 1", src.opens.Load())
	}
}

// Stopped early (next event), a series returns the photos it already has.
func TestPhotoSeriesStoppedEarly(t *testing.T) {
	m, src := newFakeMedia(testH264(t))
	src.fps = 25
	snap := NewSnapshotter(m, "ffmpeg", 10*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	photos, err := snap.Series(ctx, 10, 400*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(photos) == 0 || len(photos) >= 10 {
		t.Fatalf("%d photos, want some but not all 10", len(photos))
	}
}

// When the intercom switches to its 640x360 stream (it rings while the media
// is open), the series goes on with that stream, at its own size.
func TestPhotoSeriesFromDegradedStream(t *testing.T) {
	nals := testH264(t)
	hdSPS := append(append([]byte{}, sc...), 0x67, 0x64, 0x00, 0x33, 0xAA) // the session's 720p SPS
	m, src := newFakeMedia(append([][]byte{hdSPS}, nals...))
	src.fps = 25
	snap := NewSnapshotter(m, "ffmpeg", 10*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	photos, err := snap.Series(ctx, 2, 400*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(photos) != 2 {
		t.Fatalf("%d photos, want 2", len(photos))
	}
	for i, p := range photos {
		if w, h := decodeSize(t, p.jpeg); w != 640 || h != 360 {
			t.Fatalf("photo %d: %dx%d, want 640x360", i, w, h)
		}
	}
}

// With no picture at all, a series ends empty when its context ends.
func TestPhotoSeriesNoPicture(t *testing.T) {
	m, src := newFakeMedia(testH264(t))
	src.phantom.Store(100)
	snap := NewSnapshotter(m, "ffmpeg", 10*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	photos, _ := snap.Series(ctx, 3, 200*time.Millisecond)
	if len(photos) != 0 {
		t.Fatalf("%d photos without any picture", len(photos))
	}
}

// Series are kept per event (the last 3 of each kind): a series replaced
// before Home Assistant downloaded it stays readable.
func TestSeriesStoreByEvent(t *testing.T) {
	s := newPhotoStore()
	for i, id := range []string{"e1", "e2", "e3", "e4"} {
		s.putSeries(photoMotion, id, []photo{{jpeg: []byte{byte(i)}}, {jpeg: []byte{byte(10 + i)}}})
	}
	if _, ok := s.seriesPhoto(photoMotion, "e1", 1); ok {
		t.Fatal("4th oldest series still kept")
	}
	if p, ok := s.seriesPhoto(photoMotion, "e2", 2); !ok || p.jpeg[0] != 11 {
		t.Fatalf("e2 #2 = %v %v", p.jpeg, ok)
	}
	for _, idx := range []int{0, 3} {
		if _, ok := s.seriesPhoto(photoMotion, "e4", idx); ok {
			t.Fatalf("index %d found", idx)
		}
	}
	if _, ok := s.seriesPhoto(photoDoorbell, "e4", 1); ok {
		t.Fatal("series found under another kind")
	}
}

func TestImageAPIIndex(t *testing.T) {
	h, srv, _ := newTestAPI(t)
	first := []byte{0xff, 0xd8, 1, 0xff, 0xd9}
	h.publishPhoto(photoMotion, first, "e1")
	h.photos.putSeries(photoMotion, "e1", []photo{{jpeg: []byte{0xff, 0xd8, 2, 0xff, 0xd9}}})
	if code, b := apiGet(t, srv.URL+"/api/image/motion?event=e1&index=1", "tok"); code != 200 || b[2] != 2 {
		t.Fatalf("series photo: %d %x", code, b)
	}
	for _, q := range []string{"?event=e1&index=2", "?event=nope&index=1", "?event=e1&index=x", "?event=e1"} {
		if code, _ := apiGet(t, srv.URL+"/api/image/motion"+q, "tok"); code != 404 {
			t.Errorf("%s: %d, want 404", q, code)
		}
	}
	if code, b := apiGet(t, srv.URL+"/api/image/motion", "tok"); code != 200 || b[2] != 1 {
		t.Fatalf("first photo: %d %x", code, b)
	}
}

// lockedPub: fakePub for publishers running in several goroutines.
type lockedPub struct {
	mu sync.Mutex
	p  *fakePub
}

func (l *lockedPub) Publish(topic string, payload any, retain bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.p.Publish(topic, payload, retain)
}

func (l *lockedPub) notices(topic string) []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for _, m := range l.p.msgs {
		if m.topic == topic {
			var v map[string]any
			_ = json.Unmarshal([]byte(m.payload), &v)
			out = append(out, v)
		}
	}
	return out
}

func newSeriesHandler(t *testing.T, n int, every time.Duration) (*Handler, *lockedPub, *Snapshotter) {
	t.Helper()
	h, p, _ := newTestHandler()
	lp := &lockedPub{p: p}
	h.pub = lp
	h.now = time.Now
	m, src := newFakeMedia(testH264(t))
	src.fps = 25
	snap := NewSnapshotter(m, "ffmpeg", 10*time.Second)
	snap.SeriesCount, snap.SeriesEvery = n, every
	h.snapshot = snap.publishTo(h)
	return h, lp, snap
}

// The first photo is announced first (image/<kind>, as before), then each
// photo of the series on photos/<kind>, with the same event and its index.
func TestSeriesAfterFirstPhoto(t *testing.T) {
	h, p, _ := newSeriesHandler(t, 2, 300*time.Millisecond)
	h.snapshot(photoMotion, "e1")
	p.mu.Lock()
	order := []string{}
	for _, m := range p.p.msgs {
		order = append(order, m.topic)
	}
	p.mu.Unlock()
	if strings.Join(order, ",") != "image/motion,photos/motion,photos/motion" {
		t.Fatalf("published %v", order)
	}
	for i, n := range p.notices("photos/motion") {
		if n["event_id"] != "e1" || n["index"] != float64(i+1) || n["width"] != 640.0 || n["height"] != 360.0 {
			t.Errorf("notice %d = %v", i, n)
		}
		ph, ok := h.photos.seriesPhoto(photoMotion, "e1", i+1)
		if !ok || n["size"] != float64(len(ph.jpeg)) {
			t.Errorf("photo %d: stored=%v size %v vs %d", i+1, ok, n["size"], len(ph.jpeg))
		}
	}
	if m, _ := p.p.last("photos/motion"); m.retain {
		t.Error("series notices must not be retained")
	}
}

// Series of 0: only the first photo.
func TestSeriesDisabled(t *testing.T) {
	h, p, _ := newSeriesHandler(t, 0, 300*time.Millisecond)
	h.snapshot(photoMotion, "e1")
	if n := p.notices("photos/motion"); len(n) != 0 || len(p.notices("image/motion")) != 1 {
		t.Fatalf("series notices %d", len(n))
	}
}

// Which event may start a series while another one runs.
func TestSeriesPriority(t *testing.T) {
	for _, c := range []struct {
		running, kind string
		start         bool
	}{
		{"", photoAlert, true},
		{photoMotion, photoMotion, true},    // same kind: the new event takes over
		{photoMotion, photoDoorbell, true},  // higher priority
		{photoMotion, photoGate, true},      // higher priority
		{photoDoorbell, photoMotion, false}, // lower
		{photoMotion, photoAlert, false},    // lower: same pictures
		{photoGate, photoLock, false},       // same priority, other kind
		{photoAlert, photoAlert, true},      // same kind
		{photoAlert, photoMotion, true},     // higher
	} {
		if got := seriesMayStart(c.running, c.kind); got != c.start {
			t.Errorf("running %q, new %q: start=%v, want %v", c.running, c.kind, got, c.start)
		}
	}
}

// A new event of the same kind stops the running series, which publishes
// what it has under its own event; the new series runs in full.
func TestSeriesCancelledByNextEvent(t *testing.T) {
	h, p, snap := newSeriesHandler(t, 5, 400*time.Millisecond)
	// The second event comes 1.5 intervals after e1's series really started
	// (its first decoded picture), not after a fixed delay from the event: on
	// a loaded machine (CI, -race) ffmpeg may start late.
	started := make(chan struct{})
	var once sync.Once
	snap.seriesStarted = func() { once.Do(func() { close(started) }) }
	done := make(chan struct{})
	go func() { h.snapshot(photoMotion, "e1"); close(done) }()
	select {
	case <-started:
	case <-time.After(15 * time.Second):
		t.Fatal("e1's series never started")
	}
	time.Sleep(600 * time.Millisecond)
	h.snapshot(photoMotion, "e2")
	<-done
	var e1, e2 int
	for _, n := range p.notices("photos/motion") {
		switch n["event_id"] {
		case "e1":
			e1++
		case "e2":
			e2++
		}
	}
	if e1 == 0 || e1 >= 5 || e2 != 5 {
		t.Fatalf("e1 %d photos (want 1-4), e2 %d (want 5)", e1, e2)
	}
}

// An event of lower priority keeps its first photo but starts no series.
func TestSeriesNotStartedByLowerPriority(t *testing.T) {
	h, p, _ := newSeriesHandler(t, 3, 400*time.Millisecond)
	done := make(chan struct{})
	go func() { h.snapshot(photoMotion, "e1"); close(done) }()
	time.Sleep(600 * time.Millisecond)
	h.snapshot(photoAlert, "a1")
	<-done
	if len(p.notices("image/alert")) != 1 || len(p.notices("photos/alert")) != 0 {
		t.Fatalf("alert: %d first photos, %d series photos", len(p.notices("image/alert")), len(p.notices("photos/alert")))
	}
	if n := len(p.notices("photos/motion")); n != 3 {
		t.Fatalf("motion series %d photos, want 3 (not stopped)", n)
	}
}
