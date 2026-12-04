package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tuyalan "github.com/luukvisser/tuya-lan"
)

// fakeSource plays Annex-B NALs (from a .h264 file or synthetic) while media
// is open. phantom = number of opens that yield no frame at all.
type fakeSource struct {
	m       *Media
	nals    [][]byte
	fps     int
	audio   bool // pushes A-law audio (sine), only after start-talk, like the device
	phantom atomic.Int32
	offline atomic.Bool // no intercom session: OpenMedia fails like Device's
	talkOn  atomic.Int32
	talkOff atomic.Int32
	talking atomic.Bool
	log     []string      // call order (talk/close)
	txBlock chan struct{} // SendAudio waits on it (slow device), nil = no wait
	// limit: like the device, with talk active, after limit "frames" the
	// session sends an SPS with another resolution and then nothing. 0 = never.
	limit  int
	opens  atomic.Int32
	closes atomic.Int32
	mu     sync.Mutex
	stop   chan struct{}
	// speaker: uplink A-law received (talk), in order.
	speaker []byte
	// stallAfter: like the intercom once did, send this many
	// frames after each OpenMedia, then nothing (0 = never). ResetSession
	// (a reconnection of the whole session) cures it.
	stallAfter atomic.Int32
	resets     atomic.Int32
	// talkSilentAfter: like the intercom once did, stop the video this
	// many frames after start-talk (0 = never); the next session is fine.
	talkSilentAfter atomic.Int32
	talkNoMedia     atomic.Int32 // talk commands sent with no media session
}

func (f *fakeSource) ResetSession(string) {
	f.resets.Add(1)
	f.stallAfter.Store(0)
	go f.m.ended("intercom session lost") // as Device.OnSessionEnd
}

func (f *fakeSource) OpenMedia(ctx context.Context) error {
	f.opens.Add(1)
	if f.offline.Load() {
		return errNoSession
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stop = make(chan struct{})
	if f.phantom.Load() > 0 {
		f.phantom.Add(-1)
		return nil // login OK, but no frame
	}
	stop := f.stop
	if f.audio {
		go func() {
			// Priming frame (zeros) then, after start-talk, 640 B of A-law every 80 ms.
			f.m.OnAudio(&tuyalan.AudioFrame{Codec: audioCodecALaw, SampleRate: 8000, Channels: 1, Samples: make([]byte, 640)})
			t := time.NewTicker(80 * time.Millisecond)
			defer t.Stop()
			ph := 0.0
			for {
				select {
				case <-stop:
					return
				case <-t.C:
					if !f.talking.Load() {
						continue
					}
					alaw := make([]byte, 640)
					for i := range alaw {
						alaw[i] = linearToALaw(int16(6000 * math.Sin(ph)))
						ph += 2 * math.Pi * 440 / 8000
					}
					f.m.OnAudio(&tuyalan.AudioFrame{Codec: audioCodecALaw, SampleRate: 8000, Channels: 1, Samples: alaw})
				}
			}
		}()
	}
	go func() {
		t := time.NewTicker(time.Second / time.Duration(f.fps))
		defer t.Stop()
		sent := 0
		frames := int32(0)
		talkFrames := int32(0)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-t.C:
				frames++
				if n := f.stallAfter.Load(); n > 0 && frames > n {
					continue // the intercom went silent
				}
				if f.talking.Load() {
					talkFrames++
					if n := f.talkSilentAfter.Load(); n > 0 && talkFrames > n {
						continue // silent since start-talk
					}
				}
				if f.limit > 0 && f.talking.Load() {
					sent++
					if sent == f.limit {
						f.m.push(append(append([]byte{}, sc...), 0x67, 0x64, 0x00, 0x1e, 0x99)) // SPS 640x360
						continue
					}
					if sent > f.limit {
						continue // nothing more
					}
				}
				// One "frame" = all NALs up to and including the next slice.
				for {
					b := f.nals[i%len(f.nals)]
					f.m.push(b)
					if t := b[4] & 0x1f; t == 1 || t == 5 {
						break
					}
					i++
				}
			}
		}
	}()
	return nil
}

func (f *fakeSource) Talk(on bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stop == nil {
		f.talkNoMedia.Add(1) // like tuyalan: "no media session"
		return errors.New("no media session")
	}
	if on {
		f.talkOn.Add(1)
		f.log = append(f.log, "talk-on")
	} else {
		f.talkOff.Add(1)
		f.log = append(f.log, "talk-off")
	}
	f.talking.Store(on)
	return nil
}

