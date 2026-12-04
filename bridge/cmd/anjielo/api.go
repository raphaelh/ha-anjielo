package main

// HTTP API of the bridge for the Home Assistant integration. Everything the
// Handler publishes (state, events, photos) goes through the Hub, which keeps
// the last retained message of each topic and broadcasts it live.
//
//	GET  /api/health        no token: the bridge is alive (watchdog), device state
//	GET  /api/info          identity, version, api_version, RTSP paths
//	GET  /api/discovery     entities [{component, key, config}]
//	GET  /api/state         last retained state {relative topic: payload}
//	GET  /api/events        SSE stream: {"topic","payload","retain"} on each publish
//	POST /api/cmd/{key}     command for the entity key (body = payload)
//	POST /api/cmd/detection_zone  detection zones (DP 239, zone.go), synchronous:
//	                        body {"zones":[{"points":[x1,y1,…,x8,y8]}, …]}, 1 to 4
//	                        zones, integers 0-100 (% of the picture). 200
//	                        {"zones":[…]} as the intercom echoed them (it rounds
//	                        some x by 1), 400 invalid (nothing written), 503
//	                        intercom disconnected, 504 no echo.
//	GET  /api/snapshot      a JPEG picture from the live stream (opens the media
//	                        for it, which also brings DP 239 in the DP burst);
//	                        503 intercom disconnected or no picture, 404 without
//	                        ffmpeg. /api/info has "snapshot": true when available.
//	GET  /api/image/{kind}  latest photo (doorbell|motion|alert|gate|lock) as JPEG;
//	                        ?event=<event_id>&index=<n>: photo n of that event's
//	                        series (the last 3 series of each kind are kept)
//	POST /api/viewer        viewer lease (lease.go): {"id": "<viewer>", "seconds": 90};
//	                        seconds 0 ends that viewer's lease. /api/info has
//	                        "viewer_lease": true when the bridge knows it. While
//	                        the intercom is offline, a lease also asks for a
//	                        connection attempt now (Device.Wake), not at the end
//	                        of the reconnection pause (up to 60 s).
//	POST /api/talk/end      ends the push-to-talk calls at once (the talk card's
//	                        Talk button released) instead of after 2 s without
//	                        microphone packets. /api/info has "talk_end": true.
//
// Topics (all relative): bridge, availability, availability_since (RFC 3339
// time of the last availability change), state/<key>, event/<key>,
// image/<kind> (notice {"time","size","event_id"} once a new photo is ready;
// the JPEG itself is served by /api/image/<kind>). Each event carries an
// "event_id"; the notice of the photo taken for it carries the same one (left
// out for a photo with no event of its own), so a client attaches a photo to
// its event however late it comes (a doorbell photo: up to ~1 min).
// photos/<kind> (not retained): after an event's first photo, one notice per
// photo of its series {"time","size","width","height","event_id","index"}.
//
// Token: "Authorization: Bearer <API_TOKEN>" header (?token= on /api/events only:
// EventSource cannot set a header). Five wrong tokens in a row block the address
// for a minute (429).

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type hubMsg struct {
	Topic   string `json:"topic"`
	Payload string `json:"payload"`
	Retain  bool   `json:"retain"`
}

// apiVersion is bumped on any incompatible change of the API (topics, keys,
// values); the integration refuses a bridge whose version it does not know.
const apiVersion = 1

// SSE keep-alive: a comment line every ssePing; each write must complete
// within sseWriteTimeout (a stuck client is dropped). Variables for the tests.
var (
	ssePing         = 25 * time.Second
	sseWriteTimeout = 10 * time.Second
)

// Hub is a Publisher that retains and broadcasts.
type Hub struct {
	mu       sync.Mutex
	retained map[string]string
	subs     map[chan hubMsg]struct{}
}

func NewHub() *Hub {
	return &Hub{retained: map[string]string{}, subs: map[chan hubMsg]struct{}{}}
}

