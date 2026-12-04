package tuyalan

// Split mode (added by the ha-anjielo fork, see CHANGES.md): control and
// media over ONE 6668 session, for cameras that accept a single local
// session. Connect once, then start and stop the preview as often as needed.
//
//   StartControl  connect + keepAlive + watchControl, no media. Data points
//                 (SetDPS / QueryDPS / OnDPS) work from here on.
//   OpenMedia     offer/answer/ICE/login/stream under a media context of its
//                 own. The answer arrives through watchControl, which stays
//                 the only reader of the session (no concurrent Recv).
//   CloseMedia    ends the media, keeps the session. With
//                 SendDisconnectOnClose it first sends a 302 disconnect for
//                 the media session, which releases the stream.

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"
)

var (
	// ErrNotSplit is returned by OpenMedia/CloseMedia on a client that was
	// not started with StartControl.
	ErrNotSplit = errors.New("tuyalan: client not started with StartControl")
	// ErrMediaOpen is returned by OpenMedia while a media session runs.
	ErrMediaOpen = errors.New("tuyalan: media already open")
)

// StartControl opens the 6668 session and keeps it alive, without media.
// ctx bounds the handshake only. On error everything opened is closed.
func (c *Client) StartControl(ctx context.Context) (err error) {
	if c.Signaller != nil {
		return errors.New("tuyalan: StartControl is LAN only")
	}
	if len(c.Hosts) == 0 {
		return errors.New("tuyalan: no address for the camera")
	}
	defer func() {
		if err != nil {
			c.Close()
		}
	}()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()

	session, err := c.connect(ctx)
	if err != nil {
		return err
	}
	if err := c.adopt(func() { c.session = session; c.split = true }, session.Close); err != nil {
		return err
	}
	life, err := c.lifeContext()
	if err != nil {
		return err
	}
	go c.keepAlive(life)
	go c.watchControl(life)
	return nil
}

// MediaOpen reports whether a media session is running.
func (c *Client) MediaOpen() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mediaOpen
}

// OpenMedia starts a preview on the running control session. It returns once
// the camera accepted the login; frames follow through the callbacks given to
// NewClient. ctx bounds the setup only.
func (c *Client) OpenMedia(ctx context.Context) (err error) {
	c.mediaMu.Lock()
	defer c.mediaMu.Unlock()

	c.mu.Lock()
	session, life, split, closed, open := c.session, c.life, c.split, c.closed, c.mediaOpen
	c.mu.Unlock()
	switch {
	case !split:
		return ErrNotSplit
	case closed || session == nil || life == nil:
		return ErrNoSession
	case open:
		return ErrMediaOpen
	}

	mctx, cancel := context.WithCancel(life)
	c.mu.Lock()
	c.stopMedia = cancel
	gen := c.mediaGen
	c.mu.Unlock()
	defer func() {
		if err != nil {
			c.clearSignalWait()
			c.teardownMedia()
		}
	}()

	cameraIP := session.RemoteAddr().(*net.TCPAddr).IP
	hostIP, err := localAddrFor(&net.UDPAddr{IP: cameraIP, Port: Port})
	if err != nil {
		return err
	}
	sock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: hostIP})
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.sock = sock
	c.mu.Unlock()

	local, err := newICECreds()
	if err != nil {
		return err
	}
	offer, err := NewOffer(c.UID, c.DeviceID, local.Ufrag, local.Pwd)
	if err != nil {
		return err
	}
	offer.StreamType = c.StreamType
	sigCh := make(chan *SignalFrame, 16)
	c.mu.Lock()
	c.sessionID, c.offer = offer.SessionID, offer
	c.mu.Unlock()
	c.sigMu.Lock()
	c.sigCh = sigCh
	c.sigMu.Unlock()

	port := sock.LocalAddr().(*net.UDPAddr).Port
	if err := offer.SendOffer(session); err != nil {
		return fmt.Errorf("tuyalan: send offer: %w", err)
	}
	if err := offer.SendCandidate(session, hostCandidate(hostIP, port)); err != nil {
		return fmt.Errorf("tuyalan: send candidate: %w", err)
	}

	next := func(wait time.Duration) (*SignalFrame, error) {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case f := <-sigCh:
			return f, nil
		case <-t.C:
			return nil, fmt.Errorf("%w within %s", ErrNoSignal, wait)
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-mctx.Done():
			return nil, ErrNoSession
		}
	}
	remote, aesKey, peer, err := c.collectAnswer(ctx, cameraIP, next)
	c.clearSignalWait()
	if err != nil {
		return err
	}
	debugf("tuyalan: %s answered (split), ICE peer %s", c.DeviceID, peer)

	iceCtx, iceCancel := context.WithTimeout(ctx, iceTimeout)
	defer iceCancel()
	if peer, err = c.connectICE(iceCtx, sock, peer, cameraIP, local, remote); err != nil {
		return fmt.Errorf("tuyalan: ice: %w", err)
	}

	router := newPacketRouter(sock, peer, aesKey, local)
	control, err := newKCP(router, convControl, peer)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.router, c.stream = router, control
	c.mu.Unlock()
	if err := c.login(ctx, aesKey); err != nil {
		return fmt.Errorf("tuyalan: media login: %w", err)
	}

	c.mu.Lock()
	if c.closed || gen != c.mediaGen {
		c.mu.Unlock()
		return ErrNoSession
	}
	c.mediaOpen = true
	c.mediaKey = aesKey
	c.epoch = time.Now()
	c.markMedia()
	c.mu.Unlock()
	fail := func(err error) { c.failMedia(gen, err) }
	go c.attachMedia(mctx, router, peer, aesKey, gen, fail)
	go c.drainControlSplit(mctx, control, aesKey)
	return nil
}