// SendAudio: like tuya-lan, refused while the device sends no audio of its
// own (no header to mirror), i.e. before start-talk or with no media.
func (f *fakeSource) SendAudio(alaw []byte) error {
	if f.txBlock != nil {
		<-f.txBlock // a device that acknowledges slowly (KCP write waits)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stop == nil || !f.talking.Load() {
		return tuyalan.ErrNoAudioTemplate
	}
	f.speaker = append(f.speaker, alaw...)
	return nil
}

func (f *fakeSource) heard() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.speaker)
}

func (f *fakeSource) CloseMedia() error {
	f.closes.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, "close")
	if f.stop != nil {
		close(f.stop)
		f.stop = nil
	}
	return nil
}

var sc = []byte{0, 0, 0, 1}

// Synthetic GOP: SPS, PPS, IDR, 4 × P.
func synthNALs() [][]byte {
	n := func(t byte) []byte { return append(append([]byte{}, sc...), t, 0xAA, 0xBB) }
	sps := append(append([]byte{}, sc...), 0x67, 0x64, 0x00, 0x33, 0xAA) // High@5.1, like the device's 720p stream
	return [][]byte{sps, n(0x68), n(0x65), n(0x41), n(0x41), n(0x41), n(0x41)}
}

func newFakeMedia(nals [][]byte) (*Media, *fakeSource) {
	src := &fakeSource{nals: nals, fps: 50}
	m := NewMedia(src)
	src.m = m
	m.Linger = 150 * time.Millisecond
	m.FirstFrameTimeout = 200 * time.Millisecond
	m.RetryPause = 50 * time.Millisecond
	m.OpenDeadline = 3 * time.Second
	return m, src
}

func TestMediaOnDemandAndLinger(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	ctx := context.Background()
	s1, err := m.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The first NAL a consumer receives is an SPS (decodable start).
	first := <-s1.ch
	if first[4]&0x1f != 7 {
		t.Fatalf("first NAL type %d, want SPS", first[4]&0x1f)
	}
	s2, _ := m.Acquire(ctx) // second consumer: no second OpenMedia, GOP replay
	if src.opens.Load() != 1 {
		t.Fatalf("opens=%d", src.opens.Load())
	}
	if b := <-s2.ch; b[4]&0x1f != 7 {
		t.Fatalf("GOP replay does not start with an SPS")
	}
	m.Release(s1)
	m.Release(s2)
	if src.closes.Load() != 0 {
		t.Fatal("CloseMedia before Linger")
	}
	// Coming back before Linger: no close.
	s3, _ := m.Acquire(ctx)
	time.Sleep(250 * time.Millisecond)
	if src.closes.Load() != 0 || src.opens.Load() != 1 {
		t.Fatalf("re-acquire during linger: opens=%d closes=%d", src.opens.Load(), src.closes.Load())
	}
	m.Release(s3)
	time.Sleep(300 * time.Millisecond)
	if src.closes.Load() != 1 {
		t.Fatalf("closes=%d after Linger, want 1", src.closes.Load())
	}
	if st := m.Status()["state"]; st != "closed" {
		t.Fatalf("state=%v", st)
	}
	// Reopen.
	s4, err := m.Acquire(ctx)
	if err != nil || src.opens.Load() != 2 {
		t.Fatalf("reopen: err=%v opens=%d", err, src.opens.Load())
	}
	m.Release(s4)
}

func TestMediaPhantomSessionRetry(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	src.phantom.Store(2) // 2 silent opens (phantom session), then OK
	s, err := m.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Release(s)
	if src.opens.Load() != 3 || src.closes.Load() != 2 {
		t.Fatalf("opens=%d closes=%d, want 3/2 (disconnect before each retry)", src.opens.Load(), src.closes.Load())
	}
}

