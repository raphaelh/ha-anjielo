package main

// On-demand media over the single device session.
//
// Consumers (the HTTP stream for go2rtc, snapshots) call Acquire / Release.
// OpenMedia is sent for the first consumer; CloseMedia (302 disconnect, which
// releases the stream) is sent Linger after the last one leaves. A GOP cache (since
// the last SPS) lets a new consumer start on a decodable picture without
// waiting for the next IDR.
//
// "Phantom session" guard: if a previous media session was not closed with a
// disconnect (crash, lost ack), the device accepts OpenMedia but sends no
// frame for ~23 s. With no frame within FirstFrameTimeout we send CloseMedia,
// pause and retry, until OpenDeadline.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/g711"
	tuyalan "github.com/luukvisser/tuya-lan"
)

// mediaSource opens / closes media on the current session (Device).
// Talk(true) = start-talk (cmd 0x08 {0,0}): the only known way to make the
// device send microphone audio outside a call; Talk(false) = stop-talk
// ({0,1}), always sent before closing (a malformed start-talk can freeze the
// device until the monitor is rebooted).
type mediaSource interface {
	OpenMedia(ctx context.Context) error
	CloseMedia() error
	Talk(on bool) error
	// SendAudio sends uplink mu-law 8 kHz mono (40 ms messages) to the
	// intercom speaker. Only valid while talk is active.
	SendAudio(alaw []byte) error
}

// sessionResetter: a mediaSource that can drop and reconnect the whole
// intercom session (control included), the cure when the intercom keeps
// stopping its video right after each reopen.
type sessionResetter interface {
	ResetSession(reason string)
}

// stallResetAfter: consecutive stalls (each within stallStreakWindow of the
// previous reopen) after which the whole session is reconnected instead of
// reopening the media once more.
const (
	stallResetAfter   = 3
	stallStreakWindow = 30 * time.Second
	maxStallTimeout   = 30 * time.Second
)

type mediaState int

const (
	mediaClosed mediaState = iota
	mediaOpening
	mediaOpen
)

func (s mediaState) String() string {
	return [...]string{"closed", "opening", "open"}[s]
}

const maxGOPBytes = 8 << 20

type subscriber struct {
	ch      chan []byte
	audio   bool // receives A-law 8 kHz mono audio instead of H.264
	alt     bool // photos: also receives the degraded stream (never sent to viewers)
	started bool // video: has received an SPS, what follows is decodable
	closed  bool
}

type Media struct {
	src mediaSource

	Linger            time.Duration // delay before CloseMedia once no consumer is left
	FirstFrameTimeout time.Duration // max wait for the first frame after OpenMedia
	RetryPause        time.Duration // pause between two attempts (phantom session)
	OpenDeadline      time.Duration // max total duration of one open
	// RotateAfter: with talk active, the device cuts the media session after
	// exactly 2 min (~1500 audio frames / ~2660 NALs), sending a 640x360 SPS
	// and then nothing; a talk stop/start does NOT reset that counter. So the
	// session is reopened before the deadline, without disconnecting consumers
	// (gap of ~1-2 s). 0 = never.
	RotateAfter time.Duration
	// StallTimeout: safety net, rotate if no picture arrives for this long
	// while consumers are waiting. 0 = never.
	StallTimeout time.Duration
	// TalkStallTimeout: the same during a call. The intercom sometimes stops
	// its video right after start-talk; at 10 frames/s a 2 s
	// silence is already a stall, and the call needs the picture back fast.
	TalkStallTimeout time.Duration

	mu         sync.Mutex
	state      mediaState
	refs       int
	openDone   chan struct{}
	openErr    error
	openGaveUp bool // last opening ended because its consumer left (ctx), not the intercom
	subs       map[*subscriber]struct{}
	gop        [][]byte
	gopBytes   int
	fu         []byte
	linger     *time.Timer
	talking    bool      // start-talk sent (microphone audio requested)
	talkSince  time.Time // start of the current talk
	// talkUsed: talk time already spent on this media session by earlier
	// calls. The intercom's 2 min limit counts all calls of a media session
	// (a stop/start does not reset it), so push-to-talk must add them up.
	talkUsed   time.Duration
	rotating   bool          // reopen in progress (consumers kept)
	sessionSPS []byte        // header of the session's first SPS (profile/level)
	degraded   bool          // different SPS received: degraded stream, NALs dropped
	watchStop  chan struct{} // stops the session watcher
	rotations  atomic.Int64
	lastFrame  atomic.Int64 // UnixNano of the last picture received
	// stall streak: the intercom stopped sending video again shortly after a
	// reopen (another viewer such as the vendor app, or a stuck intercom).
	// Each stall in a row waits twice as long before acting (no reopen every
	// few seconds), and stallResetAfter of them reconnect the whole session.
	stallStreak  int
	lastReopenAt time.Time
	// holdUntil (Hold): no CloseMedia before this time, even with no
	// consumer left. After a ring, the next photos then need no reopen: the
	// intercom often sends no picture to a media session opened while it rings.
	holdUntil time.Time
	// The last pictures of the degraded stream (640x360, from its SPS), never
	// sent to consumers but kept for photos, across reopens: when the intercom
	// rings while the media is open, it switches to that stream,
	// and it is then the only picture of the visitor.
	altGOP   [][]byte
	altBytes int
	altAt    time.Time // last NAL of altGOP

	gain        *[256]byte            // A-law → amplified A-law (nil = unchanged)
	extraStatus func() map[string]any // library counters (diagnostics), optional
	frames      atomic.Int64          // video frames of the current media session
	audioFrames atomic.Int64          // audio frames received (all sessions)
	txBytes     atomic.Int64          // uplink A-law bytes sent to the speaker
	txDropped   atomic.Int64          // uplink packets dropped (no talk, error, behind)
	txOnce      sync.Once
	txCh        chan []byte // uplink packets for txLoop
	opens       atomic.Int64
}

