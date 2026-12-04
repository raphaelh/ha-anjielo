package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// splitShortStartCodes splits NALs that still hold 3-byte start codes (as in
// ffmpeg's output) into NALs with 4-byte start codes, like the device sends.
func splitShortStartCodes(nals [][]byte) [][]byte {
	var out [][]byte
	for _, n := range nals {
		body := n[4:]
		for {
			i := bytes.Index(body, []byte{0, 0, 1})
			if i < 0 {
				out = append(out, append(append([]byte{}, sc...), body...))
				break
			}
			out = append(out, append(append([]byte{}, sc...), bytes.TrimRight(body[:i], "\x00")...))
			body = body[i+3:]
		}
	}
	return out
}

// Hold keeps the media open with no consumer left, longer than Linger.
func TestMediaHold(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	s, err := m.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	m.Hold(500 * time.Millisecond)
	m.Release(s)
	time.Sleep(300 * time.Millisecond) // past Linger (150 ms)
	if src.closes.Load() != 0 {
		t.Fatal("closed during the hold")
	}
	time.Sleep(450 * time.Millisecond)
	if src.closes.Load() != 1 {
		t.Fatalf("closes=%d after the hold, want 1", src.closes.Load())
	}
}

// Hold while already lingering: the close is pushed back.
func TestMediaHoldWhileLingering(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	s, _ := m.Acquire(context.Background())
	m.Release(s)
	m.Hold(500 * time.Millisecond)
	time.Sleep(300 * time.Millisecond)
	if src.closes.Load() != 0 {
		t.Fatal("closed during the hold")
	}
	time.Sleep(450 * time.Millisecond)
	if src.closes.Load() != 1 {
		t.Fatalf("closes=%d, want 1", src.closes.Load())
	}
}

// The degraded stream is never forwarded but its last picture is kept, until
// it is too old; an SPS alone is no picture.
func TestRecentAltPicture(t *testing.T) {
	m, _ := newFakeMedia(synthNALs())
	hd := synthNALs()
	for _, b := range hd[:3] {
		m.push(b)
	}
	if m.RecentAltPicture(time.Second) != nil {
		t.Fatal("alt picture without degraded stream")
	}
	sdSPS := append(append([]byte{}, sc...), 0x67, 0x64, 0x00, 0x1e, 0x99)
	m.push(sdSPS)
	if m.RecentAltPicture(time.Second) != nil {
		t.Fatal("an SPS alone is not a picture")
	}
	m.push(hd[1]) // PPS
	m.push(hd[2]) // IDR
	p := m.RecentAltPicture(time.Second)
	if len(p) != 3 || spsHeader(p[0]) != "6764001e" {
		t.Fatalf("alt picture = %d NALs", len(p))
	}
	// Kept across a reset (reopen).
	m.mu.Lock()
	m.resetLocked()
	m.mu.Unlock()
	if m.RecentAltPicture(time.Second) == nil {
		t.Fatal("alt picture lost on reset")
	}
	time.Sleep(60 * time.Millisecond)
	if m.RecentAltPicture(50*time.Millisecond) != nil {
		t.Fatal("stale alt picture returned")
	}
}

// AcquireFresh does not replay a GOP whose last picture is old.
func TestAcquireFreshSkipsStaleGOP(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	src.stallAfter.Store(5) // the intercom stops sending after 5 frames
	m.StallTimeout = 0
	s, err := m.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	f, err := m.AcquireFresh(context.Background(), 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.ch:
		t.Fatal("stale GOP replayed")
	case <-time.After(100 * time.Millisecond):
	}
	a, _ := m.Acquire(context.Background())
	select {
	case <-a.ch:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("Acquire without freshness should replay the GOP")
	}
	m.Release(s)
	m.Release(f)
	m.Release(a)
}