// Intercom offline (its Wi-Fi down): one OpenMedia, an
// error at once, no retry for RetryPause (the reader would leave meanwhile
// and come back, in a loop).
func TestMediaOpenOfflineNoRetry(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	m.RetryPause = 5 * time.Second
	src.offline.Store(true)
	start := time.Now()
	_, err := m.Acquire(context.Background())
	if !errors.Is(err, errNoSession) {
		t.Fatalf("err = %v, want errNoSession", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("took %v: it waited for a retry", d)
	}
	if n := src.opens.Load(); n != 1 {
		t.Fatalf("opens = %d, want 1", n)
	}
	src.offline.Store(false) // back: the next consumer is served
	s, err := m.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	m.Release(s)
}

func TestMediaEndedClosesSubscribers(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	s, _ := m.Acquire(context.Background())
	m.ended("test")
	_ = src.CloseMedia()
	for range s.ch { // must terminate (channel closed)
	}
	m.Release(s) // no effect, no panic
	if m.Status()["consumers"] != 0 {
		t.Fatal("refs not reset to zero")
	}
}

func TestMediaConcurrentAcquireSingleOpen(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	var wg sync.WaitGroup
	subs := make(chan *subscriber, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := m.Acquire(context.Background())
			if err == nil {
				subs <- s
			}
		}()
	}
	wg.Wait()
	close(subs)
	n := 0
	for s := range subs {
		n++
		m.Release(s)
	}
	if n != 8 || src.opens.Load() != 1 {
		t.Fatalf("subs=%d opens=%d", n, src.opens.Load())
	}
}

// ---- integration: real H.264 (ffmpeg) → HTTP server → snapshot / go2rtc

func splitAnnexB(data []byte) [][]byte {
	var out [][]byte
	idx := func(b []byte) int { return bytes.Index(b, sc) }
	start := idx(data)
	for start >= 0 {
		next := idx(data[start+4:])
		if next < 0 {
			out = append(out, data[start:])
			break
		}
		nal := data[start : start+4+next]
		// ffmpeg sometimes emits 3-byte start codes: normalize to 4.
		nal = bytes.TrimSuffix(nal, []byte{0})
		out = append(out, nal)
		start = start + 4 + next
	}
	return out
}

func testH264(t *testing.T) [][]byte {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not found")
	}
	path := filepath.Join(t.TempDir(), "test.h264")
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-f", "lavfi",
		"-i", "testsrc=size=640x360:rate=25", "-t", "4", "-c:v", "libx264", "-g", "25", "-bf", "0",
		"-x264-params", "repeat-headers=1", "-f", "h264", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg libx264 unavailable: %v %s", err, out)
	}
	data, _ := os.ReadFile(path)
	nals := splitAnnexB(data)
	var keep [][]byte
	for _, n := range nals {
		if len(n) > 4 && n[4]&0x1f != 6 { // drop SEI
			keep = append(keep, n)
		}
	}
	return keep
}

func TestSnapshotRealH264(t *testing.T) {
	m, src := newFakeMedia(testH264(t))
	src.fps = 25
	snap := NewSnapshotter(m, "ffmpeg", 10*time.Second)
	jpeg, err := snap.Grab(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !isJPEG(jpeg) || len(jpeg) < 1000 {
		t.Fatalf("not a JPEG (%d B)", len(jpeg))
	}
	time.Sleep(300 * time.Millisecond)
	if src.closes.Load() != 1 {
		t.Fatalf("media not closed after snapshot (closes=%d)", src.closes.Load())
	}
}

func freePort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// GO2RTC=/path/to/go2rtc go test -run Go2rtc ./cmd/anjielo -v
func TestGo2rtcHTTPSource(t *testing.T) {
	bin := os.Getenv("GO2RTC")
	if bin == "" {
		t.Skip("GO2RTC not set")
	}
	m, src := newFakeMedia(testH264(t))
	src.fps = 25
	src.audio = true
	m.Linger = time.Second
	addr := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startStreamServer(ctx, addr, m, NewSnapshotter(m, "ffmpeg", 10*time.Second))

	api, rtsp := freePort(t), freePort(t)
	dir := t.TempDir()
	conf := "streams:\n  anjielo_local:\n    - http://" + addr + "/stream.h264\n    - http://" + addr + "/audio.wav\napi:\n  listen: \"" + api + "\"\nrtsp:\n  listen: \"" + rtsp + "\"\nwebrtc:\n  listen: \"\"\nlog:\n  level: info\n"
	_ = os.WriteFile(filepath.Join(dir, "go2rtc.yaml"), []byte(conf), 0o600)
	g := exec.CommandContext(ctx, bin, "-config", filepath.Join(dir, "go2rtc.yaml"))
	var glog bytes.Buffer
	g.Stdout, g.Stderr = &glog, &glog
	if err := g.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = g.Wait(); t.Logf("go2rtc:\n%s", glog.String()) }()
	ready := false
	for i := 0; i < 50 && !ready; i++ {
		time.Sleep(100 * time.Millisecond)
		if r, err := http.Get("http://" + api + "/api"); err == nil {
			r.Body.Close()
			ready = true
		}
	}
	if !ready {
		t.Fatal("go2rtc API unreachable")
	}
	time.Sleep(500 * time.Millisecond)
	if src.opens.Load() != 0 {
		t.Fatal("go2rtc must not open the source without a viewer")
	}
	cl := &http.Client{Timeout: 20 * time.Second}
	resp, err := cl.Get("http://" + api + "/api/frame.jpeg?src=anjielo_local")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !isJPEG(body) {
		t.Fatalf("frame.jpeg: %d %q", resp.StatusCode, body[:min(len(body), 200)])
	}
	t.Logf("go2rtc frame.jpeg OK (%d B), opens=%d", len(body), src.opens.Load())
	// go2rtc drops the source once there is no viewer, then Linger → CloseMedia.
	deadline := time.Now().Add(15 * time.Second)
	for src.closes.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	if src.closes.Load() == 0 {
		t.Fatalf("media never closed after go2rtc left: %v", m.Status())
	}
	t.Logf("media closed: %v", m.Status())

	// Continuous playback over RTSP (the Home Assistant path): ffprobe reads 3 s of stream.
	closes := src.closes.Load()
	out, err := exec.Command("ffprobe", "-v", "error", "-rtsp_transport", "tcp", "-read_intervals", "%+3",
		"-show_entries", "stream=codec_name,width,height,sample_rate", "-count_frames",
		"-show_entries", "stream=nb_read_frames", "-of", "compact",
		"rtsp://"+rtsp+"/anjielo_local").CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe RTSP: %v %s", err, out)
	}
	t.Logf("RTSP: %s", bytes.TrimSpace(out))
	if !bytes.Contains(out, []byte("h264")) || !bytes.Contains(out, []byte("640")) || !bytes.Contains(out, []byte("pcm_alaw")) {
		t.Fatalf("unexpected RTSP stream: %s", out)
	}
	deadline = time.Now().Add(15 * time.Second)
	for src.closes.Load() == closes && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	if src.closes.Load() == closes {
		t.Fatal("media not closed after RTSP playback")
	}
	t.Logf("opens=%d closes=%d", src.opens.Load(), src.closes.Load())
}

