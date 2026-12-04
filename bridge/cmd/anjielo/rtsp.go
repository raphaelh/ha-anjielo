package main

// Embedded RTSP server: a single video + audio stream, on demand, without
// go2rtc or ffmpeg (the bridge must be able to run on its own on a router).
//
//	rtsp://<host>:<port>/anjielo        H.264 + G.711 A-law (triggers start-talk)
//	                                    + ONVIF audio backchannel (talk)
//	rtsp://<host>:<port>/anjielo_video  H.264 only (no talk)
//	rtsp://<host>:<port>/anjielo_talk   H.264 + A-law + backchannel, push-to-talk:
//	                                    the call opens when voice arrives on the
//	                                    backchannel, closes after pttIdle of silence
//
// Talk: a client that sends "Require: www.onvif.org/ver20/backchannel" (go2rtc
// does) also gets, on /anjielo, a sendonly PCMA 8 kHz track; what it sends
// there goes to the intercom speaker while it plays the stream (the call is
// open). Clients without that header (Home Assistant's stream worker, ffmpeg)
// never see the track.
//
// TCP transport only (a single port to open). RTSP authentication (user
// "anjielo", password = token) when a token is configured. The media is
// opened when a reader sends PLAY (reference-counted through Media) and
// closed Media.Linger after the last one leaves. On the first DESCRIBE, the
// bridge briefly opens the media to advertise SPS/PPS in the SDP.
//
// Refusals (503, logged at most once a minute): any reader while the intercom
// is offline (a client retrying every few seconds must not reach the device
// code, nor fill the log); a reader whose URL carries "?lease=1" while no
// viewer lease is active (lease.go), and such readers are closed when the last
// lease runs out.

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	rbase "github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtplpcm"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
	"github.com/pion/rtp"
)

// pttIdle: on the push-to-talk path, the call ends this long after the last
// backchannel packet (the client stopped sending its microphone). Browsers send
// a packet every 20 ms while the microphone is on.
var pttIdle = 2 * time.Second // var: shortened in tests

// pttHold: after the client ends the call (EndCalls), backchannel packets
// still in flight must not open it again.
var pttHold = 1500 * time.Millisecond

// rtspWriteQueue: packets queued per reader (a power of two).
const rtspWriteQueue = 8192

const (
	rtspPathAV    = "anjielo"
	rtspPathVideo = "anjielo_video"
	rtspPathTalk  = "anjielo_talk"
	rtspPathSD    = "anjielo_talk_sd" // push-to-talk, SD video (sd.go)
	rtspUser      = "anjielo"
)

// rtspFeed feeds a ServerStream from Media while it has readers.
type rtspFeed struct {
	name   string
	audio  bool
	stream *gortsplib.ServerStream
	h264   *format.H264
	g711   *format.G711
	vMedia *description.Media
	aMedia *description.Media
	bMedia *description.Media // backchannel (talk), audio paths only
	// ptt: push-to-talk. The call (start-talk, the intercom's audio) is taken
	// only while voice arrives on the backchannel, so a client can keep the
	// stream open and start talking without setting up a new session.
	ptt bool
	// sd: the video is re-encoded in SD (sd.go) for slow links.
	sd  bool
	srv *rtspServer

	mu      sync.Mutex
	readers int
	cancel  context.CancelFunc

	// push-to-talk state, guarded by mu
	pttCtx      context.Context // the running pump; nil when none
	pttStart    time.Time       // its clock origin (audio timestamps)
	pttSub      *subscriber     // the call, while voice arrives
	pttStarting bool
	pttLast     time.Time // last backchannel packet
	pttTimer    *time.Timer
	pttHold     time.Time // voice ignored until then (call ended by the client)

	aEnc  *rtplpcm.Encoder // audio RTP encoder, kept across calls
	encMu sync.Mutex       // a closing call and the next one may overlap briefly
}