func NewMedia(src mediaSource) *Media {
	return &Media{
		src:               src,
		Linger:            5 * time.Second,
		FirstFrameTimeout: 4 * time.Second,
		RetryPause:        5 * time.Second,
		OpenDeadline:      35 * time.Second,
		RotateAfter:       110 * time.Second,
		StallTimeout:      5 * time.Second,
		TalkStallTimeout:  2 * time.Second,
		subs:              map[*subscriber]struct{}{},
	}
}

// Acquire registers a consumer and opens media if needed. The Annex-B stream
// arrives on sub.ch (closed if media stops).
func (m *Media) Acquire(ctx context.Context) (*subscriber, error) {
	return m.acquire(ctx, false, false, 0)
}

// AcquireFresh is like Acquire, but the GOP cache is only replayed if its
// last picture is at most fresh old: a photo must not show a picture from
// before an event (the media may have been held open with no consumer, the
// intercom no longer sending).
func (m *Media) AcquireFresh(ctx context.Context, fresh time.Duration) (*subscriber, error) {
	return m.acquire(ctx, false, false, fresh)
}

// AcquireAll is like AcquireFresh for photo series: once the intercom has
// switched to its degraded 640x360 stream (it rings while the media is open),
// the subscriber keeps getting that stream, the only picture of the visitor.
func (m *Media) AcquireAll(ctx context.Context, fresh time.Duration) (*subscriber, error) {
	return m.acquire(ctx, false, true, fresh)
}

// AcquireAudio is like Acquire, for A-law 8 kHz mono audio (triggers start-talk).
func (m *Media) AcquireAudio(ctx context.Context) (*subscriber, error) {
	return m.acquire(ctx, true, false, 0)
}

