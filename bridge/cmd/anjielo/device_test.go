package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	tuyalan "github.com/luukvisser/tuya-lan"
)

// tuyaVersions: 3.4 by default, and a configured 3.3 is the only version
// tried (tuya-lan must not probe 3.3 against devices that do not speak it).
func TestTuyaVersions(t *testing.T) {
	for in, want := range map[string][]tuyalan.Version{
		"":    {tuyalan.V34},
		"3.4": {tuyalan.V34},
		"3.3": {tuyalan.V33},
	} {
		got := tuyaVersions(in)
		if len(got) != len(want) || got[0] != want[0] {
			t.Errorf("tuyaVersions(%q) = %v, want %v", in, got, want)
		}
	}
}

// A long outage logs one warning, debug lines for the retries, and
// one info line on return; the next loss warns again.
func TestOutageLog(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(prev)

	var o outageLog
	t0 := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	o.restored(t0) // first connection: nothing to report
	err := errors.New("i/o timeout")
	for i := 0; i < 5; i++ {
		o.lost(t0.Add(time.Duration(i)*time.Minute), err, time.Minute)
	}
	o.restored(t0.Add(7 * time.Hour))
	o.lost(t0.Add(8*time.Hour), err, 2*time.Second)

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	count := func(level, msg string) int {
		n := 0
		for _, l := range lines {
			if strings.Contains(l, "level="+level) && strings.Contains(l, msg) {
				n++
			}
		}
		return n
	}
	if len(lines) != 7 {
		t.Fatalf("want 7 lines, got %d:\n%s", len(lines), buf.String())
	}
	if n := count("WARN", "connection lost"); n != 2 {
		t.Errorf("want 2 warnings, got %d", n)
	}
	if n := count("DEBUG", "still unreachable"); n != 4 {
		t.Errorf("want 4 debug lines, got %d", n)
	}
	if n := count("INFO", "connection restored"); n != 1 {
		t.Errorf("want 1 info line, got %d", n)
	}
	if !strings.Contains(buf.String(), "down=7h0m0s") || !strings.Contains(buf.String(), "failed_attempts=5") {
		t.Errorf("restore line lacks duration or count:\n%s", buf.String())
	}
}

// Wake cuts the reconnection pause short, at most once per wakeMinGap, and
// never while connected; a Wake sent during the failed attempt is dropped.
func TestDeviceWake(t *testing.T) {
	d := &Device{wake: make(chan struct{}, 1)}
	if !d.Wake() {
		t.Fatal("first Wake refused")
	}
	if d.Wake() {
		t.Fatal("second Wake within wakeMinGap accepted")
	}
	// The pending Wake came during the attempt: the pause still waits.
	start := time.Now()
	if !d.pause(context.Background(), 200*time.Millisecond) {
		t.Fatal("pause: want true")
	}
	if time.Since(start) < 150*time.Millisecond {
		t.Fatal("a Wake sent during the attempt ended the pause")
	}
	// A Wake during the pause ends it at once.
	d.lastWake = time.Time{}
	go func() {
		time.Sleep(50 * time.Millisecond)
		d.Wake()
	}()
	start = time.Now()
	d.pause(context.Background(), 5*time.Second)
	if time.Since(start) > 2*time.Second {
		t.Fatal("Wake did not end the pause")
	}
	// Connected: nothing to wake.
	d.lastWake = time.Time{}
	d.client = &tuyalan.Client{}
	if d.Wake() {
		t.Fatal("Wake accepted while connected")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if d.pause(ctx, time.Minute) {
		t.Fatal("pause after ctx end: want false")
	}
}