type rtspServer struct {
	m      *Media
	token  string
	server *gortsplib.Server
	feeds  map[string]*rtspFeed

	writeDropped atomic.Int64 // RTP packets dropped: a reader's write queue was full
	ffmpeg       string       // for the SD path ("" = that path has no video)

	limitLog *logLimiter
	authLim  *authLimiter // repeated wrong passwords block the address
	stop     chan struct{}
	// ready: closed once feeds is filled. The streams need a started server,
	// so feeds is filled after Start, while the server's goroutines may
	// already call the handlers: they wait for ready (see feed).
	ready chan struct{}

	mu        sync.Mutex
	sessions  map[*gortsplib.ServerSession]*rtspFeed // readers in PLAY
	leased    map[*gortsplib.ServerSession]bool      // readers in PLAY that need a lease
	connLease map[*gortsplib.ServerConn]bool         // connections that asked for one
	params    bool                                   // SPS/PPS known
	// lease: viewer lease of the "?lease=1" readers (nil = not enforced).
	// online: the intercom is connected (nil = always). See setGuards.
	lease  *viewerLease
	online func() bool
	// shutdown: closed when the bridge stops (nil = never). See setShutdown.
	shutdown <-chan struct{}
}

// setShutdown: done is closed when the bridge starts stopping (its signal).
func (r *rtspServer) setShutdown(done <-chan struct{}) {
	r.mu.Lock()
	r.shutdown = done
	r.mu.Unlock()
}

// setGuards installs the viewer lease and the intercom's availability.
func (r *rtspServer) setGuards(lease *viewerLease, online func() bool) {
	r.mu.Lock()
	r.lease, r.online = lease, online
	r.mu.Unlock()
}

func (r *rtspServer) guards() (*viewerLease, func() bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lease, r.online
}

// leaseReap: how often readers are checked against the viewer lease (var: tests).
var leaseReap = 2 * time.Second

func newRTSPServer(m *Media, addr, token string) (*rtspServer, error) {
	return newRTSPServerFFmpeg(m, addr, token, "")
}

// newRTSPServerFFmpeg: with ffmpeg, the SD path has video (sd.go).
func newRTSPServerFFmpeg(m *Media, addr, token, ffmpeg string) (*rtspServer, error) {
	r := &rtspServer{m: m, token: token, ffmpeg: ffmpeg, feeds: map[string]*rtspFeed{},
		sessions: map[*gortsplib.ServerSession]*rtspFeed{}, leased: map[*gortsplib.ServerSession]bool{},
		connLease: map[*gortsplib.ServerConn]bool{}, limitLog: newLogLimiter(time.Minute),
		authLim: newAuthLimiter(),
		stop:    make(chan struct{}), ready: make(chan struct{})}
	defer close(r.ready) // also on error: no handler stays blocked
	// A new reader first gets the GOP cache at once: up to a few seconds of HD
	// video, hundreds of RTP packets. gortsplib's default queue (256 packets)
	// dropped part of that burst ("write queue is full"), and the client then
	// waited for the next IDR.
	r.server = &gortsplib.Server{Handler: r, RTSPAddress: addr, WriteQueueSize: rtspWriteQueue}
	if err := r.server.Start(); err != nil {
		return nil, err
	}
	for _, f := range []*rtspFeed{{name: rtspPathAV, audio: true}, {name: rtspPathVideo},
		{name: rtspPathTalk, audio: true, ptt: true}, {name: rtspPathSD, audio: true, ptt: true, sd: true}} {
		f.srv = r
		f.h264 = &format.H264{PayloadTyp: 96, PacketizationMode: 1}
		f.vMedia = &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{f.h264}}
		desc := &description.Session{Medias: []*description.Media{f.vMedia}}
		if f.audio {
			f.g711 = &format.G711{PayloadTyp: 8, MULaw: false, SampleRate: 8000, ChannelCount: 1}
			f.aMedia = &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{f.g711}}
			f.bMedia = &description.Media{Type: description.MediaTypeAudio, IsBackChannel: true,
				Formats: []format.Format{&format.G711{PayloadTyp: 8, MULaw: false, SampleRate: 8000, ChannelCount: 1}}}
			desc.Medias = append(desc.Medias, f.aMedia, f.bMedia) // backchannel last: trackIDs unchanged
		}
		f.stream = &gortsplib.ServerStream{Server: r.server, Desc: desc}
		if err := f.stream.Initialize(); err != nil {
			r.server.Close()
			return nil, err
		}
		r.feeds[f.name] = f
	}
	slog.Info("RTSP server", "addr", addr, "paths", []string{rtspPathAV, rtspPathVideo, rtspPathTalk, rtspPathSD}, "auth", token != "")
	go r.reapLoop()
	return r, nil
}

