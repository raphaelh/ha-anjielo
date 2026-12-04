package tuyalan

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"testing"
	"time"
)

// audioMessage is a received audio message: the description of an 8 kHz
// mono stream with codec 2, as the Anjielo sends during talk, and some
// non-zero bytes in the header the uplink has to keep as they are.
func audioMessage(sub, payload []byte) []byte {
	msg := make([]byte, mediaHeaderLen)
	binary.LittleEndian.PutUint32(msg[:4], CmdMediaAudio)
	for i := 4; i < descOffset; i++ {
		msg[i] = byte(0xa0 + i) // undocumented bytes: mirrored, never set
	}
	msg[descOffset] = 2
	msg[descOffset+6] = 1
	return append(append(msg, sub...), payload...)
}

type recordWriter struct{ msgs [][]byte }

func (w *recordWriter) Write(p []byte) (int, error) {
	w.msgs = append(w.msgs, append([]byte(nil), p...))
	return len(p), nil
}

func talkClient() *Client {
	c := &Client{}
	c.mediaOpen = true
	c.mediaKey = bytes.Repeat([]byte{7}, 16)
	return c
}

func TestSendAudioNeedsCameraAudioFirst(t *testing.T) {
	c := talkClient()
	if err := c.SendAudio([]byte{0xd5}); !errors.Is(err, ErrNoAudioTemplate) {
		t.Fatalf("err = %v, want ErrNoAudioTemplate", err)
	}
	c.mediaOpen = false
	if err := c.SendAudio([]byte{0xd5}); err == nil {
		t.Fatal("sent without a media session")
	}
}

// The uplink has its own header, not the camera's downlink one.
func TestBuildUplinkAudioFormat(t *testing.T) {
	want, _ := hex.DecodeString("78563412300000008500000000000000010000000000000054e7adfe40010000")
	got := BuildUplinkAudio(0x30, 0xfeade754, make([]byte, 320))
	if !bytes.Equal(got[:uplinkHeaderLen], want) {
		t.Fatalf("header\n got %x\nwant %x", got[:uplinkHeaderLen], want)
	}
	if len(got) != uplinkHeaderLen+320 {
		t.Fatalf("length %d", len(got))
	}
}

func TestSendAudioUplinkFormat(t *testing.T) {
	c := talkClient()
	c.noteTalk(0x8003, TalkPayload(false))
	c.noteTalk(0x8004, TalkPayload(true)) // stop: not the talk reqId
	conv := &recordWriter{}
	rx := bytes.Repeat([]byte{0xd5}, 640)
	msg := audioMessage(longSubHeader(len(rx), 5000), rx)
	binary.LittleEndian.PutUint32(msg[downlinkClockOffset:], 1_000_000)
	c.noteAudio(0, conv, msg, len(rx), true)

	tx := make([]byte, 700)
	for i := range tx {
		tx[i] = byte(i)
	}
	if err := c.SendAudio(tx); err != nil {
		t.Fatal(err)
	}
	if len(conv.msgs) != 3 {
		t.Fatalf("%d messages for 700 bytes, want 3 (320+320+60)", len(conv.msgs))
	}
	var got []byte
	var prev uint32
	for i, sealed := range conv.msgs {
		plain, err := open(c.mediaKey, sealed)
		if err != nil {
			t.Fatal(err)
		}
		h := func(off int) uint32 { return binary.LittleEndian.Uint32(plain[off:]) }
		if h(0) != mediaMagic || h(4) != 0x8003 || h(8) != codecMuLaw || h(0x10) != 1 ||
			h(0x0c) != 0 || h(0x14) != 0 || int(h(0x1c)) != len(plain)-uplinkHeaderLen {
			t.Fatalf("message %d: header %x", i, plain[:uplinkHeaderLen])
		}
		clock := h(0x18)
		if clock < 1_000_000 || clock > 1_000_000+1000 {
			t.Fatalf("message %d: clock %d not on the camera's clock", i, clock)
		}
		if i > 0 && clock-prev != 40 {
			t.Fatalf("message %d: clock step %d, want 40 ms", i, clock-prev)
		}
		prev = clock
		got = append(got, plain[uplinkHeaderLen:]...)
	}
	if !bytes.Equal(got, tx) {
		t.Fatal("payload not sent whole and in order")
	}
}

func TestAudioTemplateBelongsToItsMediaSession(t *testing.T) {
	c := talkClient()
	rx := bytes.Repeat([]byte{0xd5}, 640)
	msg := audioMessage(longSubHeader(len(rx), 1), rx)
	c.noteAudio(0, &recordWriter{}, msg, len(rx), true)
	if c.AudioTemplate() == nil {
		t.Fatal("no template after an audio message")
	}
	c.teardownMedia()
	if c.AudioTemplate() != nil {
		t.Fatal("template survived the media teardown")
	}
	c.mediaOpen, c.mediaKey = true, bytes.Repeat([]byte{7}, 16)
	c.noteAudio(0, &recordWriter{}, msg, len(rx), true) // late, generation 0
	if err := c.SendAudio([]byte{1}); !errors.Is(err, ErrNoAudioTemplate) {
		t.Fatalf("a closed session's audio was mirrored: err = %v", err)
	}
}

// The uplink clock advances 40 ms per message across calls, whatever the
// sending jitter, and starts over from the camera's clock after a pause.
func TestUplinkClockSteady(t *testing.T) {
	c := talkClient()
	conv := &recordWriter{}
	rx := bytes.Repeat([]byte{0xd5}, 640)
	msg := audioMessage(longSubHeader(len(rx), 1), rx)
	binary.LittleEndian.PutUint32(msg[downlinkClockOffset:], 5_000)
	c.noteAudio(0, conv, msg, len(rx), true)
	chunk := make([]byte, MaxAudioChunk)
	for _, pause := range []time.Duration{0, 55 * time.Millisecond, 10 * time.Millisecond, 70 * time.Millisecond} {
		time.Sleep(pause)
		c.noteAudio(0, conv, msg, len(rx), true) // camera audio keeps arriving
		if err := c.SendAudio(chunk); err != nil {
			t.Fatal(err)
		}
	}
	clock := func(i int) uint32 {
		plain, err := open(c.mediaKey, conv.msgs[i])
		if err != nil {
			t.Fatal(err)
		}
		return binary.LittleEndian.Uint32(plain[0x18:])
	}
	for i := 1; i < len(conv.msgs); i++ {
		if d := clock(i) - clock(i-1); d != 40 {
			t.Fatalf("message %d: clock step %d ms, want 40", i, d)
		}
	}
	time.Sleep(uplinkResync + 50*time.Millisecond)
	c.noteAudio(0, conv, msg, len(rx), true) // camera clock: 5000 just now
	if err := c.SendAudio(chunk); err != nil {
		t.Fatal(err)
	}
	if c := clock(len(conv.msgs) - 1); c > 5_000+100 {
		t.Fatalf("after a pause the clock is %d, want the camera's (~5000)", c)
	}
}

func TestPreviewPayload(t *testing.T) {
	if got := hex.EncodeToString(PreviewPayload(CtrlAudioStop)); got != "0000000005000000" {
		t.Fatalf("stop audio: %s", got)
	}
	if got := hex.EncodeToString(PreviewPayload(CtrlAudioStart)); got != "0000000004000000" {
		t.Fatalf("start audio: %s (the startup message sends 0000000004000000)", got)
	}
}
