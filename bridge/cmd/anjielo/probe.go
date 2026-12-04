package main

// Frame probe (DP_PROBE=1 or log_level debug): logs what the intercom sends
// that the bridge does not act on, to find a sign that someone is using the
// indoor monitor ("monitor" / "answer"). Data points are logged by HandleDPS;
// this covers the rest: other commands on the 6668 session, 302 signalling
// frames, the media control conversation and unknown media messages.
// The traces can include session ids and network addresses: review them
// before sharing a log.

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"
	"unicode/utf8"

	tuyalan "github.com/luukvisser/tuya-lan"
)

// attachProbe sets the diagnostic hooks of c. Unknown media messages are
// logged at most once a second per command (the others are counted).
func attachProbe(c *tuyalan.Client) {
	media := newLogLimiter(time.Second)
	c.OnUnhandled = func(cmd uint32, payload []byte, _ time.Time) {
		slog.Info(fmt.Sprintf("[PROBE] 6668 cmd %d (0x%x) %dB: %s", cmd, cmd, len(payload), bytesPreview(payload)))
	}
	c.OnSignal = func(f *tuyalan.SignalFrame, raw []byte, _ time.Time) {
		h := f.Header
		args := []any{"from", h.From, "to", h.To, "session", h.SessionID, "path", h.Path,
			"sdp", len(f.Msg.SDP), "candidate", f.Msg.Candidate, "bytes", len(raw)}
		// close_reason: 5 = answer to our 302, 6 = the intercom dropped a dead
		// session itself (a "phantom" session that never sent a picture).
		if reason, local, ok := disconnectReason(raw); ok {
			args = append(args, "close_reason", reason, "close_reason_local", local)
		}
		slog.Info(fmt.Sprintf("[PROBE] 302 %s", h.Type), args...)
	}
	c.OnControlMessage = func(plain []byte) {
		slog.Info(fmt.Sprintf("[PROBE] media control %dB: %s", len(plain), bytesPreview(plain)))
	}
	c.OnMediaOther = func(cmd uint32, payload []byte) {
		media.Info(fmt.Sprintf("media-%x", cmd),
			fmt.Sprintf("[PROBE] media cmd 0x%08x %dB: %s", cmd, len(payload), bytesPreview(payload)))
	}
}

// disconnectReason reads the close reasons of a 302 disconnect frame (raw =
// its JSON body); ok is false for any other frame.
func disconnectReason(raw []byte) (reason, local int, ok bool) {
	var f tuyalan.DisconnectFrame
	if json.Unmarshal(raw, &f) != nil || f.Header.Type != tuyalan.TypeDisconnect {
		return 0, 0, false
	}
	return f.Msg.CloseReason, f.Msg.CloseReasonLocal, true
}

// bytesPreview shows a payload as text when it reads as text (JSON, mostly),
// otherwise as hex; long ones are cut.
func bytesPreview(b []byte) string {
	if len(b) == 0 {
		return "(empty)"
	}
	if utf8.Valid(b) && printable(b) {
		return truncRunes(string(b), 300)
	}
	head := b
	if len(head) > 64 {
		head = head[:64]
	}
	s := hex.EncodeToString(head)
	if len(b) > 64 {
		s += "…"
	}
	return "hex " + s
}

func printable(b []byte) bool {
	for _, r := range string(b) {
		if r < 0x20 && r != '\n' && r != '\r' && r != '\t' {
			return false
		}
	}
	return true
}