func (r *rtspServer) Close() {
	close(r.stop)
	for _, f := range r.feeds {
		f.stream.Close()
	}
	r.server.Close()
}

func (r *rtspServer) authorized(conn *gortsplib.ServerConn, req *rbase.Request) bool {
	if r.token == "" {
		return true
	}
	host := conn.NetConn().RemoteAddr().String()
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if r.authLim.blocked(host) {
		return false
	}
	if conn.VerifyCredentials(req, rtspUser, r.token) {
		r.authLim.succeeded(host)
		return true
	}
	// The first request of every client carries no credentials (it gets the
	// challenge): only a wrong password counts.
	if len(req.Header["Authorization"]) > 0 {
		r.authLim.failed(host)
	}
	return false
}

// unauthorized: a new response each time. gortsplib adds its
// WWW-Authenticate header to the response it is given: one shared response
// was written by two connections at once and the bridge crashed ("concurrent
// map writes" with two readers connecting together).
func unauthorized() *rbase.Response {
	return &rbase.Response{StatusCode: rbase.StatusUnauthorized}
}

func (r *rtspServer) feed(path string) *rtspFeed {
	<-r.ready
	return r.feeds[strings.Trim(path, "/")] // gortsplib passes "/anjielo"
}

// needsLease records that this connection asked for a viewer lease ("?lease=1"
// on any of its requests: the query may be dropped from the SETUP / PLAY URLs)
// and reports whether it did.
func (r *rtspServer) needsLease(conn *gortsplib.ServerConn, query string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if q, err := url.ParseQuery(query); err == nil && q.Get("lease") == "1" {
		r.connLease[conn] = true
	}
	return r.connLease[conn]
}

// refusal: a 503 response if this reader must not be served now, else nil.
func (r *rtspServer) refusal(conn *gortsplib.ServerConn, query, path string) *rbase.Response {
	leased := r.needsLease(conn, query)
	lease, online := r.guards()
	if online != nil && !online() {
		r.limitLog.Info("offline", "RTSP: reader refused, intercom offline", "path", strings.Trim(path, "/"))
		return &rbase.Response{StatusCode: rbase.StatusServiceUnavailable}
	}
	r.limitLog.Reset("offline")
	if leased && lease != nil && !lease.Active() {
		r.limitLog.Info("lease", "RTSP: reader refused, nobody is watching (no viewer lease)", "path", strings.Trim(path, "/"))
		return &rbase.Response{StatusCode: rbase.StatusServiceUnavailable}
	}
	return nil
}

// reapLoop closes the "?lease=1" readers once no viewer lease is left.
func (r *rtspServer) reapLoop() {
	t := time.NewTicker(leaseReap)
	defer t.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-t.C:
		}
		r.reap()
	}
}

