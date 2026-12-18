package main

// Device loop: a single session on port 6668 (StartControl), held
// permanently, with reconnection backoff from 2 s to 60 s. Media
// (OpenMedia/CloseMedia) runs on top of that same session.

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	tuyalan "github.com/luukvisser/tuya-lan"
)

type Device struct {
	cfg *Config
	h   *Handler

	mu       sync.Mutex
	client   *tuyalan.Client // current session, nil while disconnected
	kick     func()          // ends the current session (ResetSession)
	txLogged bool            // uplink header logged for this media session
	wake     chan struct{}   // Wake: cut the reconnection pause short
	lastWake time.Time       // last accepted Wake (rate limit)

	// Media callbacks; nil = stream discarded.
	OnFrame func(*tuyalan.VideoFrame)
	OnAudio func(*tuyalan.AudioFrame)
	// OnMediaEnd: the device (or the idle timeout) ended the media;
	// OnSessionEnd: the 6668 session is lost (and the media with it).
	OnMediaEnd   func(error)
	OnSessionEnd func()
}

var errNoSession = errors.New("intercom disconnected")

// OpenMedia / CloseMedia implement mediaSource on the current session.
func (d *Device) OpenMedia(ctx context.Context) error {
	c := d.Client()
	if c == nil {
		return errNoSession
	}
	d.mu.Lock()
	d.txLogged = false
	d.mu.Unlock()
	return c.OpenMedia(ctx)
}

// SendAudio sends uplink A-law to the intercom speaker on the current media
// session (app format: mu-law, 40 ms messages).
func (d *Device) SendAudio(alaw []byte) error {
	c := d.Client()
	if c == nil {
		return errNoSession
	}
	if err := c.SendAudio(alaw); err != nil {
		return err
	}
	d.mu.Lock()
	first := !d.txLogged
	d.txLogged = true
	d.mu.Unlock()
	if first {
		slog.Info("talk: speaker audio flowing", "uplink_header", hex.EncodeToString(c.AudioTemplate()))
	}
	return nil
}

// Talk sends start-talk / stop-talk on the current media session.
func (d *Device) Talk(on bool) error {
	c := d.Client()
	if c == nil {
		return errNoSession
	}
	_, err := c.SendMediaControl(tuyalan.CtrlTalk, tuyalan.TalkPayload(!on))
	return err
}

// errReset: the session was dropped on purpose (ResetSession).
var errReset = errors.New("session reset")

// ResetSession drops the whole intercom session (control and media); Run
// reconnects it at once, as after a lost connection.
func (d *Device) ResetSession(reason string) {
	d.mu.Lock()
	kick := d.kick
	d.mu.Unlock()
	if kick != nil {
		slog.Info("Resetting the intercom session", "reason", reason)
		kick()
	}
}

func (d *Device) CloseMedia() error {
	c := d.Client()
	if c == nil {
		return nil
	}
	return c.CloseMedia()
}

func NewDevice(cfg *Config, h *Handler) *Device {
	d := &Device{cfg: cfg, h: h, wake: make(chan struct{}, 1)}
	h.setDP = d.SetDP
	h.writeDP = d.SetDPSync
	return d
}

// SetDPSync sends a DP command on the current session and waits for the
// intercom's acknowledgement (errNoSession while disconnected).
func (d *Device) SetDPSync(ctx context.Context, dp string, value any) error {
	c := d.Client()
	if c == nil {
		return errNoSession
	}
	slog.Info(fmt.Sprintf("Sending DP %s = %#v", dp, value))
	if err := c.SetDPS(ctx, map[string]any{dp: value}); err != nil {
		if errors.Is(err, tuyalan.ErrNoSession) {
			return errNoSession
		}
		return err
	}
	return nil
}

// Client returns the current session (nil if disconnected).
func (d *Device) Client() *tuyalan.Client {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.client
}

// SetDP sends a DP command on the current session. It does not wait for the
// acknowledgement, which is only logged.
func (d *Device) SetDP(dp string, value any) {
	c := d.Client()
	if c == nil {
		slog.Warn("Command dropped: intercom disconnected", "dp", dp, "value", value)
		return
	}
	slog.Info(fmt.Sprintf("Sending DP %s = %#v", dp, value))
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.SetDPS(ctx, map[string]any{dp: value}); err != nil {
			slog.Warn("SetDPS not acknowledged", "dp", dp, "err", err)
		}
	}()
}

// wakeMinGap: at most one Wake per this long (a connection attempt can take
// up to 15 s while the intercom is unreachable).
const wakeMinGap = 10 * time.Second

// Wake asks for a connection attempt now instead of at the end of the
// reconnection pause (up to 60 s): someone opened the view while the
// intercom is offline (its Wi-Fi may just be back). Returns false when
// connected, or when the last Wake is less than wakeMinGap old.
func (d *Device) Wake() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.client != nil || time.Since(d.lastWake) < wakeMinGap {
		return false
	}
	d.lastWake = time.Now()
	select {
	case d.wake <- struct{}{}:
	default:
	}
	return true
}

// pause waits before the next connection attempt: false when ctx ends.
// A Wake ends it early; one sent during the failed attempt is dropped (the
// attempt answered it).
func (d *Device) pause(ctx context.Context, backoff time.Duration) bool {
	select {
	case <-d.wake:
	default:
	}
	select {
	case <-ctx.Done():
		return false
	case <-d.wake:
		slog.Info("Reconnecting now: someone opened the view")
	case <-time.After(backoff):
	}
	return true
}

