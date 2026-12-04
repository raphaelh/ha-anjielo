package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	rbase "github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
)

// chunky reads its data in random small pieces (start codes split across reads).
type chunky struct {
	data []byte
	rnd  *rand.Rand
}

func (c *chunky) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	n := min(1+c.rnd.IntN(7), len(p), len(c.data))
	copy(p, c.data[:n])
	c.data = c.data[n:]
	return n, nil
}

func TestReadAnnexB(t *testing.T) {
	nals := [][]byte{{0x67, 1, 2, 0, 0, 3}, {0x68, 9}, {0x65, 0, 0, 2, 7, 7, 7}, {0x41, 5}}
	var stream []byte
	for i, n := range nals {
		if i%2 == 0 {
			stream = append(stream, 0, 0, 0, 1) // 4-byte start code
		} else {
			stream = append(stream, 0, 0, 1) // 3-byte start code
		}
		stream = append(stream, n...)
	}
	for seed := range uint64(50) {
		var got [][]byte
		readAnnexB(&chunky{data: stream, rnd: rand.New(rand.NewPCG(seed, 1))}, func(b []byte) bool {
			got = append(got, b)
			return true
		})
		if len(got) != len(nals) {
			t.Fatalf("seed %d: %d NALs, want %d", seed, len(got), len(nals))
		}
		for i, n := range nals {
			if !bytes.Equal(got[i], append([]byte{0, 0, 0, 1}, n...)) {
				t.Fatalf("seed %d: NAL %d = % x", seed, i, got[i])
			}
		}
	}
}

// The SD path re-encodes the video (real ffmpeg): H.264 that plays, at a
// capped bitrate, sound track present, no call without voice.
func TestRTSPSDPath(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not found")
	}
	m, src := newFakeMedia(testH264(t)) // 640x360 25 fps, very detailed test pattern
	src.fps = 25
	src.audio = true
	m.Linger = 300 * time.Millisecond
	addr := freePort(t)
	rs, err := newRTSPServerFFmpeg(m, addr, "", "ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()

	out, err := ffprobeRTSP(t, "rtsp://"+addr+"/"+rtspPathSD)
	if err != nil {
		t.Fatalf("ffprobe: %v %s", err, out)
	}
	t.Logf("sd: %s", out)
	for _, want := range []string{"codec_name=h264", "width=640", "height=360", "codec_name=pcm_alaw"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q: %s", want, out)
		}
	}
	waitClosed(t, m)

	// Bitrate over a few seconds, read like go2rtc does.
	u, _ := rbase.ParseURL("rtsp://" + addr + "/" + rtspPathSD)
	tcp := gortsplib.ProtocolTCP
	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host, Protocol: &tcp}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	desc, _, err := c.Describe(u)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		t.Fatal(err)
	}
	var vBytes, vPkts atomic.Int64
	c.OnPacketRTPAny(func(md *description.Media, _ format.Format, p *rtp.Packet) {
		if md.Type == description.MediaTypeVideo {
			vBytes.Add(int64(len(p.Payload)))
			vPkts.Add(1)
		}
	})
	if _, err := c.Play(nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second) // ffmpeg start
	b0, t0 := vBytes.Load(), time.Now()
	time.Sleep(4 * time.Second)
	kbps := float64(vBytes.Load()-b0) * 8 / time.Since(t0).Seconds() / 1000
	c.Close()
	t.Logf("SD video: %.0f kbit/s (target %d)", kbps, sdVideoKbps)
	if kbps < 20 || kbps > float64(sdVideoKbps)*1.6 {
		t.Fatalf("SD video at %.0f kbit/s", kbps)
	}
	if src.talkOn.Load() != 0 {
		t.Fatal("call opened without voice")
	}
	waitClosed(t, m)
}

// lockedBuf: a log sink written from other goroutines.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// ffmpeg exiting on its own is a warning, unless the bridge starts stopping
// right after (the add-on's shutdown sends SIGTERM to both): then it is
// information. Decided from the bridge's shutdown, not from the exit code.
func TestSDFFmpegStopDuringShutdown(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexit 255\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prevGrace := sdStopGrace
	sdStopGrace = 300 * time.Millisecond
	defer func() { sdStopGrace = prevGrace }()
	prev := slog.Default()
	defer slog.SetDefault(prev)

	run := func(shutdown <-chan struct{}) string {
		var buf lockedBuf
		slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
		out, err := sdTranscode(context.Background(), fake, make(chan []byte), shutdown)
		if err != nil {
			t.Fatal(err)
		}
		for range out {
		}
		deadline := time.Now().Add(2 * time.Second)
		for !strings.Contains(buf.String(), "ffmpeg stopped") {
			if time.Now().After(deadline) {
				t.Fatalf("no stop log: %q", buf.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
		return buf.String()
	}

	// No shutdown: a real failure, reported as such.
	if got := run(nil); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "exit status 255") {
		t.Fatalf("without shutdown: %q", got)
	}
	// The bridge's signal arrives a little after ffmpeg exits.
	done := make(chan struct{})
	time.AfterFunc(50*time.Millisecond, func() { close(done) })
	if got := run(done); !strings.Contains(got, "level=INFO") || !strings.Contains(got, "shutdown") {
		t.Fatalf("during shutdown: %q", got)
	}
}