func (r *rtspServer) reap() {
	if lease, _ := r.guards(); lease == nil || lease.Active() {
		return
	}
	r.mu.Lock()
	var close []*gortsplib.ServerSession
	for ss := range r.leased {
		close = append(close, ss)
	}
	r.mu.Unlock()
	if len(close) == 0 {
		return
	}
	slog.Info("RTSP: viewer lease ended, closing talk readers (nobody is watching)", "readers", len(close))
	for _, ss := range close {
		ss.Close() // OnSessionClose releases the media
	}
}

// learnParams: on the first DESCRIBE, opens the media long enough to read
// SPS/PPS (the GOP cache delivers them first) so they can be advertised in the
// SDP. The media stays open for Linger, so the following PLAY reuses it
// without delay.
func (r *rtspServer) learnParams(ctx context.Context) {
	r.mu.Lock()
	known := r.params
	r.mu.Unlock()
	if known {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	s, err := r.m.Acquire(ctx)
	if err != nil {
		slog.Warn("RTSP: SPS/PPS unavailable", "err", err)
		return
	}
	defer r.m.Release(s)
	var sps, pps []byte
	for sps == nil || pps == nil {
		select {
		case b, ok := <-s.ch:
			if !ok {
				return
			}
			switch nal := b[4:]; nal[0] & 0x1f {
			case 7:
				sps = append([]byte(nil), nal...)
			case 8:
				pps = append([]byte(nil), nal...)
			}
		case <-ctx.Done():
			slog.Warn("RTSP: SPS/PPS not received in time")
			return
		}
	}
	r.setParams(sps, pps)
}

func (r *rtspServer) setParams(sps, pps []byte) {
	for _, f := range r.feeds {
		if f.sd {
			continue // its own SPS/PPS, sent in-band by the encoder
		}
		// Read only when the description is rebuilt (ReloadDesc), right after.
		f.h264.SPS, f.h264.PPS = sps, pps
		f.stream.ReloadDesc()
	}
	r.mu.Lock()
	r.params = true
	r.mu.Unlock()
}

// OnDescribe returns the SDP of the requested path.
func (r *rtspServer) OnDescribe(ctx *gortsplib.ServerHandlerOnDescribeCtx) (*rbase.Response, *gortsplib.ServerStream, error) {
	if !r.authorized(ctx.Conn, ctx.Request) {
		return unauthorized(), nil, liberrors.ErrServerAuth{}
	}
	f := r.feed(ctx.Path)
	if f == nil {
		return &rbase.Response{StatusCode: rbase.StatusNotFound}, nil, nil
	}
	if res := r.refusal(ctx.Conn, ctx.Query, ctx.Path); res != nil {
		return res, nil, nil // before learnParams: the device is not touched
	}
	r.learnParams(context.Background())
	return &rbase.Response{StatusCode: rbase.StatusOK}, f.stream, nil
}

func (r *rtspServer) OnSetup(ctx *gortsplib.ServerHandlerOnSetupCtx) (*rbase.Response, *gortsplib.ServerStream, error) {
	if !r.authorized(ctx.Conn, ctx.Request) {
		return unauthorized(), nil, liberrors.ErrServerAuth{}
	}
	f := r.feed(ctx.Path)
	if f == nil {
		return &rbase.Response{StatusCode: rbase.StatusNotFound}, nil, nil
	}
	r.needsLease(ctx.Conn, ctx.Query)
	return &rbase.Response{StatusCode: rbase.StatusOK}, f.stream, nil
}

// OnPlay: one more reader on this stream.
func (r *rtspServer) OnPlay(ctx *gortsplib.ServerHandlerOnPlayCtx) (*rbase.Response, error) {
	f := r.feed(ctx.Path)
	if f == nil {
		return &rbase.Response{StatusCode: rbase.StatusNotFound}, nil
	}
	if res := r.refusal(ctx.Conn, ctx.Query, ctx.Path); res != nil {
		return res, nil
	}
	leased := r.needsLease(ctx.Conn, "")
	r.mu.Lock()
	if _, dup := r.sessions[ctx.Session]; !dup {
		r.sessions[ctx.Session] = f
		if leased {
			r.leased[ctx.Session] = true
		}
		r.mu.Unlock()
		f.addReader(r.m)
		talk := f.bMedia != nil && hasBackChannel(ctx.Session.Medias())
		if talk {
			r.listenBackChannel(ctx.Session, f)
		}
		slog.Info("RTSP reader connected", "path", f.name, "client", ctx.Conn.NetConn().RemoteAddr(), "talk", talk, "lease", leased)
	} else {
		r.mu.Unlock()
	}
	return &rbase.Response{StatusCode: rbase.StatusOK}, nil
}

func hasBackChannel(medias []*description.Media) bool {
	for _, m := range medias {
		if m.IsBackChannel {
			return true
		}
	}
	return false
}

// listenBackChannel forwards the A-law a client sends on its backchannel to
// the intercom speaker. Packets that arrive while no call is active (or before
// the device sends its own audio) are dropped by Media.SendAudio. On the
// push-to-talk path, the voice itself opens the call.
func (r *rtspServer) listenBackChannel(ss *gortsplib.ServerSession, f *rtspFeed) {
	var warned bool
	ss.OnPacketRTPAny(func(m *description.Media, _ format.Format, pkt *rtp.Packet) {
		if !m.IsBackChannel || len(pkt.Payload) == 0 {
			return
		}
		if f.ptt {
			f.voice(r.m)
		}
		err := r.m.SendAudio(pkt.Payload)
		if f.ptt && errors.Is(err, errNotTalking) {
			return // the call is opening: the first packets are expected to drop
		}
		if err != nil && !warned {
			warned = true // once per client: packets keep coming at 50/s
			slog.Info("RTSP talk: speaker audio dropped", "err", err)
		} else if err == nil {
			warned = false
		}
	})
}

// OnStreamWriteError: a packet could not be queued for a reader (its write
// queue is full: the reader is slower than the stream). Counted, logged
// sparingly (gortsplib's default logs every packet).
func (r *rtspServer) OnStreamWriteError(ctx *gortsplib.ServerHandlerOnStreamWriteErrorCtx) {
	if n := r.writeDropped.Add(1); n == 1 || n%1000 == 0 {
		slog.Warn("RTSP: packets dropped for a slow reader", "err", ctx.Error, "total", n)
	}
}

// sessionCloseReason: why gortsplib closed a session, for the log.
func sessionCloseReason(err error) string {
	if err == nil {
		return "closed"
	}
	return err.Error()
}

// OnSessionClose: the reader leaves (TEARDOWN, disconnect, timeout).
func (r *rtspServer) OnSessionClose(ctx *gortsplib.ServerHandlerOnSessionCloseCtx) {
	r.mu.Lock()
	f, ok := r.sessions[ctx.Session]
	delete(r.sessions, ctx.Session)
	delete(r.leased, ctx.Session)
	r.mu.Unlock()
	if ok {
		f.removeReader()
		slog.Info("RTSP reader left", "path", f.name, "reason", sessionCloseReason(ctx.Error))
	}
}

// OnConnClose forgets the connection's lease request.
func (r *rtspServer) OnConnClose(ctx *gortsplib.ServerHandlerOnConnCloseCtx) {
	r.mu.Lock()
	delete(r.connLease, ctx.Conn)
	r.mu.Unlock()
}

func (f *rtspFeed) addReader(m *Media) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.readers++
	if f.readers > 1 {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	go f.run(ctx, m)
}

func (f *rtspFeed) removeReader() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.readers--
	if f.readers <= 0 {
		f.readers = 0
		if f.cancel != nil {
			f.cancel()
			f.cancel = nil
		}
	}
}