func (m *Media) acquire(ctx context.Context, audio, alt bool, fresh time.Duration) (*subscriber, error) {
	for {
		m.mu.Lock()
		switch m.state {
		case mediaOpen:
			s := m.addSubLocked(audio, alt, fresh)
			m.mu.Unlock()
			return s, nil
		case mediaOpening:
			done := m.openDone
			m.mu.Unlock()
			select {
			case <-done:
				m.mu.Lock()
				err, gaveUp := m.openErr, m.openGaveUp
				m.mu.Unlock()
				if err != nil && !gaveUp {
					return nil, err
				}
				// Open, or abandoned because its first consumer left (not
				// because of the intercom): this consumer opens it itself.
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		case mediaClosed:
			m.state = mediaOpening
			m.openDone = make(chan struct{})
			m.openErr = nil
			m.mu.Unlock()
			err := m.open(ctx)
			m.mu.Lock()
			if err != nil {
				m.state = mediaClosed
			} else {
				m.state = mediaOpen
			}
			m.openErr = err
			m.openGaveUp = err != nil && ctx.Err() != nil
			close(m.openDone)
			if err != nil {
				m.mu.Unlock()
				return nil, err
			}
			m.startWatchLocked()
			m.lastReopenAt = time.Now()
			m.talkUsed = 0
			s := m.addSubLocked(audio, alt, fresh)
			m.mu.Unlock()
			return s, nil
		}
	}
}

func (m *Media) addSubLocked(audio, alt bool, fresh time.Duration) *subscriber {
	if m.linger != nil {
		m.linger.Stop()
		m.linger = nil
	}
	m.refs++
	s := &subscriber{ch: make(chan []byte, 4096), audio: audio, alt: alt, started: audio}
	cache, at := m.gop, time.Unix(0, m.lastFrame.Load())
	if alt && m.degraded {
		cache, at = m.altGOP, m.altAt
	}
	if !audio && len(cache) > 0 && (fresh == 0 || time.Since(at) <= fresh) {
		s.started = true
		for _, b := range cache {
			select {
			case s.ch <- b:
			default:
			}
		}
	}
	m.subs[s] = struct{}{}
	if audio && !m.talking {
		m.startTalkLocked()
	}
	return s
}

// startTalkLocked sends start-talk (caller holds mu).
func (m *Media) startTalkLocked() {
	m.talking = true
	m.talkSince = time.Now()
	// During a reopen there is no media session to send it on: the rotation
	// sends start-talk itself once the session is back (it reads m.talking).
	if m.state == mediaOpen && !m.rotating {
		go m.talk(true)
	}
}

// stopTalkLocked marks talk as stopped; the stop-talk itself is sent by the
// caller (synchronously or not). Returns true if it was active.
func (m *Media) stopTalkLocked() bool {
	if !m.talking {
		return false
	}
	m.talking = false
	m.talkUsed += time.Since(m.talkSince)
	return true
}

// talkTimeLocked: talk time on the current media session, all calls included.
func (m *Media) talkTimeLocked() time.Duration {
	d := m.talkUsed
	if m.talking {
		d += time.Since(m.talkSince)
	}
	return d
}

func (m *Media) startWatchLocked() {
	if m.watchStop != nil {
		return
	}
	ch := make(chan struct{})
	m.watchStop = ch
	m.lastFrame.Store(time.Now().UnixNano())
	go m.watch(ch)
}

func (m *Media) stopWatchLocked() {
	if m.watchStop != nil {
		close(m.watchStop)
		m.watchStop = nil
	}
}

// watch monitors the open session: planned rotation before the call limit
// (talk), or a fallback rotation if the stream stops or degrades.
func (m *Media) watch(stop chan struct{}) {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		m.mu.Lock()
		if m.state != mediaOpen || m.rotating || m.refs == 0 {
			m.mu.Unlock()
			continue
		}
		if m.stallStreak > 0 && time.Since(m.lastReopenAt) > stallStreakWindow &&
			time.Since(time.Unix(0, m.lastFrame.Load())) < m.StallTimeout {
			m.stallStreak = 0 // healthy again for a while
		}
		reason := ""
		switch {
		case m.talking && m.RotateAfter > 0 && m.talkTimeLocked() >= m.RotateAfter:
			reason = "call limit (talk ~2 min)"
		case m.degraded:
			reason = "degraded stream (unexpected SPS)"
		case m.StallTimeout > 0 && time.Since(time.Unix(0, m.lastFrame.Load())) > m.stallTimeoutLocked():
			reason = "stream stalled"
		}
		if reason == "" {
			m.mu.Unlock()
			continue
		}
		if reason == "stream stalled" {
			if time.Since(m.lastReopenAt) < stallStreakWindow {
				m.stallStreak++
			} else {
				m.stallStreak = 1
			}
			if r, ok := m.src.(sessionResetter); ok && m.stallStreak >= stallResetAfter {
				m.stallStreak = 0
				m.mu.Unlock()
				slog.Warn("The intercom keeps stopping its video: reconnecting the whole session",
					"stalls", stallResetAfter)
				r.ResetSession("video stalled repeatedly")
				continue
			}
			if m.stallStreak > 1 {
				slog.Warn("The intercom stopped sending video again (another viewer, such as the vendor app?)",
					"stalls_in_a_row", m.stallStreak, "next_wait", m.stallTimeoutLocked())
			}
		} else {
			m.stallStreak = 0
		}
		m.rotating = true
		m.mu.Unlock()
		m.rotate(reason)
	}
}