// start-talk for the first audio listener, stop-talk when it leaves (video
// keeps going), and stop-talk BEFORE CloseMedia if audio is still attached at close.
func TestMediaTalkLifecycle(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	src.audio = true
	ctx := context.Background()
	v, _ := m.Acquire(ctx)
	a, err := m.AcquireAudio(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Audio arrives (A-law, without the all-zero priming frame).
	select {
	case b := <-a.ch:
		if len(b) != 640 || b[0] == 0 {
			t.Fatalf("unexpected audio frame (%d B, first byte %#x)", len(b), b[0])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no audio after start-talk")
	}
	m.Release(a)
	time.Sleep(50 * time.Millisecond)
	if src.talkOn.Load() != 1 || src.talkOff.Load() != 1 {
		t.Fatalf("talk on=%d off=%d, want 1/1", src.talkOn.Load(), src.talkOff.Load())
	}
	// Audio attached until close: stop-talk then close, in that order.
	a2, _ := m.AcquireAudio(ctx)
	time.Sleep(50 * time.Millisecond)
	m.Release(v)
	m.Release(a2)
	time.Sleep(600 * time.Millisecond)
	src.mu.Lock()
	logs := append([]string(nil), src.log...)
	src.mu.Unlock()
	// The first call ends while the video goes on: the session is renewed.
	want := []string{"talk-on", "talk-off", "close", "talk-on", "talk-off", "close"}
	if len(logs) != len(want) {
		t.Fatalf("sequence %v, want %v", logs, want)
	}
	for i := range want {
		if logs[i] != want[i] {
			t.Fatalf("sequence %v, want %v", logs, want)
		}
	}
}

func spsHeader(b []byte) string {
	if len(b) >= 8 && b[4]&0x1f == 7 {
		return fmt.Sprintf("%x", b[4:8])
	}
	return ""
}

// Fallback: under talk, the stream degrades then stops → rotation without
// disconnecting the consumer; the degraded SPS is never forwarded.
func TestMediaRotationOnDegradedStream(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	src.audio = true
	src.limit = 15 // ~300 ms at 50 fps
	m.RotateAfter = 0
	ctx := context.Background()
	v, _ := m.Acquire(ctx)
	a, err := m.AcquireAudio(ctx)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	spsAfter := 0 // SPS received AFTER the rotation: the stream has resumed
	for spsAfter < 2 {
		select {
		case b, ok := <-v.ch:
			if !ok {
				t.Fatal("video channel closed: rotation must not disconnect")
			}
			if h := spsHeader(b); h != "" {
				if h == "6764001e" {
					t.Fatal("degraded SPS forwarded to the consumer")
				}
				if m.rotations.Load() >= 1 {
					spsAfter++
				}
			}
		case <-deadline:
			t.Fatalf("stream did not resume (rotations=%d)", m.rotations.Load())
		}
	}
	if m.rotations.Load() < 1 || src.opens.Load() < 2 {
		t.Fatalf("rotations=%d opens=%d", m.rotations.Load(), src.opens.Load())
	}
	if src.talkOn.Load() < 2 {
		t.Fatalf("start-talk not resent after rotation (on=%d)", src.talkOn.Load())
	}
	m.Release(a)
	m.Release(v)
}

// Planned: rotate before the limit, even when the stream is healthy.
func TestMediaPlannedRotation(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	src.audio = true
	m.RotateAfter = 300 * time.Millisecond
	a, err := m.AcquireAudio(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	if m.rotations.Load() < 1 {
		t.Fatalf("no planned rotation (opens=%d)", src.opens.Load())
	}
	src.mu.Lock()
	logs := append([]string(nil), src.log...)
	src.mu.Unlock()
	// each rotation: talk-off, then close, then (after reopen) talk-on
	if len(logs) < 4 || logs[0] != "talk-on" || logs[1] != "talk-off" || logs[2] != "close" || logs[3] != "talk-on" {
		t.Fatalf("sequence %v", logs)
	}
	m.Release(a)
	time.Sleep(1200 * time.Millisecond) // end of any rotation + linger
	if st := m.Status()["state"]; st != "closed" {
		t.Fatalf("not closed after consumer left: %v", st)
	}
}

func TestKeyPicture(t *testing.T) {
	nal := func(typ byte, rest ...byte) []byte { return append([]byte{0, 0, 0, 1, 0x60 | typ}, rest...) }
	var k keyPicture
	steps := []struct {
		b               []byte
		write, complete bool
	}{
		{nal(7, 0x42), true, false}, // SPS
		{nal(8, 0xce), true, false}, // PPS
		{nal(5, 0x88), true, false}, // IDR, first slice
		{nal(5, 0x40), true, false}, // IDR, second slice (first_mb != 0)
		{nal(1, 0x9a), false, true}, // next picture
	}
	for i, s := range steps {
		w, c := k.add(s.b)
		if w != s.write || c != s.complete {
			t.Fatalf("step %d: got write=%v complete=%v", i, w, c)
		}
	}
	var k2 keyPicture
	k2.add(nal(5, 0x88))
	if w, c := k2.add(nal(7, 0x42)); w || !c {
		t.Fatal("an SPS after the keyframe must end it")
	}
}

// Regression: the intercom sent a frame or two after each
// reopen, then nothing, and the bridge reopened every ~6 s for 40 s. Now each
// stall in a row waits twice as long, and the third reconnects the whole
// session, which cures it.
func TestMediaRepeatedStallsResetSession(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	src.stallAfter.Store(3)
	m.StallTimeout = 100 * time.Millisecond
	ctx := context.Background()
	s, err := m.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for src.resets.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("no session reset: rotations=%d", m.rotations.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Two reopens (stalls 1 and 2), the third stall resets: 100 + 200 + 400 ms
	// of tolerance, not a reopen every 100 ms.
	if r := m.rotations.Load(); r != 2 {
		t.Fatalf("rotations before the reset = %d, want 2", r)
	}
	// The session came back (the fake recovered): video flows again.
	for range s.ch { // the reset ended the media: this consumer is closed
	}
	s, err = m.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Release(s)
	got := 0
	timeout := time.After(2 * time.Second)
	for got < 20 {
		select {
		case <-s.ch:
			got++
		case <-timeout:
			t.Fatalf("no video after the reset (%d NALs)", got)
		}
	}
}

// Regression: the intercom stopped its video right after
// start-talk. During a call the stall must be caught within TalkStallTimeout,
// the session reopened with the call, and no talk command sent while there is
// no media session.
func TestMediaTalkStallReopensFast(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	src.audio = true
	src.talkSilentAfter.Store(5)
	m.StallTimeout = 2 * time.Second
	m.TalkStallTimeout = 200 * time.Millisecond
	ctx := context.Background()
	v, err := m.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Release(v)
	go func() {
		for range v.ch {
		}
	}()
	a, err := m.AcquireAudio(ctx) // start-talk
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for m.rotations.Load() == 0 {
		if time.Since(start) > 1500*time.Millisecond {
			t.Fatal("stall during the call not caught in time")
		}
		time.Sleep(10 * time.Millisecond)
	}
	src.talkSilentAfter.Store(0) // the reopened session behaves
	deadline := time.Now().Add(2 * time.Second)
	for src.talkOn.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("call not resumed after the reopen: talkOn=%d", src.talkOn.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	m.Release(a)
	time.Sleep(100 * time.Millisecond)
	if n := src.talkNoMedia.Load(); n != 0 {
		t.Fatalf("%d talk commands sent without a media session", n)
	}
}

// The intercom's 2 min call limit counts every call of a media session (a
// stop/start does not reset it, measured), but a call that ends
// while the video goes on renews the session: the next call starts from
// zero, and two short calls never add up to the planned rotation.
func TestMediaRenewResetsTalkTime(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	src.audio = true
	m.RotateAfter = 1200 * time.Millisecond // the watcher checks every 500 ms
	ctx := context.Background()
	v, err := m.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Release(v)
	go func() {
		for range v.ch {
		}
	}()
	talk := func(d time.Duration) {
		a, err := m.AcquireAudio(ctx)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(d)
		m.Release(a)
	}
	waitRotations := func(want int64) {
		deadline := time.Now().Add(time.Second) // the reopen itself takes a moment
		for m.rotations.Load() < want && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if r := m.rotations.Load(); r != want {
			t.Fatalf("rotations = %d, want %d", r, want)
		}
	}
	talk(900 * time.Millisecond)
	waitRotations(1)             // renewal after the first call
	talk(900 * time.Millisecond) // 1.8 s in all, but counted from zero
	waitRotations(2)             // renewal after the second call, none for the limit
	time.Sleep(600 * time.Millisecond)
	if r := m.rotations.Load(); r != 2 {
		t.Fatalf("rotations = %d, want 2", r)
	}
}

// A call that ends while the video goes on: stop-talk, then always a new
// media session, the video consumer staying attached; nothing more when the
// media closes with the call.
func TestMediaRenewsAfterTalk(t *testing.T) {
	{
		m, src := newFakeMedia(synthNALs())
		src.audio = true
		ctx := context.Background()
		v, _ := m.Acquire(ctx)
		a, err := m.AcquireAudio(ctx)
		if err != nil {
			t.Fatal(err)
		}
		select { // the call is up: start-talk sent, audio flowing
		case <-a.ch:
		case <-time.After(2 * time.Second):
			t.Fatal("no audio after start-talk")
		}
		m.Release(a)
		time.Sleep(600 * time.Millisecond)
		wantOpens, wantCloses := int32(2), int32(1)
		if src.opens.Load() != wantOpens || src.closes.Load() != wantCloses {
			t.Fatalf("opens=%d closes=%d, want %d/%d", src.opens.Load(), src.closes.Load(), wantOpens, wantCloses)
		}
		drain := time.After(300 * time.Millisecond) // the video goes on after the call
	loop:
		for {
			select {
			case <-v.ch:
			case <-drain:
				break loop
			}
		}
		select {
		case <-v.ch:
		case <-time.After(2 * time.Second):
			t.Fatal("no video after the call")
		}
		m.Release(v)
		time.Sleep(600 * time.Millisecond)
		src.mu.Lock()
		logs := strings.Join(src.log, ",")
		src.mu.Unlock()
		if !strings.HasPrefix(logs, "talk-on,talk-off,") || strings.Count(logs, "talk-on") != 1 {
			t.Fatal(logs)
		}
	}
}

// The first consumer gives up while the media opens (its HTTP client left):
// the consumers waiting on that same opening still get the stream.
func TestMediaOpenerGivesUpWaitersStillServed(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	src.phantom.Store(1) // the first open is slow: no frame, close, pause, retry
	opener, cancel := context.WithCancel(context.Background())
	openerErr := make(chan error, 1)
	go func() {
		_, err := m.Acquire(opener)
		openerErr <- err
	}()
	time.Sleep(50 * time.Millisecond) // the opening is under way
	waiter := make(chan error, 1)
	go func() {
		s, err := m.Acquire(context.Background())
		if err == nil {
			<-s.ch
			m.Release(s)
		}
		waiter <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	if err := <-openerErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("opener: %v, want context.Canceled", err)
	}
	select {
	case err := <-waiter:
		if err != nil {
			t.Fatalf("waiter: %v, want the stream", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("waiter never served")
	}
}
