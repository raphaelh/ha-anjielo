package main

import (
	"bytes"
	"context"
	"errors"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	rbase "github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/g711"
	"github.com/pion/rtp"
)

// Uplink audio goes to the speaker only while a call (start-talk) is held by
// an audio consumer; otherwise it is dropped, never sent.
func TestMediaSendAudioOnlyDuringTalk(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	src.audio = true
	ctx := context.Background()
	chunk := bytes.Repeat([]byte{0x55}, 160)

	if err := m.SendAudio(chunk); !errors.Is(err, errNotTalking) {
		t.Fatalf("no media: err = %v", err)
	}
	v, err := m.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SendAudio(chunk); !errors.Is(err, errNotTalking) {
		t.Fatalf("video only (no call): err = %v", err)
	}
	a, err := m.AcquireAudio(ctx)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for src.heard() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("uplink never accepted after start-talk")
		}
		_ = m.SendAudio(chunk) // dropped until the device sends audio of its own
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // let the queue drain
	heard := src.heard()
	if heard%320 != 0 {
		t.Fatalf("speaker got %d bytes, not whole 40 ms messages", heard)
	}
	m.Release(a) // call over, video stays
	time.Sleep(50 * time.Millisecond)
	if err := m.SendAudio(chunk); !errors.Is(err, errNotTalking) {
		t.Fatalf("after the call: err = %v", err)
	}
	if src.heard() != heard {
		t.Fatal("audio reached the speaker after the call ended")
	}
	m.Release(v)
	st := m.Status()
	if st["tx_bytes"].(int64) != int64(heard) || st["tx_dropped"].(int64) < 3 {
		t.Fatalf("status counters: %v", st)
	}
}

func rtspClient(t *testing.T, addr string, backchannel bool) (*gortsplib.Client, *description.Session) {
	t.Helper()
	u, err := rbase.ParseURL("rtsp://" + addr + "/anjielo")
	if err != nil {
		t.Fatal(err)
	}
	tcp := gortsplib.ProtocolTCP
	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host, Protocol: &tcp, RequestBackChannels: backchannel}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	desc, _, err := c.Describe(u)
	if err != nil {
		c.Close()
		t.Fatal(err)
	}
	return c, desc
}

// ONVIF backchannel on /anjielo: hidden from clients that do not ask for it
// (Home Assistant), offered as PCMA 8 kHz to those that do (go2rtc), and what
// they send reaches the speaker while they play the stream.
func TestRTSPBackChannelToSpeaker(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	src.audio = true
	m.Linger = 300 * time.Millisecond
	addr := freePort(t)
	rs, err := newRTSPServer(m, addr, "")
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()

	plain, desc := rtspClient(t, addr, false)
	plain.Close()
	if hasBackChannel(desc.Medias) || len(desc.Medias) != 2 {
		t.Fatalf("plain client sees %d medias (backchannel %t), want video+audio only", len(desc.Medias), hasBackChannel(desc.Medias))
	}

	c, desc := rtspClient(t, addr, true)
	defer c.Close()
	var back *description.Media
	var g711 *format.G711
	for _, md := range desc.Medias {
		if md.IsBackChannel {
			back = md
			g711, _ = md.Formats[0].(*format.G711)
		}
	}
	if back == nil || g711 == nil || g711.MULaw || g711.SampleRate != 8000 || g711.ChannelCount != 1 {
		t.Fatalf("no PCMA 8 kHz mono backchannel offered: %+v", desc.Medias)
	}
	if err := c.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Play(nil); err != nil {
		t.Fatal(err)
	}

	voice := bytes.Repeat([]byte{0x2a}, 160) // 20 ms of A-law per packet, as go2rtc sends
	seq := uint16(0)
	deadline := time.Now().Add(3 * time.Second)
	for src.heard() < 10*len(voice) {
		if time.Now().After(deadline) {
			t.Fatalf("speaker got %d bytes", src.heard())
		}
		seq++
		pkt := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 8, SequenceNumber: seq,
			Timestamp: uint32(seq) * 160, SSRC: 1}, Payload: voice}
		if err := c.WritePacketRTP(back, pkt); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if src.talkOn.Load() < 1 {
		t.Fatal("talk without start-talk")
	}
	src.mu.Lock()
	want := alawToUlaw([]byte{0x2a})[0] // the speaker gets mu-law
	ok := bytes.Count(src.speaker, []byte{want}) == len(src.speaker) && len(src.speaker)%320 == 0
	src.mu.Unlock()
	if !ok {
		t.Fatal("speaker audio altered")
	}
	c.Close()
	waitClosed(t, m)
	if src.talkOff.Load() < 1 {
		t.Fatal("call not ended (no stop-talk) after the talking client left")
	}
}

