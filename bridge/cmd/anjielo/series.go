package main

// Photo series: after an event's first photo, a few more photos of the live
// stream, one per interval: the sharpest picture of each interval.
//
// The intercom sends a keyframe only every ~2 s, so ffmpeg decodes the whole
// stream (pictures in between included) to raw YUV; every decoded picture is
// measured (sharpness of its luma) and the best one of each interval is kept,
// then encoded to JPEG at its full size. ffmpeg is restarted when the stream
// changes (SPS header): the intercom switches to its 640x360 stream when it
// rings while the media is open, and the series goes on with that stream.

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"sync"
	"time"
)

// seriesPhoto is one photo of a series.
type seriesPhoto struct {
	jpeg  []byte
	w, h  int
	at    time.Time
	sharp float64
}

// Series takes up to n photos of the live stream, one per `every`: the
// sharpest picture of each interval. The intervals start with the first
// decoded picture. It returns once the n intervals are over or ctx is done,
// with the photos already chosen (fewer when stopped early, none when no
// picture came).
func (s *Snapshotter) Series(ctx context.Context, n int, every time.Duration) ([]seriesPhoto, error) {
	if n <= 0 {
		return nil, nil
	}
	sub, err := s.media.AcquireAll(ctx, freshPicture)
	if err != nil {
		return nil, err
	}
	defer s.media.Release(sub)

	p := newSlotPicker(n, every)
	p.onStart = s.seriesStarted
	var seg *seriesSegment
	var hdr []byte
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case <-p.full:
			break loop
		case b, ok := <-sub.ch:
			if !ok {
				break loop
			}
			if len(b) >= 8 && b[4]&0x1f == 7 && !bytes.Equal(b[4:8], hdr) {
				// A new stream (first one, or the 640x360 one): its own decoder.
				if seg != nil {
					seg.finish()
				}
				hdr = append(hdr[:0], b[4:8]...)
				if seg, err = s.startSegment(p); err != nil {
					slog.Warn("Photo series: ffmpeg not started", "err", err)
					break loop
				}
			}
			if seg != nil {
				seg.write(b)
			}
		}
	}
	if seg != nil {
		seg.finish()
	}
	return p.photos(), nil
}

// slotPicker keeps the sharpest picture of each interval.
type slotPicker struct {
	mu      sync.Mutex
	n       int
	every   time.Duration
	start   time.Time
	best    []slotPicture
	full    chan struct{} // closed once the n intervals are over
	closeMu sync.Once
	onStart func() // called when the first picture starts the intervals
}

type slotPicture struct {
	yuv   []byte
	w, h  int
	at    time.Time
	sharp float64
	ok    bool
}

func newSlotPicker(n int, every time.Duration) *slotPicker {
	return &slotPicker{n: n, every: every, best: make([]slotPicture, n), full: make(chan struct{})}
}

func (p *slotPicker) close() { p.closeMu.Do(func() { close(p.full) }) }

// offer measures a decoded picture (YUV 4:2:0, w×h) received at `at`.
func (p *slotPicker) offer(frame []byte, w, h int, at time.Time) {
	sharp := sharpness(grayThumb(frame[:w*h], w, h, w), thumbW, thumbH)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.start.IsZero() {
		p.start = at
		time.AfterFunc(time.Duration(p.n)*p.every, p.close)
		if p.onStart != nil {
			go p.onStart()
		}
	}
	i := int(at.Sub(p.start) / p.every)
	if i >= p.n {
		p.close()
		return
	}
	if b := &p.best[i]; !b.ok || sharp > b.sharp {
		*b = slotPicture{yuv: append(b.yuv[:0], frame...), w: w, h: h, at: at, sharp: sharp, ok: true}
	}
}

// photos encodes the chosen pictures, in order.
func (p *slotPicker) photos() []seriesPhoto {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []seriesPhoto
	for _, b := range p.best {
		if !b.ok {
			continue
		}
		jpeg, err := encodeYUV420(b.yuv, b.w, b.h)
		if err != nil {
			slog.Warn("Photo series: picture not encoded", "err", err)
			continue
		}
		out = append(out, seriesPhoto{jpeg: jpeg, w: b.w, h: b.h, at: b.at, sharp: b.sharp})
	}
	return out
}

// seriesSegment is one ffmpeg decoding one stream (from its SPS) to raw YUV.
type seriesSegment struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	dead   bool
	done   chan struct{} // reader finished (ffmpeg's output closed)
	stderr bytes.Buffer
}

