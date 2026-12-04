package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
)

func ffprobeRTSP(t *testing.T, url string) (string, error) {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-rtsp_transport", "tcp",
		"-show_entries", "stream=codec_name,width,height,sample_rate", "-of", "compact", url).CombinedOutput()
	return string(bytes.TrimSpace(out)), err
}

// Embedded RTSP: SDP with SPS/PPS, H.264 + A-law, token required, video-only
// path without talk, media closed after readers leave.
func TestRTSPServer(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not found")
	}
	m, src := newFakeMedia(testH264(t))
	src.fps = 25
	src.audio = true
	m.Linger = 300 * time.Millisecond
	addr := freePort(t)
	rs, err := newRTSPServer(m, addr, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()

	if out, err := ffprobeRTSP(t, "rtsp://"+addr+"/anjielo"); err == nil {
		t.Fatalf("access without token accepted: %s", out)
	}
	if out, err := ffprobeRTSP(t, "rtsp://anjielo:wrong@"+addr+"/anjielo"); err == nil {
		t.Fatalf("wrong token accepted: %s", out)
	}

	out, err := ffprobeRTSP(t, "rtsp://anjielo:s3cret@"+addr+"/anjielo")
	if err != nil {
		t.Fatalf("ffprobe /anjielo: %v %s", err, out)
	}
	t.Logf("/anjielo: %s", out)
	for _, want := range []string{"codec_name=h264", "width=640", "height=360", "codec_name=pcm_alaw", "sample_rate=8000"} {
		if !bytes.Contains([]byte(out), []byte(want)) {
			t.Fatalf("/anjielo missing %q: %s", want, out)
		}
	}
	if src.talkOn.Load() < 1 {
		t.Fatal("start-talk not sent for /anjielo")
	}
	waitClosed(t, m)

	talkBefore := src.talkOn.Load()
	out, err = ffprobeRTSP(t, "rtsp://anjielo:s3cret@"+addr+"/anjielo_video")
	if err != nil {
		t.Fatalf("ffprobe /anjielo_video: %v %s", err, out)
	}
	t.Logf("/anjielo_video: %s", out)
	if bytes.Contains([]byte(out), []byte("pcm_alaw")) || !bytes.Contains([]byte(out), []byte("h264")) {
		t.Fatalf("/anjielo_video must be H.264 only: %s", out)
	}
	if src.talkOn.Load() != talkBefore {
		t.Fatal("/anjielo_video must not trigger talk")
	}
	waitClosed(t, m)
	t.Logf("opens=%d closes=%d talk on/off=%d/%d", src.opens.Load(), src.closes.Load(), src.talkOn.Load(), src.talkOff.Load())
}

func waitClosed(t *testing.T, m *Media) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if m.Status()["state"] == "closed" {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("media not closed: %v", m.Status())
}