// stallTimeoutLocked: StallTimeout, doubled for each stall in a row (caller holds mu).
func (m *Media) stallTimeoutLocked() time.Duration {
	d := m.StallTimeout
	if m.talking && m.TalkStallTimeout > 0 && m.TalkStallTimeout < d {
		d = m.TalkStallTimeout
	}
	for range m.stallStreak {
		d *= 2
	}
	return min(d, max(maxStallTimeout, m.StallTimeout))
}

// rotate reopens the media session while keeping consumers: stop-talk,
// 302 disconnect, OpenMedia (with the phantom guard), start-talk if needed.
func (m *Media) rotate(reason string) {
	started := time.Now()
	slog.Info("Rotating media session", "reason", reason,
		"last_frame_ago", time.Since(time.Unix(0, m.lastFrame.Load())).Round(time.Millisecond))
	m.mu.Lock()
	talking := m.talking
	for s := range m.subs {
		if !s.audio {
			s.started = false // resume at the next SPS
		}
	}
	m.mu.Unlock()
	if talking {
		_ = m.src.Talk(false)
		time.Sleep(200 * time.Millisecond)
	}
	if err := m.src.CloseMedia(); err != nil {
		slog.Warn("rotation: CloseMedia", "err", err)
	}
	err := m.open(context.Background())
	m.mu.Lock()
	m.rotating = false
	if err != nil {
		m.mu.Unlock()
		m.ended("reopen failed: " + err.Error())
		return
	}
	m.rotations.Add(1)
	m.lastFrame.Store(time.Now().UnixNano())
	m.lastReopenAt = time.Now()
	m.talkUsed = 0 // a new media session: the intercom's call counter starts over
	if m.talking {
		m.talkSince = time.Now()
		go m.talk(true)
	}
	if m.refs == 0 && m.linger == nil {
		m.linger = time.AfterFunc(m.lingerLocked(), m.closeIfIdle)
	}
	m.mu.Unlock()
	slog.Info("Media session reopened", "gap", time.Since(started).Round(time.Millisecond))
}

// endTalk: stop-talk for a call that ends while the video goes on, then a new
// media session (gap of ~1-2 s, consumers kept), which frees the indoor
// monitor: the intercom keeps it "busy" while the media session that carried
// a call is open, even after stop-talk; closing the audio stream does not
// help.
func (m *Media) endTalk() {
	m.talk(false)
	m.mu.Lock()
	if m.talking || m.rotating || m.state != mediaOpen || m.refs == 0 {
		m.mu.Unlock() // a new call, a reopen already running, or nobody left
		return
	}
	m.rotating = true
	m.mu.Unlock()
	m.rotate("call ended: free the indoor monitor")
}

func (m *Media) talk(on bool) {
	if err := m.src.Talk(on); err != nil {
		slog.Warn("talk", "on", on, "err", err)
	} else if on {
		slog.Info("start-talk: microphone audio requested")
	} else {
		slog.Info("stop-talk")
	}
}

// errNotTalking: uplink audio arrived while no call (start-talk) is active
// on an open media session; it is dropped, never sent.
var errNotTalking = errors.New("talk not active")

// txQueue: uplink packets waiting for the speaker. At 50 packets/s, 25 is
// half a second; audio later than that is useless in a conversation.
const txQueue = 25

// errTxBehind: the intercom takes uplink audio slower than real time; the
// packet is dropped instead of queuing up.
var errTxBehind = errors.New("speaker path behind real time: audio dropped")

// SendAudio forwards uplink A-law 8 kHz mono (the RTSP backchannel) to the
// intercom speaker. It sends only while talk is active on an open media
// session, i.e. while an audio consumer holds the call; otherwise the audio
// is dropped. The device must already be sending its own audio, whose frame
// header the uplink mirrors (tuya-lan SendAudio): until then it is dropped too.
//
// It never blocks: the write to the intercom (KCP, which waits when the
// device acknowledges slowly) runs on its own goroutine behind a short
// queue, and packets that do not fit are dropped. A blocked caller would be
// the RTSP connection reader, which would then miss the client leaving and
// keep the call open.
func (m *Media) SendAudio(alaw []byte) error {
	if len(alaw) == 0 {
		return nil
	}
	m.mu.Lock()
	ok := m.state == mediaOpen && m.talking && !m.rotating
	m.mu.Unlock()
	if !ok {
		m.txDropped.Add(1)
		return errNotTalking
	}
	m.txOnce.Do(func() {
		m.txCh = make(chan []byte, txQueue)
		go m.txLoop()
	})
	select {
	case m.txCh <- append([]byte(nil), alaw...):
		return nil
	default:
		m.txDropped.Add(1)
		return errTxBehind
	}
}