// A device that takes uplink audio slower than real time must never block
// SendAudio (its caller is the RTSP connection reader): late audio is dropped.
func TestMediaSendAudioNeverBlocks(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	src.audio = true
	src.txBlock = make(chan struct{})
	defer close(src.txBlock)
	ctx := context.Background()
	v, err := m.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Release(v)
	a, err := m.AcquireAudio(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Release(a)
	deadline := time.Now().Add(2 * time.Second)
	for !src.talking.Load() {
		if time.Now().After(deadline) {
			t.Fatal("no start-talk")
		}
		time.Sleep(10 * time.Millisecond)
	}
	chunk := bytes.Repeat([]byte{0x55}, 160)
	start := time.Now()
	var behind int
	for range 200 { // 4 s of audio, the device takes none of it
		if errors.Is(m.SendAudio(chunk), errTxBehind) {
			behind++
		}
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("SendAudio blocked for %s", d)
	}
	if behind < 200-txQueue-3 { // the loop holds up to 2 packets (one 40 ms message)
		t.Fatalf("only %d packets dropped as behind", behind)
	}
}

// Regression: the device took the uplink slower
// than real time, SendAudio blocked the RTSP connection reader, the talking
// client's departure went unnoticed and the call stayed open. The call must
// end when the client leaves, whatever the speaker path does.
func TestRTSPTalkClientLeavesWhileSpeakerStalls(t *testing.T) {
	m, src := newFakeMedia(synthNALs())
	src.audio = true
	src.txBlock = make(chan struct{}) // the device acknowledges nothing
	defer close(src.txBlock)
	m.Linger = 300 * time.Millisecond
	addr := freePort(t)
	rs, err := newRTSPServer(m, addr, "")
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()

	c, desc := rtspClient(t, addr, true)
	var back *description.Media
	for _, md := range desc.Medias {
		if md.IsBackChannel {
			back = md
		}
	}
	if err := c.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Play(nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !src.talking.Load() {
		if time.Now().After(deadline) {
			t.Fatal("no start-talk")
		}
		time.Sleep(10 * time.Millisecond)
	}
	voice := bytes.Repeat([]byte{0x2a}, 160)
	for seq := range uint16(150) { // 3 s of audio, sent at once
		pkt := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 8, SequenceNumber: seq,
			Timestamp: uint32(seq) * 160, SSRC: 1}, Payload: voice}
		if err := c.WritePacketRTP(back, pkt); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(200 * time.Millisecond)
	c.Close()
	waitClosed(t, m)
	if src.talkOff.Load() < 1 {
		t.Fatal("call not ended (no stop-talk) after the talking client left")
	}
}

// A-law silence/levels map to the same mu-law levels (G.711 round trip).
func TestAlawToUlaw(t *testing.T) {
	pcm := make([]byte, 2*160)
	for i := 0; i < 160; i++ {
		v := int16(8000 * math.Sin(2*math.Pi*440*float64(i)/8000))
		pcm[2*i], pcm[2*i+1] = byte(uint16(v)>>8), byte(v)
	}
	alaw, _ := g711.Alaw(pcm).Marshal()
	ulaw := alawToUlaw(alaw)
	if len(ulaw) != len(alaw) {
		t.Fatalf("%d bytes from %d", len(ulaw), len(alaw))
	}
	var back g711.Mulaw
	back.Unmarshal(ulaw)
	for i := 0; i < 160; i++ {
		a := int16(uint16(pcm[2*i])<<8 | uint16(pcm[2*i+1]))
		b := int16(uint16(back[2*i])<<8 | uint16(back[2*i+1]))
		if d := int(a) - int(b); d > 300 || d < -300 {
			t.Fatalf("sample %d: %d -> %d", i, a, b)
		}
	}
}

// Push-to-talk path: the stream plays without a call; voice on the backchannel
// opens it (start-talk) and reaches the speaker; silence closes it after
// pttIdle while the stream keeps playing; voice opens it again.
func TestRTSPPushToTalk(t *testing.T) {
	old := pttIdle
	pttIdle = 300 * time.Millisecond
	defer func() { pttIdle = old }()
	m, src := newFakeMedia(synthNALs())
	src.audio = true
	m.Linger = 300 * time.Millisecond
	addr := freePort(t)
	rs, err := newRTSPServer(m, addr, "")
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()

	u, err := rbase.ParseURL("rtsp://" + addr + "/" + rtspPathTalk)
	if err != nil {
		t.Fatal(err)
	}
	tcp := gortsplib.ProtocolTCP
	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host, Protocol: &tcp, RequestBackChannels: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	desc, _, err := c.Describe(u)
	if err != nil {
		t.Fatal(err)
	}
	var back *description.Media
	for _, md := range desc.Medias {
		if md.IsBackChannel {
			back = md
		}
	}
	if back == nil {
		t.Fatal("no backchannel offered on the push-to-talk path")
	}
	if err := c.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		t.Fatal(err)
	}
	var videoPkts atomic.Int64
	c.OnPacketRTPAny(func(md *description.Media, _ format.Format, _ *rtp.Packet) {
		if md.Type == description.MediaTypeVideo {
			videoPkts.Add(1)
		}
	})
	if _, err := c.Play(nil); err != nil {
		t.Fatal(err)
	}

	time.Sleep(500 * time.Millisecond)
	if videoPkts.Load() == 0 {
		t.Fatal("no video before talking")
	}
	if src.talkOn.Load() != 0 {
		t.Fatal("call opened without voice")
	}

	voice := bytes.Repeat([]byte{0x2a}, 160)
	seq := uint16(0)
	speak := func(d time.Duration) {
		for end := time.Now().Add(d); time.Now().Before(end); {
			seq++
			pkt := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 8, SequenceNumber: seq,
				Timestamp: uint32(seq) * 160, SSRC: 1}, Payload: voice}
			if err := c.WritePacketRTP(back, pkt); err != nil {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); !ok(); {
			if time.Now().After(deadline) {
				t.Fatalf("timeout: %s", what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	speak(time.Second)
	if src.talkOn.Load() != 1 || src.heard() == 0 {
		t.Fatalf("voice: talkOn=%d heard=%d", src.talkOn.Load(), src.heard())
	}
	waitFor("call closed after silence", func() bool { return src.talkOff.Load() >= 1 })
	before := videoPkts.Load()
	time.Sleep(200 * time.Millisecond)
	if videoPkts.Load() == before {
		t.Fatal("video stopped with the call")
	}

	speak(500 * time.Millisecond)
	waitFor("call opened again", func() bool { return src.talkOn.Load() >= 2 })
	c.Close()
	waitClosed(t, m)
	if src.talkOff.Load() < 2 {
		t.Fatalf("call not closed when the client left: off=%d", src.talkOff.Load())
	}
}

// The client ends the call (POST /api/talk/end): stop-talk at once, though
// microphone packets keep coming and pttIdle is long; they do not reopen it
// during pttHold; the stream goes on.
func TestRTSPEndCalls(t *testing.T) {
	oldIdle, oldHold := pttIdle, pttHold
	pttIdle, pttHold = 10*time.Second, 600*time.Millisecond
	defer func() { pttIdle, pttHold = oldIdle, oldHold }()
	m, src := newFakeMedia(synthNALs())
	src.audio = true
	m.Linger = 300 * time.Millisecond
	addr := freePort(t)
	rs, err := newRTSPServer(m, addr, "")
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	if rs.EndCalls() != 0 {
		t.Fatal("a call ended while none was running")
	}

	u, _ := rbase.ParseURL("rtsp://" + addr + "/" + rtspPathTalk)
	tcp := gortsplib.ProtocolTCP
	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host, Protocol: &tcp, RequestBackChannels: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	desc, _, err := c.Describe(u)
	if err != nil {
		t.Fatal(err)
	}
	var back *description.Media
	for _, md := range desc.Medias {
		if md.IsBackChannel {
			back = md
		}
	}
	if err := c.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		t.Fatal(err)
	}
	var videoPkts atomic.Int64
	c.OnPacketRTPAny(func(md *description.Media, _ format.Format, _ *rtp.Packet) {
		if md.Type == description.MediaTypeVideo {
			videoPkts.Add(1)
		}
	})
	if _, err := c.Play(nil); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { // the microphone sends all along, silence included
		defer close(done)
		voice := bytes.Repeat([]byte{0x2a}, 160)
		for seq := uint16(1); ; seq++ {
			select {
			case <-stop:
				return
			default:
			}
			_ = c.WritePacketRTP(back, &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 8,
				SequenceNumber: seq, Timestamp: uint32(seq) * 160, SSRC: 1}, Payload: voice})
			time.Sleep(20 * time.Millisecond)
		}
	}()
	defer func() { close(stop); <-done }()
	waitTrue := func(what string, d time.Duration, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(d); !ok(); {
			if time.Now().After(deadline) {
				t.Fatalf("timeout: %s", what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitTrue("call opened", 3*time.Second, func() bool { return src.talkOn.Load() == 1 })
	time.Sleep(200 * time.Millisecond)

	if n := rs.EndCalls(); n != 1 {
		t.Fatalf("EndCalls ended %d calls, want 1", n)
	}
	waitTrue("stop-talk at once", 300*time.Millisecond, func() bool { return src.talkOff.Load() == 1 })
	time.Sleep(pttHold / 2)
	if src.talkOn.Load() != 1 {
		t.Fatal("packets in flight opened the call again during the hold")
	}
	before := videoPkts.Load()
	time.Sleep(200 * time.Millisecond)
	if videoPkts.Load() == before {
		t.Fatal("video stopped with the call")
	}
	// After the hold, voice opens a call again (Talk pressed anew).
	waitTrue("call opened again after the hold", 3*time.Second, func() bool { return src.talkOn.Load() == 2 })
}