func (s *Snapshotter) startSegment(p *slotPicker) (*seriesSegment, error) {
	cmd := exec.Command(s.ffmpeg, "-hide_banner", "-loglevel", "error",
		"-probesize", "32", "-analyzeduration", "0",
		"-f", "h264", "-i", "pipe:0",
		"-pix_fmt", "yuvj420p", "-strict", "-1", "-f", "yuv4mpegpipe", "pipe:1")
	seg := &seriesSegment{cmd: cmd, done: make(chan struct{})}
	cmd.Stderr = &seg.stderr
	var err error
	if seg.stdin, err = cmd.StdinPipe(); err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		defer close(seg.done)
		y, err := newY4MReader(bufio.NewReaderSize(out, 1<<20))
		if err != nil {
			return // no picture decoded (ffmpeg stopped first)
		}
		for {
			f, err := y.next()
			if err != nil {
				return
			}
			p.offer(f, y.w, y.h, time.Now())
		}
	}()
	return seg, nil
}

func (seg *seriesSegment) write(b []byte) {
	if seg.dead {
		return
	}
	if _, err := seg.stdin.Write(b); err != nil {
		seg.dead = true // ffmpeg stopped: the rest of this stream is dropped
	}
}

// finish closes ffmpeg's input, lets it output its last pictures (at most
// a moment), then stops it.
func (seg *seriesSegment) finish() {
	_ = seg.stdin.Close()
	select {
	case <-seg.done:
	case <-time.After(2 * time.Second):
		_ = seg.cmd.Process.Kill()
		<-seg.done
	}
	if err := seg.cmd.Wait(); err != nil && seg.stderr.Len() > 0 {
		slog.Debug("Photo series: ffmpeg", "err", err, "stderr", seg.stderr.String())
	}
}

// seriesRun is the series in progress (one at a time: the series of
// different events would decode the same pictures).
type seriesRun struct {
	kind, eventID string
	cancel        context.CancelFunc
}

// seriesPriority: a ring matters most, then who is let in, then a detection
// (an alert is the device's other report of the same detection).
func seriesPriority(kind string) int {
	switch kind {
	case photoDoorbell:
		return 4
	case photoGate, photoLock:
		return 3
	case photoMotion:
		return 2
	}
	return 1
}

// seriesMayStart says whether an event of kind starts its series while one
// of kind running ("" = none) is in progress: a new event of the same kind
// takes over, so does one of higher priority; any other keeps its first photo
// only, the running series already covers the same pictures.
func seriesMayStart(running, kind string) bool {
	return running == "" || running == kind || seriesPriority(kind) > seriesPriority(running)
}

// runSeries takes and publishes an event's series after its first photo. A
// series it takes over stops and publishes the photos it already has.
func (s *Snapshotter) runSeries(h *Handler, kind, eventID string) {
	if s.SeriesCount <= 0 {
		return
	}
	s.seriesMu.Lock()
	prev := s.running
	if prev != nil && !seriesMayStart(prev.kind, kind) {
		s.seriesMu.Unlock()
		slog.Info("Photo series " + kind + " not started: the " + prev.kind + " series is in progress")
		return
	}
	// Intervals start with the first picture; a ring may first get none for
	// a while (DoorbellHold keeps the media open that long).
	wait := time.Duration(s.SeriesCount)*s.SeriesEvery + 5*time.Second
	if kind == photoDoorbell && s.DoorbellHold > wait {
		wait = s.DoorbellHold
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	run := &seriesRun{kind: kind, eventID: eventID, cancel: cancel}
	s.running = run
	s.seriesMu.Unlock()
	if prev != nil {
		prev.cancel()
	}

	started := time.Now()
	photos, err := s.Series(ctx, s.SeriesCount, s.SeriesEvery)
	s.seriesMu.Lock()
	if s.running == run {
		s.running = nil
	}
	s.seriesMu.Unlock()
	if err != nil {
		slog.Warn("Photo series "+kind+" unavailable", "err", err)
		return
	}
	h.publishSeries(kind, eventID, photos)
	sharp := make([]int, len(photos))
	for i, p := range photos {
		sharp[i] = int(p.sharp)
	}
	slog.Info(fmt.Sprintf("Photo series %s published (%d/%d photos, %s)", kind, len(photos), s.SeriesCount,
		time.Since(started).Round(time.Millisecond)), "sharpness", sharp)
}