// txLoop writes the queued uplink audio to the intercom. The backchannel
// brings A-law in 20 ms packets; the intercom takes mu-law in 40 ms messages
// (320 bytes): convert, then group by two.
// Audio that waited while the call ended is dropped, with any half message.
func (m *Media) txLoop() {
	var warned bool
	var pending []byte // mu-law not yet sent (< one message)
	for alaw := range m.txCh {
		m.mu.Lock()
		ok := m.state == mediaOpen && m.talking && !m.rotating
		m.mu.Unlock()
		if !ok {
			m.txDropped.Add(1)
			pending = pending[:0]
			continue
		}
		pending = append(pending, alawToUlaw(alaw)...)
		for len(pending) >= tuyalan.MaxAudioChunk {
			msg := pending[:tuyalan.MaxAudioChunk]
			if err := m.src.SendAudio(msg); err != nil {
				m.txDropped.Add(1)
				if !warned {
					warned = true
					slog.Info("talk: speaker audio dropped", "err", err)
				}
			} else {
				warned = false
				m.txBytes.Add(int64(len(msg)))
			}
			pending = append(pending[:0], pending[tuyalan.MaxAudioChunk:]...)
		}
	}
}

// alawToUlaw converts G.711 A-law to mu-law (through 16-bit PCM).
func alawToUlaw(alaw []byte) []byte {
	var pcm g711.Alaw
	pcm.Unmarshal(alaw)
	ulaw, err := g711.Mulaw(pcm).Marshal()
	if err != nil {
		return nil
	}
	return ulaw
}

func (m *Media) hasAudioSubLocked() bool {
	for s := range m.subs {
		if s.audio {
			return true
		}
	}
	return false
}

// Release removes a consumer; CloseMedia after Linger if none is left.
func (m *Media) Release(s *subscriber) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.subs[s]; !ok {
		return // already removed (media ended in the meantime)
	}
	delete(m.subs, s)
	m.closeSubLocked(s)
	m.refs--
	if s.audio && m.talking && !m.hasAudioSubLocked() && m.refs > 0 {
		m.stopTalkLocked()
		if !m.rotating { // a reopen in progress already stopped talk, and will not restart it
			go m.endTalk()
		}
	}
	if m.refs == 0 && m.state == mediaOpen {
		if m.linger != nil {
			m.linger.Stop()
		}
		m.linger = time.AfterFunc(m.lingerLocked(), m.closeIfIdle)
	}
}

// lingerLocked: delay before CloseMedia once no consumer is left: Linger, or
// longer while a Hold runs (caller holds mu).
func (m *Media) lingerLocked() time.Duration {
	d := m.Linger
	if r := time.Until(m.holdUntil); r > d {
		d = r
	}
	return d
}

// Hold keeps the media open for d (from now) even with no consumer left; it
// does not open it. A longer hold already running is kept.
func (m *Media) Hold(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	until := time.Now().Add(d)
	if until.After(m.holdUntil) {
		m.holdUntil = until
	}
	if m.refs == 0 && m.state == mediaOpen && m.linger != nil {
		m.linger.Stop()
		m.linger = time.AfterFunc(m.lingerLocked(), m.closeIfIdle)
	}
}

// RecentAltPicture returns the last picture of the degraded stream (SPS,
// PPS, keyframe and what follows) if it is at most maxAge old, else nil.
func (m *Media) RecentAltPicture(maxAge time.Duration) [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.altGOP) == 0 || time.Since(m.altAt) > maxAge {
		return nil
	}
	for _, b := range m.altGOP {
		if len(b) > 4 && b[4]&0x1f == 5 {
			return append([][]byte(nil), m.altGOP...)
		}
	}
	return nil // SPS only: the stream stopped there (talk limit)
}

func (m *Media) closeSubLocked(s *subscriber) {
	if !s.closed {
		s.closed = true
		close(s.ch)
	}
}