func payloadString(payload any) string {
	switch v := payload.(type) {
	case string:
		return v
	case []byte:
		return string(v)
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

func (hb *Hub) Publish(topic string, payload any, retain bool) {
	msg := hubMsg{Topic: topic, Payload: payloadString(payload), Retain: retain}
	hb.mu.Lock()
	if retain {
		hb.retained[topic] = msg.Payload
	}
	for ch := range hb.subs {
		select {
		case ch <- msg:
		default:
			// Too slow: cut it off rather than block the bridge or let it miss a
			// message unknowingly. Its stream ends; the client reconnects and
			// reads the whole state again.
			delete(hb.subs, ch)
			close(ch)
			slog.Warn("SSE client too slow, disconnected", "buffered", hubBuffer)
		}
	}
	hb.mu.Unlock()
}

// hubBuffer is how many messages a subscriber may lag behind before it is cut off.
const hubBuffer = 256

func (hb *Hub) subscribe() chan hubMsg {
	ch := make(chan hubMsg, hubBuffer)
	hb.mu.Lock()
	hb.subs[ch] = struct{}{}
	hb.mu.Unlock()
	return ch
}

func (hb *Hub) unsubscribe(ch chan hubMsg) {
	hb.mu.Lock()
	delete(hb.subs, ch)
	hb.mu.Unlock()
}

func (hb *Hub) snapshot() map[string]string {
	hb.mu.Lock()
	defer hb.mu.Unlock()
	out := map[string]string{}
	for t, p := range hb.retained {
		out[t] = p
	}
	return out
}

type apiServer struct {
	cfg   *Config
	h     *Handler
	hub   *Hub
	token string
	lease *viewerLease // nil: no RTSP server, /api/viewer answers 404
	// endCalls: ends the push-to-talk calls (rtspServer.EndCalls); nil: no
	// RTSP server, /api/talk/end answers 404.
	endCalls func() int
	// wake: asks for a connection attempt now (Device.Wake); nil: none.
	wake func() bool
	// grab: a JPEG from the live stream (Snapshotter.Grab); nil: no ffmpeg,
	// /api/snapshot answers 404.
	grab func(context.Context) ([]byte, error)
}

func (a *apiServer) authorized(r *http.Request) bool {
	if a.token == "" {
		return true
	}
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if got == "" && r.URL.Path == "/api/events" {
		got = r.URL.Query().Get("token") // EventSource cannot set a header
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(a.token)) == 1
}

func (a *apiServer) handler() http.Handler {
	mux := http.NewServeMux()
	limiter := newAuthLimiter()
	auth := func(f http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			host := remoteHost(r)
			if limiter.blocked(host) {
				http.Error(w, "too many wrong tokens, try again later", http.StatusTooManyRequests)
				return
			}
			if !a.authorized(r) {
				limiter.failed(host)
				w.Header().Set("WWW-Authenticate", `Bearer realm="anjielo"`)
				http.Error(w, "invalid token", http.StatusUnauthorized)
				return
			}
			limiter.succeeded(host)
			f(w, r)
		}
	}
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) {
		device := a.h.Availability()
		if device == "" {
			device = "unknown"
		}
		writeJSON(w, map[string]any{"status": "ok", "device": device})
	})
	mux.HandleFunc("GET /api/info", auth(func(w http.ResponseWriter, _ *http.Request) {
		info := map[string]any{
			"device_id": a.cfg.DeviceID, "name": a.cfg.Name, "version": version,
			"api_version": apiVersion, "manufacturer": "Anjielo (Tuya)", "viewer_lease": a.lease != nil,
			"talk_end": a.endCalls != nil, "snapshot": a.grab != nil,
			"rtsp": map[string]any{"addr": a.cfg.RTSPAddr, "user": rtspUser,
				"paths": map[string]string{"av": rtspPathAV, "video": rtspPathVideo, "talk": rtspPathTalk, "talk_sd": rtspPathSD}},
		}
		if a.cfg.Model != "" {
			info["model"] = a.cfg.Model // given by the user: not readable locally
		}
		writeJSON(w, info)
	}))
	mux.HandleFunc("GET /api/discovery", auth(func(w http.ResponseWriter, _ *http.Request) {
		var out []map[string]any
		for _, e := range Discovery() {
			out = append(out, map[string]any{"component": e.component, "key": e.key, "config": e.conf})
		}
		writeJSON(w, out)
	}))
	mux.HandleFunc("GET /api/state", auth(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, a.hub.snapshot())
	}))
	mux.HandleFunc("GET /api/image/{kind}", auth(func(w http.ResponseWriter, r *http.Request) {
		kind, q := r.PathValue("kind"), r.URL.Query()
		var p photo
		var ok bool
		if q.Has("event") || q.Has("index") {
			idx, _ := strconv.Atoi(q.Get("index"))
			p, ok = a.h.photos.seriesPhoto(kind, q.Get("event"), idx)
		} else {
			p, ok = a.h.photos.get(kind)
		}
		if !ok {
			http.Error(w, "no photo", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Last-Modified", p.at.UTC().Format(http.TimeFormat))
		_, _ = w.Write(p.jpeg)
	}))
	mux.HandleFunc("POST /api/cmd/{key}", auth(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		key := r.PathValue("key")
		slog.Info("API command", "cmd", key, "payload", strings.TrimSpace(string(body)), "client", r.RemoteAddr)
		a.h.HandleCommand(key, string(body))
		w.WriteHeader(http.StatusAccepted)
	}))
	mux.HandleFunc("POST /api/cmd/detection_zone", auth(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		slog.Info("API command", "cmd", "detection_zone", "payload", strings.TrimSpace(string(body)), "client", r.RemoteAddr)
		ctx, cancel := context.WithTimeout(r.Context(), zoneEchoTimeout)
		defer cancel()
		zones, err := a.h.SetZones(ctx, body)
		switch {
		case errors.Is(err, errBadZones):
			slog.Warn("Detection zones refused, nothing written", "err", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
		case errors.Is(err, errNoSession):
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		case err != nil:
			slog.Warn("Detection zones written, no echo", "err", err)
			http.Error(w, err.Error(), http.StatusGatewayTimeout)
		default:
			slog.Info("Detection zones written", "zones", len(zones))
			writeJSON(w, map[string]any{"zones": zones})
		}
	}))
	mux.HandleFunc("GET /api/snapshot", auth(func(w http.ResponseWriter, r *http.Request) {
		if a.grab == nil {
			http.NotFound(w, r)
			return
		}
		if a.h.Availability() != "online" {
			http.Error(w, errNoSession.Error(), http.StatusServiceUnavailable)
			return
		}
		jpeg, err := a.grab(r.Context())
		if err != nil {
			slog.Warn("API snapshot failed", "err", err)
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(jpeg)
	}))
	mux.HandleFunc("POST /api/viewer", auth(func(w http.ResponseWriter, r *http.Request) {
		if a.lease == nil {
			http.NotFound(w, r)
			return
		}
		var req struct {
			ID      string  `json:"id"`
			Seconds float64 `json:"seconds"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || req.ID == "" || len(req.ID) > 64 {
			http.Error(w, `body: {"id": "<viewer>", "seconds": <n>}`, http.StatusBadRequest)
			return
		}
		d := time.Duration(req.Seconds * float64(time.Second))
		if d > 0 && a.wake != nil && a.h.Availability() != "online" {
			a.wake() // someone wants to watch: try the intercom now
		}
		if a.lease.Renew(req.ID, d) {
			slog.Info("Viewer lease: someone is watching", "viewer", req.ID, "seconds", req.Seconds)
		} else if d <= 0 {
			slog.Info("Viewer lease: view closed", "viewer", req.ID)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("POST /api/talk/end", auth(func(w http.ResponseWriter, r *http.Request) {
		if a.endCalls == nil {
			http.NotFound(w, r)
			return
		}
		if n := a.endCalls(); n == 0 {
			slog.Debug("Talk end: no call running")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /api/events", auth(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-store")
		ch := a.hub.subscribe()
		defer a.hub.unsubscribe(ch)
		slog.Info("SSE client connected", "client", r.RemoteAddr)
		defer slog.Info("SSE client left", "client", r.RemoteAddr)
		ping := time.NewTicker(ssePing) // keeps the connection open (proxies)
		defer ping.Stop()
		// write sends one SSE chunk. The write deadline is renewed for every
		// chunk: a deadline set once would expire and kill the stream at the
		// first ping.
		write := func(chunk string) error {
			_ = rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
			if _, err := fmt.Fprint(w, chunk); err != nil {
				return err
			}
			return rc.Flush()
		}
		send := func(event string, v any) error {
			b, _ := json.Marshal(v)
			return write(fmt.Sprintf("event: %s\ndata: %s\n\n", event, b))
		}
		if send("hello", map[string]any{"device_id": a.cfg.DeviceID}) != nil {
			return
		}
		for {
			select {
			case <-r.Context().Done():
				return
			case <-ping.C:
				if write(": ping\n\n") != nil {
					return
				}
			case m, ok := <-ch:
				if !ok {
					return // cut off for lagging behind: the client reconnects
				}
				if send("msg", m) != nil {
					return
				}
			}
		}
	}))
	return mux
}

func startAPIServer(ctx context.Context, addr string, a *apiServer) {
	srv := &http.Server{Addr: addr, Handler: a.handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	go func() {
		slog.Info("API", "addr", addr, "token", a.token != "")
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("API server", "err", err)
		}
	}()
}
