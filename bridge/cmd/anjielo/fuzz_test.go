package main

// Fuzz tests for the bridge's own readers of intercom data and of API input:
// malformed input must give an error or nothing, never a panic.

import (
	"bytes"
	"testing"
)

func FuzzParseZones(f *testing.F) {
	f.Add([]byte(`{"zones":[{"points":[[10,10],[90,10],[90,90],[10,90]]}]}`))
	f.Add([]byte(`{"zones":[]}`))
	f.Add([]byte(`{"zones":[{"points":[[1.5,2]]}]}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		_, _ = parseZones(body)
	})
}

func FuzzDisconnectReason(f *testing.F) {
	f.Add([]byte(`{"header":{"type":"disconnect"},"msg":{"close_reason":5,"close_reason_local":1}}`))
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		_, _, _ = disconnectReason(raw)
	})
}

func FuzzDecodeDP(f *testing.F) {
	f.Add(`{"type":"motion","pic":"x"}`)
	f.Add(`{"doors":["gate","lock"]}`)
	f.Add(`[[10,10],[90,10],[90,90]]`)
	f.Add("\xff\xd8\xff")
	f.Fuzz(func(t *testing.T, s string) {
		_, _ = decodePayload(s)
		_, _ = decodeDoor(s)
		_, _ = decodeZone(s)
	})
}

func FuzzReadAnnexB(f *testing.F) {
	f.Add([]byte{0, 0, 0, 1, 0x67, 1, 2, 0, 0, 1, 0x68, 3, 0, 0, 0, 1, 0x65, 4, 5})
	f.Add([]byte{0, 0, 1})
	f.Fuzz(func(t *testing.T, stream []byte) {
		readAnnexB(bytes.NewReader(stream), func(nal []byte) bool {
			if len(nal) < 4 {
				t.Fatalf("NAL unit of %d bytes, without its start code", len(nal))
			}
			return true
		})
	})
}