func (m *Media) closeIfIdle() {
	m.mu.Lock()
	if m.refs > 0 || m.state != mediaOpen {
		m.mu.Unlock()
		return
	}
	if m.rotating { // the ongoing rotation will reschedule the close
		m.linger = nil
		m.mu.Unlock()
		return
	}
	if r := time.Until(m.holdUntil); r > 0 { // Hold extended in the meantime
		m.linger = time.AfterFunc(r, m.closeIfIdle)
		m.mu.Unlock()
		return
	}
	m.state = mediaClosed
	m.linger = nil
	m.stopWatchLocked()
	m.resetLocked()
	talking := m.stopTalkLocked()
	m.mu.Unlock()
	if talking {
		m.talk(false) // synchronous: stop-talk BEFORE the 302 disconnect
		time.Sleep(200 * time.Millisecond)
	}
	if err := m.src.CloseMedia(); err != nil {
		slog.Warn("CloseMedia", "err", err)
	} else {
		slog.Info("Media closed (no consumer left)")
	}
}

func (m *Media) resetLocked() {
	m.gop, m.gopBytes, m.fu = nil, 0, nil
	m.sessionSPS, m.degraded = nil, false
}

// ended handles media stopping on its own (device, idle, session loss).
// Consumers see their channel closed and call Release.
func (m *Media) ended(reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state != mediaOpen {
		return
	}
	slog.Warn("Media ended: "+reason, "consumers", m.refs)
	m.state = mediaClosed
	if m.linger != nil {
		m.linger.Stop()
		m.linger = nil
	}
	for s := range m.subs {
		m.closeSubLocked(s)
		delete(m.subs, s)
	}
	m.refs = 0
	m.stopTalkLocked()
	m.stopWatchLocked()
	m.resetLocked()
}

