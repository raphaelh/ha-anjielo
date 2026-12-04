package main

// Snapshot-on-event: the image in the event DP is a cloud reference, so a
// frame is grabbed from the LOCAL stream instead, directly on the single
// session: Acquire → H.264 from the last SPS → ffmpeg → 1 JPEG → Release (the
// media closes after Linger if nobody else is watching). After this first
// photo, a series of SeriesCount more (the sharpest picture of each second)
// is taken by series.go and announced on photos/<kind>.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"sync"
	"time"
)

type Snapshotter struct {
	media   *Media
	ffmpeg  string
	Timeout time.Duration // one attempt
	// Doorbell photos. While it rings, the intercom often sends no picture to
	// a media session opened then (~30-40 s of "phantom" opens have been
	// seen), and switches an open session to its 640x360 stream.
	DoorbellHold  time.Duration // media kept open after a ring: the next rings need no reopen
	DoorbellRetry time.Duration // attempts go on until then (the ring is over)
	AltMaxAge     time.Duration // a 640x360 picture at most this old is the ring's photo
	// Photo series (series.go): after the first photo, SeriesCount more,
	// one per SeriesEvery. 0 = first photo only.
	SeriesCount int
	SeriesEvery time.Duration
	// seriesStarted, for tests: called (in its own goroutine) when a series
	// gets its first decoded picture, which is when its intervals start.
	seriesStarted func()

	seriesMu sync.Mutex
	running  *seriesRun // the series in progress, if any
}

// freshPicture: a photo only starts from the cached GOP if its last picture
// is at most this old (see Media.AcquireFresh).
const freshPicture = 3 * time.Second

// doorbellRetryPause: pause between two doorbell photo attempts.
const doorbellRetryPause = 2 * time.Second

func NewSnapshotter(m *Media, ffmpeg string, timeout time.Duration) *Snapshotter {
	return &Snapshotter{media: m, ffmpeg: ffmpeg, Timeout: timeout,
		DoorbellHold: 60 * time.Second, DoorbellRetry: 60 * time.Second, AltMaxAge: 15 * time.Second,
		SeriesCount: 5, SeriesEvery: time.Second}
}

// Grab returns a JPEG image from the local stream.
//
// ffmpeg only gets the first complete picture (SPS, PPS and the IDR slices),
// then its input is closed: reading a raw H.264 pipe, it would otherwise
// analyse ~3 s of stream before writing anything. ffmpeg is started while the
// media opens, so its own start-up costs nothing.
//
// The GOP cache starts at the last SPS: when the media was already open, the
// picture is that keyframe, at most one GOP old.
func (s *Snapshotter) Grab(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, s.ffmpeg, "-hide_banner", "-loglevel", "error",
		"-probesize", "32", "-analyzeduration", "0",
		"-f", "h264", "-i", "pipe:0", "-frames:v", "1", "-q:v", "3", "-f", "image2", "-c:v", "mjpeg", "pipe:1")
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("ffmpeg: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	sub, err := s.media.AcquireFresh(ctx, freshPicture)
	if err != nil {
		_ = stdin.Close()
		<-done //nolint:errcheck // ffmpeg stopped through stdin: its exit status says nothing
		return nil, err
	}
	defer s.media.Release(sub)

	var pic keyPicture
	feeding := true
	for feeding {
		select {
		case err := <-done:
			return result(out.Bytes(), err, stderr.String())
		case b, ok := <-sub.ch:
			if !ok {
				feeding = false
				break
			}
			write, complete := pic.add(b)
			if write {
				if _, err := stdin.Write(b); err != nil {
					feeding = false // ffmpeg is done (1 image) and closed its input
				}
			}
			if complete {
				feeding = false
			}
		case <-ctx.Done():
			feeding = false
		}
	}
	_ = stdin.Close()
	select {
	case err := <-done:
		return result(out.Bytes(), err, stderr.String())
	case <-ctx.Done():
		return nil, fmt.Errorf("snapshot: %w", ctx.Err())
	}
}

// keyPicture collects the NALs of the first keyframe of an Annex-B stream
// (one NAL per call, 4-byte start code included).
type keyPicture struct{ idr bool }