// Run holds the session until ctx.Done().
func (d *Device) Run(ctx context.Context) {
	backoff := 2 * time.Second
	var outage outageLog
	for ctx.Err() == nil {
		err := d.session(ctx, func() {
			backoff = 2 * time.Second
			outage.restored(time.Now())
		})
		d.h.SetAvailability("offline")
		if ctx.Err() != nil {
			return
		}
		outage.lost(time.Now(), err, backoff)
		if !d.pause(ctx, backoff) {
			return
		}
		backoff = min(backoff*2, 60*time.Second)
	}
}

// outageLog keeps a long outage (an intercom off its Wi-Fi for hours)
// from flooding the log: the first loss is a warning, the failed retries
// that follow are debug, and the return is a single info line.
type outageLog struct {
	since    time.Time // start of the outage (zero: connected)
	failures int       // failed attempts since then, the first loss included
}

func (o *outageLog) lost(now time.Time, err error, retry time.Duration) {
	o.failures++
	if o.failures == 1 {
		o.since = now
		slog.Warn("Intercom connection lost", "err", err, "retry", retry)
		return
	}
	slog.Debug("Intercom still unreachable", "err", err, "retry", retry, "attempts", o.failures)
}

func (o *outageLog) restored(now time.Time) {
	if o.failures == 0 {
		return
	}
	slog.Info("Intercom connection restored",
		"down", now.Sub(o.since).Round(time.Second), "failed_attempts", o.failures)
	*o = outageLog{}
}

// tuyaVersions returns the Tuya protocol versions to offer, in order. Per the
// vendored tuya-lan library, a configured 3.3 is the only version tried: it
// must not be probed against devices that do not speak it. The default is 3.4,
// the version spoken by the tested DEKCE_IDS07_KXT_M70 monitor.
func tuyaVersions(version string) []tuyalan.Version {
	if version == "3.3" {
		return []tuyalan.Version{tuyalan.V33}
	}
	return []tuyalan.Version{tuyalan.V34}
}

// session runs one full connection, until it ends.
func (d *Device) session(ctx context.Context, connected func()) error {
	c := tuyalan.NewClient(d.cfg.DeviceID, d.cfg.LocalKey, d.cfg.Password, d.cfg.DeviceID,
		[]string{d.cfg.IP}, tuyaVersions(d.cfg.TuyaVersion),
		func(f *tuyalan.VideoFrame) {
			if d.OnFrame != nil {
				d.OnFrame(f)
			}
		},
		func(a *tuyalan.AudioFrame) {
			if d.OnAudio != nil {
				d.OnAudio(a)
			}
		})
	c.Clarity = tuyalan.ClarityHD             // required on this device (no video otherwise)
	c.SendDisconnectOnClose = true            // 302 disconnect: release the stream on close
	c.SkipAnswersInOnDPS = true               // the QueryDPS snapshot is handled with initial=true
	c.PeerFromSession = d.cfg.PeerFromSession // force the NAT mapping (otherwise detected)
	c.OnPeerMapped = func(announced, used *net.UDPAddr) {
		slog.Info("Intercom reached through NAT: media via the router's port forward",
			"announced", announced.String(), "used", used.String())
	}
	dead := make(chan error, 1)
	c.OnError = func(err error) {
		select {
		case dead <- err:
		default:
		}
	}
	c.OnDPS = func(dps map[string]any, _ time.Time) { d.h.HandleDPS(dps, false) }
	if d.cfg.DPProbe {
		attachProbe(c)
	}
	c.OnMediaEnd = func(err error) {
		if d.OnMediaEnd != nil {
			d.OnMediaEnd(err)
		}
	}
	defer func() {
		if d.OnSessionEnd != nil {
			d.OnSessionEnd()
		}
	}()
	defer c.Close()

	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	err := c.StartControl(sctx)
	cancel()
	if err != nil {
		return fmt.Errorf("StartControl: %w", err)
	}
	qctx, qcancel := context.WithTimeout(ctx, 10*time.Second)
	dps, err := c.QueryDPS(qctx)
	qcancel()
	if err != nil {
		return fmt.Errorf("QueryDPS: %w", err)
	}
	slog.Info("Intercom connected", "ip", d.cfg.IP, "dps", len(dps))
	d.mu.Lock()
	d.client = c
	d.kick = func() {
		select {
		case dead <- errReset:
		default:
		}
	}
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.client = nil
		d.kick = nil
		d.mu.Unlock()
	}()
	connected()
	d.h.HandleDPS(dps, true)
	d.h.SetAvailability("online")

	select {
	case <-ctx.Done():
		if c.MediaOpen() {
			// stop-talk (no effect if it was not active), then 302 disconnect:
			// never leave the device in intercom mode or the stream bound.
			_, _ = c.SendMediaControl(tuyalan.CtrlTalk, tuyalan.TalkPayload(true))
			time.Sleep(200 * time.Millisecond)
			_ = c.CloseMedia()
		}
		return ctx.Err()
	case err := <-dead:
		if errors.Is(err, errReset) && c.MediaOpen() {
			// Same clean release as on stop (stop-talk, then 302 disconnect).
			_, _ = c.SendMediaControl(tuyalan.CtrlTalk, tuyalan.TalkPayload(true))
			time.Sleep(200 * time.Millisecond)
			_ = c.CloseMedia()
		}
		return err
	}
}