// drainControlSplit is drainControl that also hands each decrypted control
// message to OnControlMessage.
func (c *Client) drainControlSplit(ctx context.Context, control interface {
	SetReadDeadline(time.Time) error
	Read([]byte) (int, error)
}, aesKey []byte) {
	buf := make([]byte, maxKCPMessage)
	for ctx.Err() == nil {
		if err := control.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			return
		}
		n, err := control.Read(buf)
		if err != nil {
			if isTimeout(err) {
				continue
			}
			return
		}
		if c.OnControl != nil {
			c.OnControl(n)
		}
		if c.OnControlMessage != nil {
			if plain, err := open(aesKey, buf[:n]); err == nil {
				c.OnControlMessage(plain)
			}
		}
	}
}

// Media control messages (conv 0), cleartext layout on the Anjielo
// intercom, little-endian:
// magic 0x12345678 | reqId | flag (0 request, 1 answer) | cmd | len | payload.
const (
	CtrlGetAudioParams = 0x00000002
	// CtrlTalk opens or closes the talk channel; on the Anjielo it is also
	// what makes the camera send its microphone audio outside a call.
	// Payload: channel u32, op u32 (0 = start, 1 = stop); always 8 bytes.
	// A start never followed by a stop left the camera refusing video to
	// later sessions until another client cleared it.
	CtrlTalk = 0x00000008
	// CtrlStartTalk is CtrlTalk, kept for callers that only open it.
	CtrlStartTalk = CtrlTalk
	// CtrlAudioStart / CtrlAudioStop open and close the live audio stream
	// (high 6, low 4 / 5); the payload is channel u32 then the low command
	// again (PreviewPayload).
	// The video stream (high 6, low 0 / 3) is left alone.
	CtrlAudioStart = 0x00040006
	CtrlAudioStop  = 0x00050006
)

// PreviewPayload is the payload of a live-stream command (high 6) for
// channel 0: the channel, then the command's low half.
func PreviewPayload(cmd uint32) []byte {
	p := make([]byte, 8)
	binary.LittleEndian.PutUint32(p[4:], cmd>>16)
	return p
}

// TalkPayload is the CtrlTalk payload for channel 0: start or stop.
func TalkPayload(stop bool) []byte {
	p := make([]byte, 8)
	if stop {
		binary.LittleEndian.PutUint32(p[4:], 1)
	}
	return p
}

// SendMediaControl sends one control message on the running media session
// and returns its reqId (the camera echoes it in its answer, delivered to
// OnControlMessage).
func (c *Client) SendMediaControl(cmd uint32, payload []byte) (uint32, error) {
	c.mu.Lock()
	stream, key, open := c.stream, c.mediaKey, c.mediaOpen
	c.ctrlReqID++
	reqID := 0x8000 + c.ctrlReqID
	c.mu.Unlock()
	if !open || stream == nil || key == nil {
		return 0, errors.New("tuyalan: no media session")
	}
	if cmd == CtrlTalk {
		c.noteTalk(reqID, payload)
	}
	sealed, err := seal(key, BuildMediaControl(reqID, cmd, payload))
	if err != nil {
		return 0, err
	}
	_, err = stream.Write(sealed)
	return reqID, err
}

// BuildMediaControl renders a cleartext control message.
func BuildMediaControl(reqID, cmd uint32, payload []byte) []byte {
	msg := make([]byte, 20+len(payload))
	binary.LittleEndian.PutUint32(msg[0:], mediaMagic)
	binary.LittleEndian.PutUint32(msg[4:], reqID)
	binary.LittleEndian.PutUint32(msg[12:], cmd)
	binary.LittleEndian.PutUint32(msg[16:], uint32(len(payload)))
	copy(msg[20:], payload)
	return msg
}

// ParseMediaControl reads a control message; ok is false for anything else.
func ParseMediaControl(plain []byte) (reqID, flag, cmd uint32, payload []byte, ok bool) {
	if len(plain) < 20 || binary.LittleEndian.Uint32(plain) != mediaMagic {
		return 0, 0, 0, nil, false
	}
	n := binary.LittleEndian.Uint32(plain[16:])
	if int(n) > len(plain)-20 {
		n = uint32(len(plain) - 20)
	}
	return binary.LittleEndian.Uint32(plain[4:]), binary.LittleEndian.Uint32(plain[8:]),
		binary.LittleEndian.Uint32(plain[12:]), plain[20 : 20+n], true
}

