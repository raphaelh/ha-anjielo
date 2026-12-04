package main

// SD video for slow links (the push-to-talk path /anjielo_talk_sd).
//
// The intercom sends 1280×720 H.264 at about 2 Mbit/s in daylight, and nothing
// smaller over the LAN. Watched from outside, that goes out through the home
// connection's upload: on ADSL (~0.5 Mbit/s) the video
// fills it, the call's sound is dropped (25 % of the packets) and everything
// lags. This path re-encodes the video with ffmpeg to 640×360, 10 frames/s,
// a capped ~200 kbit/s with small, frequent keyframes; the sound is the same
// as on the push-to-talk path. ffmpeg runs only while someone reads the path.

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log/slog"
	"os/exec"
	"strconv"
	"time"
)

// sdVideoKbps: target bitrate of the SD video (the cap is 25 % above).
const sdVideoKbps = 200

func sdArgs(kbps int) []string {
	k := strconv.Itoa(kbps)
	maxk := strconv.Itoa(kbps * 5 / 4)
	buf := strconv.Itoa(kbps * 3 / 4)
	return []string{
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-fflags", "nobuffer", "-flags", "low_delay", "-probesize", "32", "-analyzeduration", "0",
		"-f", "h264", "-i", "pipe:0",
		"-an", "-vf", "scale=640:-2,fps=10", "-pix_fmt", "yuv420p",
		"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-profile:v", "baseline",
		"-threads", "1", // one slice per picture (the RTP pump ends a picture at its slice)
		"-b:v", k + "k", "-maxrate", maxk + "k", "-bufsize", buf + "k",
		"-g", "20", "-keyint_min", "20", "-sc_threshold", "0",
		"-x264-params", "repeat-headers=1",
		"-f", "h264", "pipe:1",
	}
}

// sdTranscode feeds the intercom's NAL units (Annex-B, start code included)
// to ffmpeg and returns the re-encoded NAL units, in the same form. The
// returned channel is closed when the input ends, ffmpeg stops or ctx is done.
// shutdown is closed when the bridge itself is stopping (nil = never).
func sdTranscode(ctx context.Context, ffmpeg string, in <-chan []byte, shutdown <-chan struct{}) (chan []byte, error) {
	cmd := exec.CommandContext(ctx, ffmpeg, sdArgs(sdVideoKbps)...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	slog.Info("SD video: ffmpeg started", "kbps", sdVideoKbps)
	go func() { // intercom → ffmpeg
		defer stdin.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case b, ok := <-in:
				if !ok {
					return
				}
				if _, err := stdin.Write(b); err != nil {
					return
				}
			}
		}
	}()
	out := make(chan []byte, 256)
	go func() { // ffmpeg → NAL units
		readAnnexB(bufio.NewReaderSize(stdout, 64<<10), func(nal []byte) bool {
			select {
			case out <- nal:
				return true
			case <-ctx.Done():
				return false
			}
		})
		close(out)
		err := cmd.Wait()
		if ctx.Err() != nil {
			return // the reader left: ffmpeg was stopped on purpose
		}
		if duringShutdown(shutdown, sdStopGrace) {
			slog.Info("SD video: ffmpeg stopped by the bridge's shutdown", "err", err)
			return
		}
		slog.Warn("SD video: ffmpeg stopped", "err", err, "stderr", lastLine(stderr.String()))
	}()
	return out, nil
}

// sdStopGrace: how long a stopped ffmpeg waits for the bridge's own shutdown
// before being reported as a failure (var: tests).
var sdStopGrace = time.Second

// duringShutdown: the bridge starts stopping within grace. When the add-on
// stops, the supervisor sends SIGTERM to every process of the container, and
// ffmpeg may exit (code 255, nothing on stderr at -loglevel error) a few ms
// before the bridge handles its own signal. This is decided from the bridge's
// signal, not from ffmpeg's exit code or messages: a real ffmpeg failure
// (crash, OOM kill, bad input) outside a shutdown stays a warning.
func duringShutdown(shutdown <-chan struct{}, grace time.Duration) bool {
	t := time.NewTimer(grace)
	defer t.Stop()
	select {
	case <-shutdown:
		return true
	case <-t.C:
		return false
	}
}

var startCode = []byte{0, 0, 0, 1}

// readAnnexB reads an H.264 Annex-B byte stream and calls emit with each NAL
// unit, prefixed with a 4-byte start code (the form Media hands out). Stops
// when emit returns false or the stream ends.
func readAnnexB(r io.Reader, emit func([]byte) bool) {
	buf := make([]byte, 0, 256<<10)
	chunk := make([]byte, 32<<10)
	start := -1 // payload start of the current NAL in buf
	scan := 0   // where to resume looking for a start code
	for {
		n, err := r.Read(chunk)
		buf = append(buf, chunk[:n]...)
		for {
			i, sc := findStartCode(buf, scan)
			if i < 0 {
				break
			}
			if start >= 0 && i > start {
				if !emit(withStartCode(buf[start:i])) {
					return
				}
			}
			start = i + sc
			scan = start
		}
		// keep only the NAL in progress
		if start > 0 {
			buf = append(buf[:0], buf[start:]...)
			scan -= start
			start = 0
		}
		if scan < 0 {
			scan = 0
		}
		if len(buf) > 3 {
			scan = max(scan, len(buf)-3) // a start code may straddle two reads
		}
		if err != nil {
			if start >= 0 && len(buf) > start {
				emit(withStartCode(buf[start:]))
			}
			return
		}
	}
}

// findStartCode returns the index and length (3 or 4) of the first Annex-B
// start code at or after from, or -1.
func findStartCode(b []byte, from int) (int, int) {
	for i := from; i+3 <= len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 {
			if b[i+2] == 1 {
				if i > 0 && b[i-1] == 0 {
					return i - 1, 4
				}
				return i, 3
			}
		}
	}
	return -1, 0
}

func withStartCode(nal []byte) []byte {
	out := make([]byte, 0, len(nal)+4)
	out = append(out, startCode...)
	return append(out, nal...)
}

func lastLine(s string) string {
	lines := bytes.Split(bytes.TrimSpace([]byte(s)), []byte("\n"))
	return string(lines[len(lines)-1])
}
