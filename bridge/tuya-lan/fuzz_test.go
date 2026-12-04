package tuyalan

// Fuzz tests for everything that reads bytes coming from the camera (or from
// anything on the network pretending to be one, see SECURITY.md): malformed
// input must give an error, never a panic. `go test` runs the seeds only;
// `go test -fuzz=FuzzX -fuzztime=30s` explores (the CI does, per target).

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func FuzzParseHeader(f *testing.F) {
	f.Add([]byte{})
	f.Add(make([]byte, 64))
	f.Add([]byte{0x00, 0x00, 0x55, 0xaa, 0, 0, 0, 1, 0, 0, 0, 8, 0, 0, 0, 12})
	f.Fuzz(func(t *testing.T, buf []byte) {
		_, _ = ParseHeader(buf)
	})
}

func FuzzParseDPS(f *testing.F) {
	f.Add([]byte(`{"dps":{"1":true}}`))
	f.Add([]byte(`{"data":{"dps":{"106":"1"}},"t":1}`))
	f.Add([]byte("3.4\x00\x00\x00\x00{}"))
	f.Fuzz(func(t *testing.T, payload []byte) {
		_, _ = ParseDPS(payload)
	})
}

func FuzzParseSignalFrame(f *testing.F) {
	f.Add([]byte(`{"header":{"type":"disconnect","from":"a","to":"b","sessionid":"s"},"msg":{}}`))
	f.Add([]byte(`{"header":{"type":"answer"},"msg":{"sdp":"v=0"}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = ParseSignalFrame(data)
	})
}

func FuzzParseMediaControl(f *testing.F) {
	ok := make([]byte, 20)
	binary.LittleEndian.PutUint32(ok[0:], 0x12345678)
	binary.LittleEndian.PutUint32(ok[12:], CtrlTalk)
	f.Add(ok)
	f.Add(append(bytes.Clone(ok), 1, 2, 3, 4))
	f.Fuzz(func(t *testing.T, plain []byte) {
		_, _, _, payload, ok := ParseMediaControl(plain)
		if ok && len(payload) > len(plain) {
			t.Fatalf("payload of %d bytes from a %d-byte message", len(payload), len(plain))
		}
	})
}

func FuzzMediaPayload(f *testing.F) {
	f.Add(make([]byte, mediaHeaderLen+shortSubHeaderLen))
	f.Add(make([]byte, mediaHeaderLen+subHeaderLen+8))
	f.Fuzz(func(t *testing.T, msg []byte) {
		_, ts, _, payload, ok := mediaPayload(msg)
		if !ok {
			return
		}
		if len(payload) > len(msg) {
			t.Fatalf("payload of %d bytes from a %d-byte message", len(payload), len(msg))
		}
		// The frame parsers run on whatever mediaPayload accepted.
		_ = parseVideo(msg, ts, payload)
		_ = parseAudio(msg, ts, payload)
	})
}

func FuzzOpen(f *testing.F) {
	key := bytes.Repeat([]byte{7}, 16)
	sealed, err := seal(key, []byte("hello"))
	if err != nil {
		f.Fatal(err)
	}
	f.Add(sealed)
	f.Add(make([]byte, 32))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = open(key, data)
	})
}

func FuzzParseCandidate(f *testing.F) {
	f.Add("a=candidate:1 1 udp 2122260223 192.0.2.10 40000 typ host")
	f.Add("candidate:0 1 UDP 1 192.0.2.1 1 typ srflx")
	f.Fuzz(func(t *testing.T, line string) {
		_, _ = parseCandidate(line)
	})
}

func FuzzParseVersion(f *testing.F) {
	for _, s := range []string{"3.3", "3.4", "3.5", "", "v3.4", "4"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		_, _ = ParseVersion(s)
	})
}
