package tuyalan

// Uplink audio ("talk", added by the ha-anjielo fork, see CHANGES.md).
//
// The format the Anjielo accepts: the uplink is NOT a mirror of the camera's
// own audio messages. Each message is a 32-byte header followed by G.711 mu-law,
// little-endian:
//
//	+0x00 0x12345678   magic (as on control messages)
//	+0x04 reqId        of the start-talk request that opened the talk channel
//	+0x08 0x85         codec: G.711 mu-law
//	+0x0c 0, +0x10 1, +0x14 0
//	+0x18 timestamp    ms, on the camera's own audio clock, +40 per message
//	+0x1c length       of the payload (320 = 40 ms at 8 kHz)
//
// sealed like every other message and written on the conversation the
// camera's audio arrives on, one message every 40 ms. Only start-talk /
// stop-talk (CtrlTalk) go with it on the control conversation.
//
// So SendAudio works only while the camera sends audio (after start-talk):
// that is where the conversation and the clock come from. Before the first
// audio message it returns ErrNoAudioTemplate and sends nothing.

import (
	"encoding/binary"
	"errors"
	"io"
	"time"
)

// MaxAudioChunk is the payload of one uplink message: 320 bytes of mu-law,
// 40 ms at 8 kHz.
const MaxAudioChunk = 320

const (
	uplinkHeaderLen = 32
	codecMuLaw      = 0x85
)

// ErrNoAudioTemplate: no audio message has arrived on the running media
// session yet, so there is no conversation or clock for the uplink.
var ErrNoAudioTemplate = errors.New("tuyalan: no camera audio received yet on this media session")

// audioTemplate is what the last received audio message tells about the
// uplink: the conversation it arrived on and the camera's audio clock.
type audioTemplate struct {
	gen    uint64
	conv   io.Writer
	clock  uint32    // ms, header offset 8 of the camera's audio message
	seenAt time.Time // when that message arrived

	// Uplink clock: set from the camera's clock on the first message, then
	// +40 ms per message (a clock recomputed per message
	// jitters, and the speaker plays choppy). Resynced after a pause.
	upClock  uint32
	upLast   time.Time
	upActive bool
}

// uplinkResync: after this long without uplink audio, the uplink clock is
// set again from the camera's clock.
const uplinkResync = 500 * time.Millisecond

// downlinkClockOffset is where the camera's audio messages carry their ms
// clock (checked: it advanced 266 s between two sessions 4 min 26 s apart).
const downlinkClockOffset = 8

// noteAudio records a received audio message of media generation gen.
func (c *Client) noteAudio(gen uint64, conv io.Writer, msg []byte, _ int, _ bool) {
	if len(msg) < downlinkClockOffset+4 {
		return
	}
	clock := binary.LittleEndian.Uint32(msg[downlinkClockOffset:])
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.mediaGen || c.closed {
		return // late message of a closed media session
	}
	t := c.audioTpl
	if t == nil || t.gen != gen || t.conv != conv {
		t = &audioTemplate{gen: gen, conv: conv} // new session: uplink clock starts over
		c.audioTpl = t
	}
	t.clock, t.seenAt = clock, time.Now()
}

// noteTalk records the reqId of a start-talk request: the uplink header
// carries it.
func (c *Client) noteTalk(reqID uint32, payload []byte) {
	if len(payload) == 8 && binary.LittleEndian.Uint32(payload[4:]) == 0 {
		c.mu.Lock()
		c.talkReqID = reqID
		c.mu.Unlock()
	}
}

// AudioTemplate returns the header the next uplink message would carry (with
// an empty payload), nil before the first audio message of the running
// media session. Diagnostic.
func (c *Client) AudioTemplate() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.audioTpl == nil || c.audioTpl.gen != c.mediaGen {
		return nil
	}
	return BuildUplinkAudio(c.talkReqID, c.audioTpl.clock, nil)
}

// SendAudio sends uplink G.711 mu-law (8 kHz mono) on the running media
// session, in messages of at most MaxAudioChunk bytes. Callers should pass
// MaxAudioChunk bytes every 40 ms.
func (c *Client) SendAudio(ulaw []byte) error {
	c.mu.Lock()
	t, key, open, gen, reqID := c.audioTpl, c.mediaKey, c.mediaOpen, c.mediaGen, c.talkReqID
	if !open || key == nil {
		c.mu.Unlock()
		return errors.New("tuyalan: no media session")
	}
	if t == nil || t.gen != gen {
		c.mu.Unlock()
		return ErrNoAudioTemplate
	}
	now := time.Now()
	if !t.upActive || now.Sub(t.upLast) > uplinkResync {
		t.upClock = t.clock + uint32(now.Sub(t.seenAt).Milliseconds())
		t.upActive = true
	}
	clock := t.upClock
	t.upClock += uint32(len(ulaw) / 8) // 8 samples per ms
	t.upLast = now
	conv := t.conv
	c.mu.Unlock()

	for len(ulaw) > 0 {
		n := min(len(ulaw), MaxAudioChunk)
		sealed, err := seal(key, BuildUplinkAudio(reqID, clock, ulaw[:n]))
		if err != nil {
			return err
		}
		if _, err := conv.Write(sealed); err != nil {
			return err
		}
		clock += uint32(n / 8) // 8 samples per ms
		ulaw = ulaw[n:]
	}
	return nil
}

// BuildUplinkAudio renders one uplink audio message (cleartext).
func BuildUplinkAudio(reqID, clockMs uint32, ulaw []byte) []byte {
	msg := make([]byte, uplinkHeaderLen+len(ulaw))
	binary.LittleEndian.PutUint32(msg[0x00:], mediaMagic)
	binary.LittleEndian.PutUint32(msg[0x04:], reqID)
	binary.LittleEndian.PutUint32(msg[0x08:], codecMuLaw)
	binary.LittleEndian.PutUint32(msg[0x10:], 1)
	binary.LittleEndian.PutUint32(msg[0x18:], clockMs)
	binary.LittleEndian.PutUint32(msg[0x1c:], uint32(len(ulaw)))
	copy(msg[uplinkHeaderLen:], ulaw)
	return msg
}