// add reports whether the NAL belongs to the keyframe (write) and whether the
// keyframe is complete (this NAL starts the next picture and is not written).
func (k *keyPicture) add(nal []byte) (write, complete bool) {
	if len(nal) < 5 {
		return false, false
	}
	t := nal[4] & 0x1f
	if !k.idr {
		if t == 5 {
			k.idr = true
		}
		return true, false // SPS, PPS, SEI… before the keyframe
	}
	switch {
	case t == 5 || t == 1: // slice: a new picture if first_mb_in_slice == 0
		if len(nal) > 5 && nal[5]&0x80 != 0 {
			return false, true
		}
		return true, false
	case t >= 6 && t <= 9: // SEI, SPS, PPS, AUD: start of the next access unit
		return false, true
	}
	return true, false
}

func result(jpeg []byte, err error, stderr string) ([]byte, error) {
	if isJPEG(jpeg) {
		return jpeg, nil
	}
	if err == nil {
		err = errors.New("no image")
	}
	return nil, fmt.Errorf("ffmpeg: %w %s", err, stderr)
}

// encode returns a JPEG of the first keyframe of nals (Annex-B, from an SPS).
func (s *Snapshotter) encode(ctx context.Context, nals [][]byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.ffmpeg, "-hide_banner", "-loglevel", "error",
		"-probesize", "32", "-analyzeduration", "0",
		"-f", "h264", "-i", "pipe:0", "-frames:v", "1", "-q:v", "3", "-f", "image2", "-c:v", "mjpeg", "pipe:1")
	var in bytes.Buffer
	var pic keyPicture
	for _, b := range nals {
		write, complete := pic.add(b)
		if write {
			in.Write(b)
		}
		if complete {
			break
		}
	}
	var out, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = &in, &out, &stderr
	err := cmd.Run() // before out.Bytes(): arguments are evaluated in order
	return result(out.Bytes(), err, stderr.String())
}

// grabDoorbell takes the photo of a ring: the 640x360 picture the intercom
// sent when it started ringing, if any, else a picture of the live stream,
// tried again until DoorbellRetry. The media stays open DoorbellHold.
func (s *Snapshotter) grabDoorbell() ([]byte, string, error) {
	s.media.Hold(s.DoorbellHold)
	if nals := s.media.RecentAltPicture(s.AltMaxAge); nals != nil {
		jpeg, err := s.encode(context.Background(), nals)
		if err == nil {
			return jpeg, "640x360 stream of the ring", nil
		}
		slog.Warn("Snapshot doorbell: 640x360 picture not decoded", "err", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.DoorbellRetry)
	defer cancel()
	for attempt := 1; ; attempt++ {
		jpeg, err := s.Grab(ctx)
		if err == nil {
			return jpeg, fmt.Sprintf("attempt %d", attempt), nil
		}
		dl, _ := ctx.Deadline()
		if ctx.Err() != nil || time.Until(dl) < doorbellRetryPause {
			return nil, "", fmt.Errorf("%d attempt(s): %w", attempt, err)
		}
		slog.Info("Snapshot doorbell: trying again (the intercom may still be ringing)", "attempt", attempt, "err", err)
		select {
		case <-ctx.Done():
			return nil, "", fmt.Errorf("%d attempt(s): %w", attempt, err)
		case <-time.After(doorbellRetryPause):
		}
	}
}

// publishTo returns the Handler.snapshot hook: it grabs a frame and publishes
// it as the photo of that kind.
func (s *Snapshotter) publishTo(h *Handler) func(kind, eventID string) {
	return func(kind, eventID string) {
		started := time.Now()
		var jpeg []byte
		var how string
		var err error
		if kind == photoDoorbell {
			jpeg, how, err = s.grabDoorbell()
		} else {
			jpeg, err = s.Grab(context.Background())
		}
		if err != nil {
			slog.Warn("Snapshot "+kind+" unavailable", "err", err)
			return
		}
		h.publishPhoto(kind, jpeg, eventID)
		if how != "" {
			how = ", " + how
		}
		slog.Info(fmt.Sprintf("Snapshot %s published (%d B, %s%s)", kind, len(jpeg), time.Since(started).Round(time.Millisecond), how))
		s.runSeries(h, kind, eventID)
	}
}