// run subscribes this stream to the media while it has readers; it
// resubscribes if the media stops (intercom session lost, etc.) and readers
// are still waiting.
func (f *rtspFeed) run(ctx context.Context, m *Media) {
	for ctx.Err() == nil {
		err := f.pump(ctx, m)
		if ctx.Err() != nil {
			return
		}
		slog.Warn("RTSP: stream interrupted, retrying", "path", f.name, "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

func (f *rtspFeed) pump(ctx context.Context, m *Media) error {
	vs, err := m.Acquire(ctx)
	if err != nil {
		return err
	}
	defer m.Release(vs)
	if f.ptt {
		pctx, cancel := context.WithCancel(ctx)
		defer cancel()
		f.mu.Lock()
		f.pttCtx, f.pttStart = pctx, time.Now()
		start := f.pttStart
		f.mu.Unlock()
		defer f.pttStop(m)
		if f.sd {
			ffmpeg := f.srv.ffmpeg
			if ffmpeg == "" {
				return errors.New("SD video needs ffmpeg")
			}
			f.srv.mu.Lock()
			shutdown := f.srv.shutdown
			f.srv.mu.Unlock()
			out, err := sdTranscode(pctx, ffmpeg, vs.ch, shutdown)
			if err != nil {
				return err
			}
			return f.pumpVideo(pctx, &subscriber{ch: out}, start)
		}
		return f.pumpVideo(pctx, vs, start)
	}
	var as *subscriber
	if f.audio {
		if as, err = m.AcquireAudio(ctx); err != nil {
			return err
		}
		defer m.Release(as)
	}
	start := time.Now()
	done := make(chan error, 2)
	go func() { done <- f.pumpVideo(ctx, vs, start) }()
	if as != nil {
		go func() { done <- f.pumpAudio(ctx, as, start) }()
	}
	return <-done
}

var errMediaEnded = errors.New("media ended")

// audioEncoder: one per stream, so that successive calls on the push-to-talk
// path continue the same RTP sequence (a new encoder starts at a random
// sequence number, which readers count as lost packets).
func (f *rtspFeed) audioEncoder() (*rtplpcm.Encoder, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.aEnc == nil {
		enc, err := f.g711.CreateEncoder()
		if err != nil {
			return nil, err
		}
		f.aEnc = enc
	}
	return f.aEnc, nil
}

// voice: a backchannel packet arrived on the push-to-talk path. Opens the
// call if needed (without blocking the RTSP reader) and keeps it open.
func (f *rtspFeed) voice(m *Media) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pttLast = time.Now()
	if f.pttSub != nil || f.pttStarting || f.pttCtx == nil || f.pttLast.Before(f.pttHold) {
		return
	}
	f.pttStarting = true
	ctx, start := f.pttCtx, f.pttStart
	go func() {
		as, err := m.AcquireAudio(ctx) // start-talk
		f.mu.Lock()
		f.pttStarting = false
		if err != nil || ctx.Err() != nil || f.pttCtx != ctx || time.Now().Before(f.pttHold) {
			f.mu.Unlock()
			if as != nil {
				m.Release(as)
			}
			return
		}
		f.pttSub = as
		f.pttTimer = time.AfterFunc(pttIdle, func() { f.pttIdleCheck(m) })
		f.mu.Unlock()
		slog.Info("RTSP talk: voice on the backchannel, call opened", "path", f.name)
		_ = f.pumpAudio(ctx, as, start) // until the call ends or the stream stops
		f.mu.Lock()
		if f.pttSub == as {
			f.pttSub = nil
			if f.pttTimer != nil {
				f.pttTimer.Stop()
				f.pttTimer = nil
			}
		}
		f.mu.Unlock()
		m.Release(as) // no-op if already released
	}()
}

// pttIdleCheck ends the call once no voice came for pttIdle.
func (f *rtspFeed) pttIdleCheck(m *Media) {
	f.mu.Lock()
	as := f.pttSub
	if as == nil {
		f.mu.Unlock()
		return
	}
	if wait := pttIdle - time.Since(f.pttLast); wait > 0 {
		f.pttTimer = time.AfterFunc(wait, func() { f.pttIdleCheck(m) })
		f.mu.Unlock()
		return
	}
	f.pttSub, f.pttTimer = nil, nil
	f.mu.Unlock()
	slog.Info("RTSP talk: backchannel silent, call closed", "path", f.name)
	m.Release(as) // stop-talk; the audio pump then ends
}

// endCall ends the running call at once: the client said so (its Talk
// button), no need to wait pttIdle for its microphone packets to stop.
// Packets still in flight are ignored for pttHold. The stream goes on.
func (f *rtspFeed) endCall(m *Media) bool {
	f.mu.Lock()
	as := f.pttSub
	f.pttSub = nil
	if f.pttTimer != nil {
		f.pttTimer.Stop()
		f.pttTimer = nil
	}
	f.pttHold = time.Now().Add(pttHold)
	f.mu.Unlock()
	if as == nil {
		return false
	}
	slog.Info("RTSP talk: call ended by the client", "path", f.name)
	m.Release(as) // stop-talk; the audio pump then ends
	return true
}

// EndCalls ends the calls running on the push-to-talk paths (POST
// /api/talk/end); returns how many there were.
func (r *rtspServer) EndCalls() int {
	n := 0
	for _, f := range r.feeds {
		if f.ptt && f.endCall(r.m) {
			n++
		}
	}
	return n
}

// pttStop ends push-to-talk with the stream (last reader gone, media ended).
func (f *rtspFeed) pttStop(m *Media) {
	f.mu.Lock()
	as := f.pttSub
	f.pttSub, f.pttCtx = nil, nil
	if f.pttTimer != nil {
		f.pttTimer.Stop()
		f.pttTimer = nil
	}
	f.mu.Unlock()
	if as != nil {
		m.Release(as)
	}
}

// pumpVideo groups NAL units into access units (parameter sets + slice) and
// sends them over RTP, timestamped on arrival (90 kHz clock).
func (f *rtspFeed) pumpVideo(ctx context.Context, s *subscriber, start time.Time) error {
	enc, err := f.h264.CreateEncoder()
	if err != nil {
		return err
	}
	var au [][]byte
	for {
		select {
		case <-ctx.Done():
			return nil
		case b, ok := <-s.ch:
			if !ok {
				return errMediaEnded
			}
			nal := b[4:]
			au = append(au, nal)
			if t := nal[0] & 0x1f; t != 1 && t != 5 {
				continue // SPS/PPS/SEI: wait for the picture slice
			}
			pkts, err := enc.Encode(au)
			au = nil
			if err != nil {
				continue
			}
			ts := uint32(time.Since(start).Seconds() * 90000)
			for _, p := range pkts {
				p.Timestamp = ts
				_ = f.stream.WritePacketRTP(f.vMedia, p)
			}
		}
	}
}

// pumpAudio sends A-law as is (G.711, 8 kHz clock). Timestamps follow the
// sample count and are realigned to the wall clock after a gap.
func (f *rtspFeed) pumpAudio(ctx context.Context, s *subscriber, start time.Time) error {
	enc, err := f.audioEncoder()
	if err != nil {
		return err
	}
	var next uint32
	var started bool
	for {
		select {
		case <-ctx.Done():
			return nil
		case alaw, ok := <-s.ch:
			if !ok {
				return errMediaEnded
			}
			wall := uint32(time.Since(start).Seconds() * 8000)
			if !started || int64(wall)-int64(next) > 4000 { // > 0.5 s behind: realign
				next, started = wall, true
			}
			f.encMu.Lock()
			pkts, err := enc.Encode(alaw)
			f.encMu.Unlock()
			if err != nil {
				continue
			}
			for _, p := range pkts {
				p.Timestamp += next
				_ = f.stream.WritePacketRTP(f.aMedia, p)
			}
			next += uint32(len(alaw))
		}
	}
}
