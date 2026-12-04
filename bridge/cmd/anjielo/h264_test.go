package main

import (
	"bytes"
	"testing"
)

var annexBStart = []byte{0, 0, 0, 1}

// A STAP-A packet carries several NAL units: each comes out on its own, with
// its start code (push, the GOP cache and RTSP handle one NAL at a time).
func TestH264AnnexBSplitsSTAPA(t *testing.T) {
	sps := []byte{0x67, 0x42, 0x00, 0x1f}
	pps := []byte{0x68, 0xce}
	idr := []byte{0x65, 0x88, 0x84}
	p := []byte{0x18}
	for _, n := range [][]byte{sps, pps, idr} {
		p = append(p, byte(len(n)>>8), byte(len(n)))
		p = append(p, n...)
	}
	var fu []byte
	got := h264AnnexB(p, &fu)
	if len(got) != 3 {
		t.Fatalf("%d NAL units, want 3", len(got))
	}
	for i, want := range [][]byte{sps, pps, idr} {
		if !bytes.Equal(got[i], append(append([]byte{}, annexBStart...), want...)) {
			t.Errorf("NAL %d = %x, want %x", i, got[i], want)
		}
	}
}

func TestH264AnnexBSingleAndFUA(t *testing.T) {
	var fu []byte
	if got := h264AnnexB([]byte{0x41, 1, 2}, &fu); len(got) != 1 || !bytes.Equal(got[0], []byte{0, 0, 0, 1, 0x41, 1, 2}) {
		t.Fatalf("single NAL: %x", got)
	}
	if got := h264AnnexB([]byte{0x7c, 0x85, 1}, &fu); got != nil { // FU-A start (IDR)
		t.Fatalf("FU-A start gave %x", got)
	}
	got := h264AnnexB([]byte{0x7c, 0x45, 2}, &fu) // FU-A end
	if len(got) != 1 || !bytes.Equal(got[0], []byte{0, 0, 0, 1, 0x65, 1, 2}) {
		t.Fatalf("FU-A: %x", got)
	}
}

func FuzzH264AnnexB(f *testing.F) {
	f.Add([]byte{0x18, 0, 2, 0x67, 1, 0, 1, 0x68})
	f.Add([]byte{0x7c, 0x85, 1})
	f.Fuzz(func(t *testing.T, p []byte) {
		var fu []byte
		for _, nal := range h264AnnexB(p, &fu) {
			if len(nal) < 5 || !bytes.Equal(nal[:4], annexBStart) {
				t.Fatalf("bad NAL %x", nal)
			}
		}
	})
}
