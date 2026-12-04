package main

import (
	"strings"
	"testing"
)

func TestBytesPreview(t *testing.T) {
	if got := bytesPreview(nil); got != "(empty)" {
		t.Fatalf("empty: %q", got)
	}
	if got := bytesPreview([]byte(`{"a":1}`)); got != `{"a":1}` {
		t.Fatalf("text: %q", got)
	}
	if got := bytesPreview([]byte{0, 1, 0xff}); got != "hex 0001ff" {
		t.Fatalf("binary: %q", got)
	}
	long := bytesPreview(make([]byte, 100))
	if !strings.HasPrefix(long, "hex ") || !strings.HasSuffix(long, "…") || len(long) != len("hex ")+128+len("…") {
		t.Fatalf("long: %q", long)
	}
}

func TestDisconnectReason(t *testing.T) {
	raw := []byte(`{"header":{"type":"disconnect","sessionid":"s1"},"msg":{"close_reason_local":0,"close_reason":6}}`)
	reason, local, ok := disconnectReason(raw)
	if !ok || reason != 6 || local != 0 {
		t.Fatalf("disconnect: reason=%d local=%d ok=%v", reason, local, ok)
	}
	if _, _, ok := disconnectReason([]byte(`{"header":{"type":"candidate"},"msg":{"candidate":"a=x"}}`)); ok {
		t.Fatal("candidate read as a disconnect")
	}
	if _, _, ok := disconnectReason([]byte(`not json`)); ok {
		t.Fatal("garbage read as a disconnect")
	}
}