// CloseMedia ends the running preview and keeps the control session. It is
// a no-op without media.
func (c *Client) CloseMedia() error {
	c.mediaMu.Lock()
	defer c.mediaMu.Unlock()
	c.mu.Lock()
	open, session, offer := c.mediaOpen, c.session, c.offer
	c.mu.Unlock()
	if !open {
		return nil
	}
	if !c.SendDisconnectOnClose || session == nil || offer == nil {
		c.teardownMedia()
		return nil
	}
	// A 302 disconnect for our media session releases the stream. The camera
	// answers with a disconnect of its own (close_reason 5) for the same
	// session; without it (sockets torn down only) it keeps the stream bound
	// to the dead session for ~23 s (close_reason 6) and a new preview gets
	// no media.
	ack := make(chan struct{}, 1)
	c.sigMu.Lock()
	c.closingID, c.closeAck = offer.SessionID, ack
	c.sigMu.Unlock()
	defer func() {
		c.sigMu.Lock()
		c.closingID, c.closeAck = "", nil
		c.sigMu.Unlock()
	}()
	if err := sendDisconnect(session, offer); err != nil {
		c.teardownMedia()
		return fmt.Errorf("tuyalan: send disconnect: %w", err)
	}
	t := time.NewTimer(CloseAckTimeout)
	defer t.Stop()
	var err error
	select {
	case <-ack:
	case <-t.C:
		err = ErrCloseNotAcked
	}
	c.teardownMedia()
	return err
}

// CloseAckTimeout bounds CloseMedia's wait for the camera to confirm the
// disconnect.
var CloseAckTimeout = 3 * time.Second

// ErrCloseNotAcked: the camera did not confirm the disconnect in time. The
// media is torn down anyway; the next preview may get no video for a while.
var ErrCloseNotAcked = errors.New("tuyalan: camera did not confirm the media disconnect")

func sendDisconnect(s *Session, o *Offer) error {
	body, err := json.Marshal(o.DisconnectFrame())
	if err != nil {
		return err
	}
	return s.Send(CmdIPCLan302, o.IV, body)
}

// teardownMedia cancels the media context and closes its sockets. The caller
// holds mediaMu (or is the failing OpenMedia).
func (c *Client) teardownMedia() {
	c.mu.Lock()
	if c.stopMedia != nil {
		c.stopMedia()
		c.stopMedia = nil
	}
	stream, media, sock := c.stream, c.media, c.sock
	c.stream, c.media, c.sock, c.router = nil, nil, nil, nil
	c.mediaKey = nil
	c.audioTpl = nil
	c.mediaOpen = false
	c.mediaGen++
	c.mu.Unlock()
	if stream != nil {
		stream.Close()
	}
	for _, m := range media {
		m.Close()
	}
	if sock != nil {
		sock.Close() // also ends the router's reader
	}
}

// failMedia ends media generation gen (camera disconnect, idle) without
// touching the control session, and tells OnMediaEnd.
func (c *Client) failMedia(gen uint64, err error) {
	c.mediaMu.Lock()
	c.mu.Lock()
	current := gen == c.mediaGen && c.mediaOpen && !c.closed
	c.mu.Unlock()
	if current {
		c.teardownMedia()
	}
	c.mediaMu.Unlock()
	if current && c.OnMediaEnd != nil {
		c.OnMediaEnd(err)
	}
}

func (c *Client) clearSignalWait() {
	c.sigMu.Lock()
	c.sigCh = nil
	c.sigMu.Unlock()
}

// routeSignal is watchControl's 302 branch in split mode: frames go to an
// OpenMedia waiting for its answer; a disconnect for the running media ends
// the media only.
func (c *Client) routeSignal(frame *SignalFrame) {
	if frame == nil {
		return // acknowledgement, not JSON
	}
	c.sigMu.Lock()
	ch := c.sigCh
	if frame.Header.Type == TypeDisconnect && c.closeAck != nil && frame.Header.SessionID == c.closingID {
		select {
		case c.closeAck <- struct{}{}:
		default:
		}
		c.sigMu.Unlock()
		return
	}
	c.sigMu.Unlock()
	if ch != nil {
		select {
		case ch <- frame:
		default:
			debugf("tuyalan: %s signal queue full, dropped a %s", c.DeviceID, frame.Header.Type)
		}
		return
	}
	if frame.Header.Type != TypeDisconnect {
		return
	}
	c.mu.Lock()
	ours, open, gen := c.sessionID, c.mediaOpen, c.mediaGen
	c.mu.Unlock()
	ends, foreign := endsSession(frame, ours)
	if !open || foreign || !ends {
		debugf("tuyalan: %s ignored a disconnect for session %s (ours %s, media open %t)", c.DeviceID, frame.Header.SessionID, ours, open)
		return
	}
	go c.failMedia(gen, ErrCameraEnded)
}