// open sends OpenMedia and waits for the first frame, with the phantom session guard.
func (m *Media) open(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, m.OpenDeadline)
	defer cancel()
	for attempt := 1; ; attempt++ {
		m.mu.Lock()
		m.resetLocked()
		m.mu.Unlock()
		m.frames.Store(0)
		started := time.Now()
		octx, ocancel := context.WithTimeout(ctx, 15*time.Second)
		err := m.src.OpenMedia(octx)
		ocancel()
		if errors.Is(err, errNoSession) {
			// No intercom session: retrying cannot help before it is back
			// (Device.Run reconnects), so the consumer is told at once.
			return err
		}
		if err != nil {
			slog.Warn("OpenMedia failed", "attempt", attempt, "err", err)
		} else {
			m.opens.Add(1)
			if m.waitFirstFrame(ctx) {
				slog.Info("Media open", "attempt", attempt, "first_frame", time.Since(started).Round(time.Millisecond))
				return nil
			}
			slog.Warn("OpenMedia without frames (phantom session?): closing and retrying",
				"attempt", attempt, "waited", m.FirstFrameTimeout)
			// Diagnostic: is our 302 disconnect acknowledged during a phantom?
			if err := m.src.CloseMedia(); err != nil {
				slog.Warn("phantom: CloseMedia", "attempt", attempt, "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("media open abandoned after %d attempt(s): %w", attempt, ctx.Err())
		case <-time.After(m.RetryPause):
		}
	}
}

func (m *Media) waitFirstFrame(ctx context.Context) bool {
	deadline := time.Now().Add(m.FirstFrameTimeout)
	t := time.NewTicker(50 * time.Millisecond)
	defer t.Stop()
	for time.Now().Before(deadline) {
		if m.frames.Load() > 0 {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
		}
	}
	return m.frames.Load() > 0
}

// OnFrame is the library's video callback (H.264 RTP payload).
func (m *Media) OnFrame(f *tuyalan.VideoFrame) {
	m.mu.Lock()
	nals := h264AnnexB(f.NAL, &m.fu)
	m.mu.Unlock()
	for _, b := range nals {
		m.push(b)
	}
}

// push broadcasts an Annex-B NAL (start code included) and maintains the GOP cache.
func (m *Media) push(b []byte) {
	m.frames.Add(1)
	isSPS := len(b) > 4 && b[4]&0x1f == 7
	m.mu.Lock()
	defer m.mu.Unlock()
	if isSPS && len(b) >= 8 {
		// SPS header = NAL + profile + constraints + level. The 640x360 stream
		// sent at the end of a session (level 3.0) differs from the 720p one (level 5.1).
		if m.sessionSPS == nil {
			m.sessionSPS = append([]byte(nil), b[4:8]...)
		} else if !bytes.Equal(b[4:8], m.sessionSPS) {
			if !m.degraded {
				slog.Warn("Unexpected SPS: ignoring degraded stream (kept for photos)", "expected", fmt.Sprintf("%x", m.sessionSPS), "got", fmt.Sprintf("%x", b[4:8]))
			}
			m.degraded = true
		}
	}
	if m.degraded {
		m.keepAltLocked(b, isSPS)
		for s := range m.subs {
			if s.alt {
				m.sendLocked(s, b, isSPS)
			}
		}
		return
	}
	m.lastFrame.Store(time.Now().UnixNano())
	if isSPS || m.gopBytes+len(b) > maxGOPBytes {
		m.gop, m.gopBytes = nil, 0
	}
	if isSPS || len(m.gop) > 0 {
		m.gop = append(m.gop, b)
		m.gopBytes += len(b)
	}
	for s := range m.subs {
		if !s.audio {
			m.sendLocked(s, b, isSPS)
		}
	}
}

// sendLocked gives a video NAL to a consumer, from its first SPS (caller holds mu).
func (m *Media) sendLocked(s *subscriber, b []byte, isSPS bool) {
	if !s.started {
		if !isSPS {
			return
		}
		s.started = true
	}
	select {
	case s.ch <- b:
	default: // slow consumer: drop this NAL rather than block the library
	}
}

// keepAltLocked caches a NAL of the degraded stream, from its last SPS
// (caller holds mu).
func (m *Media) keepAltLocked(b []byte, isSPS bool) {
	if isSPS || m.altBytes+len(b) > maxGOPBytes {
		m.altGOP, m.altBytes = nil, 0
	}
	if isSPS || len(m.altGOP) > 0 {
		m.altGOP = append(m.altGOP, b)
		m.altBytes += len(b)
		m.altAt = time.Now()
	}
}

// audioCodecALaw is the codec field value of the Anjielo's audio frames. The
// bytes cluster around 0xD5 (A-law zero) and 640 B = 80 ms at 8 kHz (about
// 7850 B/s, i.e. real time). The library assumes s16 PCM, which is wrong here.
const audioCodecALaw = 2

// OnAudio is the library's audio callback → A-law 8 kHz mono for consumers.
func (m *Media) OnAudio(a *tuyalan.AudioFrame) {
	m.audioFrames.Add(1)
	var alaw []byte
	if a.Codec == audioCodecALaw {
		allZero := true
		for _, b := range a.Samples {
			if b != 0 {
				allZero = false
				break
			}
		}
		if allZero {
			return // priming frame (0x00 is not silence in A-law: it clicks)
		}
		alaw = append([]byte(nil), a.Samples...)
	} else {
		alaw = pcmToALaw(toMono8k(a.Samples, a.SampleRate, a.Channels))
	}
	if len(alaw) == 0 {
		return
	}
	if m.gain != nil {
		for i, b := range alaw {
			alaw[i] = m.gain[b]
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for s := range m.subs {
		if !s.audio {
			continue
		}
		select {
		case s.ch <- alaw:
		default:
		}
	}
}

// toMono8k keeps the first channel and decimates by an integer factor to 8 kHz
// (the device announces 8 kHz mono; this is a safety net if the header says otherwise).
func toMono8k(pcm []byte, rate, channels int) []byte {
	if channels < 1 {
		channels = 1
	}
	step := 1
	if rate > 8000 && rate%8000 == 0 {
		step = rate / 8000
	}
	frame := 2 * channels
	if channels == 1 && step == 1 {
		return pcm
	}
	out := make([]byte, 0, len(pcm)/(frame*step)*2+2)
	for i := 0; i+frame <= len(pcm); i += frame * step {
		out = append(out, pcm[i], pcm[i+1])
	}
	return out
}

// Status returns the state for /status and the logs.
func (m *Media) Status() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := map[string]any{
		"state": m.state.String(), "consumers": m.refs,
		"frames_session": m.frames.Load(), "opens": m.opens.Load(),
		"gop_nals": len(m.gop), "audio_frames": m.audioFrames.Load(), "talk": m.talking,
		"rotations": m.rotations.Load(), "rotating": m.rotating,
		"tx_bytes": m.txBytes.Load(), "tx_dropped": m.txDropped.Load(),
	}
	if m.extraStatus != nil {
		st["lib"] = m.extraStatus()
	}
	return st
}
