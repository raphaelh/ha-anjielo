package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestALawKnownValues(t *testing.T) {
	// Reference: ffmpeg -c:a pcm_alaw on these samples.
	cases := map[int16]byte{0: 0xd5, -1: 0x55, 32767: 0xaa, -32768: 0x2a, 1000: 0xfa, -1000: 0x7a,
		100: 0xd3, -100: 0x53, 5000: 0x86, -5000: 0x06, 20000: 0xa6, -20000: 0x26, 8: 0xd5,
		16: 0xd4, 255: 0xda, 256: 0xc5, 511: 0xca}
	// (512 excluded: ffmpeg rounds to the nearest level, g711.c truncates; both are compliant.)
	for in, want := range cases {
		if got := linearToALaw(in); got != want {
			t.Errorf("alaw(%d) = %#x, want %#x", in, got, want)
		}
	}
}

func TestToMono8k(t *testing.T) {
	st := []byte{1, 0, 2, 0, 3, 0, 4, 0} // 2 stereo frames
	if got := toMono8k(st, 8000, 2); !bytes.Equal(got, []byte{1, 0, 3, 0}) {
		t.Errorf("stereo→mono = %v", got)
	}
	r16 := []byte{1, 0, 2, 0, 3, 0, 4, 0}
	if got := toMono8k(r16, 16000, 1); !bytes.Equal(got, []byte{1, 0, 3, 0}) {
		t.Errorf("16k→8k = %v", got)
	}
}

// /audio.wav: A-law WAV header then ~8000 B/s, silence while there is no
// device audio, device audio once it arrives.
func TestServeALawPacing(t *testing.T) {
	in := make(chan []byte, 8)
	rec := httptest.NewRecorder()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	tone := make([]byte, 640) // 80 ms of non-silent A-law
	for i := range tone {
		tone[i] = linearToALaw(int16(8000 * math.Sin(float64(i)/5)))
	}
	go func() { time.Sleep(200 * time.Millisecond); in <- tone }()
	_ = serveALaw(ctx, rec, in)
	body := rec.Body.Bytes()
	if !bytes.HasPrefix(body, []byte("RIFF")) || binary.LittleEndian.Uint16(body[20:]) != 6 {
		t.Fatalf("expected an A-law WAV header")
	}
	data := body[58:]
	if len(data) < 3000 || len(data) > 5000 { // ~0.5 s at 8000 B/s
		t.Fatalf("%d bytes in 0.5 s, want ~4000", len(data))
	}
	nonSilent := 0
	for _, b := range data {
		if b != alawSilence {
			nonSilent++
		}
	}
	if nonSilent < 200 {
		t.Fatalf("device audio missing from the stream (%d non-silent bytes)", nonSilent)
	}
	_ = http.StatusOK
}

func TestALawDecodeRoundTrip(t *testing.T) {
	for i := 0; i < 256; i++ {
		if got := linearToALaw(aLawToLinear(byte(i))); got != byte(i) {
			t.Fatalf("round trip %#x → %d → %#x", i, aLawToLinear(byte(i)), got)
		}
	}
	if aLawToLinear(0xD5) != 8 || aLawToLinear(0x55) != -8 {
		t.Fatalf("A-law zero: %d %d", aLawToLinear(0xD5), aLawToLinear(0x55))
	}
}

func TestGainTable(t *testing.T) {
	g := gainTable(18)
	quiet := linearToALaw(300) // ≈ -41 dBFS
	if v := aLawToLinear(g[quiet]); v < 2000 || v > 3000 {
		t.Errorf("+18 dB on 300 → %d, want ≈ 2400", v)
	}
	if v := aLawToLinear(g[linearToALaw(30000)]); v < 30000 {
		t.Errorf("loud: %d (must stay near max, no fold-back)", v)
	}
	if v := aLawToLinear(g[0xD5]); v > 64 {
		t.Errorf("silence must stay ~silent (%d)", v)
	}
}