// The ring's 640x360 picture is the photo: no media open needed.
func TestDoorbellPhotoFromAltPicture(t *testing.T) {
	nals := splitShortStartCodes(testH264(t))
	m, src := newFakeMedia(synthNALs())
	m.mu.Lock()
	m.sessionSPS = []byte{0x67, 0x64, 0x00, 0x33} // the 720p session
	m.mu.Unlock()
	for _, b := range nals[:40] {
		m.push(b) // another SPS: the degraded stream
	}
	snap := NewSnapshotter(m, "ffmpeg", 10*time.Second)
	snap.DoorbellHold = 0
	snap.DoorbellRetry = time.Second // the fake source's synthetic stream is no picture
	jpeg, how, err := snap.grabDoorbell()
	if err != nil {
		t.Fatal(err)
	}
	if !isJPEG(jpeg) || how != "640x360 stream of the ring" {
		t.Fatalf("jpeg=%v how=%q", isJPEG(jpeg), how)
	}
	if src.opens.Load() != 0 {
		t.Fatalf("media opened (%d) although the picture was there", src.opens.Load())
	}
}

// While it rings, the intercom sends no picture for a while: the doorbell
// photo is tried again instead of given up after one attempt.
func TestDoorbellPhotoRetries(t *testing.T) {
	m, src := newFakeMedia(testH264(t))
	src.fps = 25
	src.phantom.Store(6) // ~1.5 s of opens without a picture
	snap := NewSnapshotter(m, "ffmpeg", 800*time.Millisecond)
	snap.DoorbellHold = 0
	snap.DoorbellRetry = 10 * time.Second
	jpeg, how, err := snap.grabDoorbell()
	if err != nil {
		t.Fatal(err)
	}
	if !isJPEG(jpeg) || how == "attempt 1" {
		t.Fatalf("jpeg=%v how=%q (want a later attempt)", isJPEG(jpeg), how)
	}
}

// After a ring the media stays open: the next ring needs no reopen.
func TestDoorbellPhotoHoldsMedia(t *testing.T) {
	m, src := newFakeMedia(testH264(t))
	src.fps = 25
	snap := NewSnapshotter(m, "ffmpeg", 5*time.Second)
	snap.DoorbellHold = time.Second
	if _, _, err := snap.grabDoorbell(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond) // past Linger, within the hold
	if _, _, err := snap.grabDoorbell(); err != nil {
		t.Fatal(err)
	}
	if src.opens.Load() != 1 {
		t.Fatalf("opens=%d, want 1 (media held open)", src.opens.Load())
	}
}

// A ring's photo notice names the ring (event_id), however late it comes; a
// photo without an event of its own (debounced) names none.
func TestPhotoNoticeNamesItsEvent(t *testing.T) {
	h, p, _ := newTestHandler()
	ids := make(chan string, 2)
	h.snapshot = func(kind, id string) {
		h.publishPhoto(kind, []byte{0xFF, 0xD8, 0xFF, 0xD9}, id)
		ids <- id
	}
	ring := base64.StdEncoding.EncodeToString([]byte(
		`{"v":"4.0","bucket":"b","cmd":"ipc_doorbell","type":"image","files":[["/x.jpeg","k"]]}`))
	h.HandleDPS(map[string]any{"212": ring}, false)
	id := <-ids
	if id == "" {
		t.Fatal("snapshot without event id")
	}
	for _, topic := range []string{"event/doorbell", "event/alert", "image/doorbell"} {
		m, ok := p.last(base + topic)
		if !ok {
			t.Fatalf("no %s", topic)
		}
		var v map[string]any
		_ = json.Unmarshal([]byte(m.payload), &v)
		if v["event_id"] != id {
			t.Errorf("%s event_id = %v, want %s", topic, v["event_id"], id)
		}
	}
	h.publishPhoto(photoDoorbell, []byte{0xFF, 0xD8, 0xFF, 0xD9}, "")
	m, _ := p.last(base + "image/doorbell")
	if strings.Contains(m.payload, "event_id") {
		t.Errorf("notice without event: %s", m.payload)
	}
}