// go2rtc (such as the one bundled with HA) reads the embedded RTSP with the
// token in the URL.
// GO2RTC=~/go2rtc go test -run RTSPGo2rtc ./cmd/anjielo -v
func TestRTSPGo2rtc(t *testing.T) {
	bin := os.Getenv("GO2RTC")
	if bin == "" {
		t.Skip("GO2RTC not set")
	}
	m, src := newFakeMedia(testH264(t))
	src.fps = 25
	src.audio = true
	m.Linger = 300 * time.Millisecond
	addr := freePort(t)
	rs, err := newRTSPServer(m, addr, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()

	api, rtspOut := freePort(t), freePort(t)
	dir := t.TempDir()
	conf := "streams:\n  cam: rtsp://anjielo:s3cret@" + addr + "/anjielo\napi:\n  listen: \"" + api +
		"\"\nrtsp:\n  listen: \"" + rtspOut + "\"\nwebrtc:\n  listen: \"\"\n"
	_ = os.WriteFile(filepath.Join(dir, "go2rtc.yaml"), []byte(conf), 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g := exec.CommandContext(ctx, bin, "-c", filepath.Join(dir, "go2rtc.yaml"))
	var glog bytes.Buffer
	g.Stdout, g.Stderr = &glog, &glog
	if err := g.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = g.Wait(); t.Logf("go2rtc:\n%s", glog.String()) }()
	for i := 0; i < 50; i++ {
		if r, err := http.Get("http://" + api + "/api"); err == nil {
			r.Body.Close()
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	out, err := ffprobeRTSP(t, "rtsp://"+rtspOut+"/cam")
	if err != nil {
		t.Fatalf("ffprobe via go2rtc: %v %s", err, out)
	}
	t.Logf("via go2rtc: %s", out)
	if !bytes.Contains([]byte(out), []byte("h264")) || !bytes.Contains([]byte(out), []byte("pcm_alaw")) {
		t.Fatalf("unexpected tracks via go2rtc: %s", out)
	}
	waitClosed(t, m)
	t.Logf("opens=%d closes=%d", src.opens.Load(), src.closes.Load())
}

// Regression: a reader joining a running stream
// first gets the GOP cache at once (seconds of HD video, hundreds of RTP
// packets). With gortsplib's default write queue (256) part of that burst was
// dropped ("write queue is full") and the client waited for the next IDR.
func TestRTSPGOPBurstNotDropped(t *testing.T) {
	big := func(typ byte, n int) []byte {
		b := append(append([]byte{}, sc...), typ)
		return append(b, bytes.Repeat([]byte{0xAB}, n)...)
	}
	nals := [][]byte{append(append([]byte{}, sc...), 0x67, 0x64, 0x00, 0x33, 0xAA), big(0x68, 4), big(0x65, 30000)}
	for range 300 {
		nals = append(nals, big(0x41, 4000)) // ~3 RTP packets each
	}
	m, src := newFakeMedia(nals)
	src.fps = 1000
	m.Linger = 300 * time.Millisecond
	addr := freePort(t)
	rs, err := newRTSPServer(m, addr, "")
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()

	// Keep the media running until the GOP cache holds most of a GOP.
	s, err := m.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range s.ch {
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for m.Status()["gop_nals"].(int) < 250 {
		if time.Now().After(deadline) {
			t.Fatalf("GOP cache not filled: %v", m.Status())
		}
		time.Sleep(10 * time.Millisecond)
	}

	c, desc := rtspClient(t, addr, false)
	var got atomic.Int64
	if err := c.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		t.Fatal(err)
	}
	c.OnPacketRTPAny(func(*description.Media, format.Format, *rtp.Packet) { got.Add(1) })
	if _, err := c.Play(nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	c.Close()
	m.Release(s)
	if d := rs.writeDropped.Load(); d != 0 {
		t.Fatalf("%d packets dropped (received %d)", d, got.Load())
	}
	if got.Load() < 600 {
		t.Fatalf("only %d packets received", got.Load())
	}
	waitClosed(t, m)
}

// Regression (crash, "concurrent map writes"): the 401 response
// was one shared object that gortsplib writes its WWW-Authenticate header
// into; readers asking at the same time without credentials (go2rtc's first
// request) crashed the bridge. Run with -race.
func TestRTSPConcurrentUnauthorized(t *testing.T) {
	m, _ := newFakeMedia(synthNALs())
	addr := freePort(t)
	rs, err := newRTSPServer(m, addr, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := net.Dial("tcp", addr)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			req := fmt.Sprintf("DESCRIBE rtsp://%s/%s RTSP/1.0\r\nCSeq: %d\r\n\r\n", addr, rtspPathAV, i+1)
			if _, err := conn.Write([]byte(req)); err != nil {
				t.Error(err)
				return
			}
			buf := make([]byte, 512)
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			n, _ := conn.Read(buf)
			if !bytes.Contains(buf[:n], []byte("401")) || !bytes.Contains(buf[:n], []byte("WWW-Authenticate")) {
				t.Errorf("unexpected answer: %q", buf[:n])
			}
		}()
	}
	wg.Wait()
}

// Manual lab (not run by default): bridge with a fake intercom + a real
// go2rtc serving WebRTC on the push-to-talk path, for a browser test page.
// LAB_SECONDS=120 GO2RTC=~/go2rtc go test -run TalkLab ./cmd/anjielo -v
func TestTalkLab(t *testing.T) {
	bin, secs := os.Getenv("GO2RTC"), os.Getenv("LAB_SECONDS")
	if bin == "" || secs == "" {
		t.Skip("GO2RTC and LAB_SECONDS not set")
	}
	d, err := time.ParseDuration(secs + "s")
	if err != nil {
		t.Fatal(err)
	}
	m, src := newFakeMedia(testH264(t))
	src.fps = 10
	src.audio = true
	addr := "127.0.0.1:18564"
	rs, err := newRTSPServer(m, addr, "")
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	dir := t.TempDir()
	conf := "streams:\n  talk: rtsp://" + addr + "/" + rtspPathTalk + "\napi:\n  listen: \"127.0.0.1:11984\"\n  origin: \"*\"\n" +
		"rtsp:\n  listen: \"\"\nwebrtc:\n  listen: \":18555/tcp\"\nlog:\n  level: debug\n"
	_ = os.WriteFile(filepath.Join(dir, "go2rtc.yaml"), []byte(conf), 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g := exec.CommandContext(ctx, bin, "-c", filepath.Join(dir, "go2rtc.yaml"))
	g.Stdout, g.Stderr = os.Stdout, os.Stdout
	if err := g.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = g.Wait() }()
	t.Logf("lab up for %s: go2rtc API http://127.0.0.1:11984", d)
	time.Sleep(d)
	t.Logf("talkOn=%d talkOff=%d heard=%d opens=%d rotations=%d", src.talkOn.Load(), src.talkOff.Load(),
		src.heard(), src.opens.Load(), m.rotations.Load())
}
