package main

// Local HTTP server: on-demand source for go2rtc.
//
//	GET /stream.h264  raw Annex-B H.264 stream (go2rtc source http://…)
//	GET /audio.wav    A-law 8 kHz mono audio as a continuous WAV (second go2rtc source)
//	GET /snapshot.jpg JPEG picture (opens media just long enough for one picture)
//	GET /status       media state as JSON
//
// go2rtc only reads the source while it has a viewer: first viewer →
// OpenMedia; last one gone → CloseMedia after Media.Linger.

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"
)

func streamHandler(m *Media, snap *Snapshotter) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /stream.h264", func(w http.ResponseWriter, r *http.Request) {
		s, err := m.Acquire(r.Context())
		if err != nil {
			slog.Warn("stream refused", "client", r.RemoteAddr, "err", err)
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		defer m.Release(s)
		slog.Info("Stream consumer connected", "client", r.RemoteAddr)
		defer slog.Info("Stream consumer left", "client", r.RemoteAddr)
		w.Header().Set("Content-Type", "video/h264")
		w.Header().Set("Cache-Control", "no-store")
		rc := http.NewResponseController(w)
		for {
			select {
			case <-r.Context().Done():
				return
			case b, ok := <-s.ch:
				if !ok {
					return // media ended
				}
				_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if _, err := w.Write(b); err != nil {
					return
				}
				// Flush once nothing more is pending.
				if len(s.ch) == 0 {
					if err := rc.Flush(); err != nil {
						return
					}
				}
			}
		}
	})
	mux.HandleFunc("GET /audio.wav", func(w http.ResponseWriter, r *http.Request) {
		s, err := m.AcquireAudio(r.Context())
		if err != nil {
			slog.Warn("audio refused", "client", r.RemoteAddr, "err", err)
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		defer m.Release(s)
		slog.Info("Audio consumer connected", "client", r.RemoteAddr)
		defer slog.Info("Audio consumer left", "client", r.RemoteAddr)
		w.Header().Set("Content-Type", "audio/wav")
		w.Header().Set("Cache-Control", "no-store")
		if err := serveALaw(r.Context(), w, s.ch); err != nil {
			slog.Debug("audio ended", "err", err)
		}
	})
	mux.HandleFunc("GET /snapshot.jpg", func(w http.ResponseWriter, r *http.Request) {
		jpeg, err := snap.Grab(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpeg)
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(m.Status())
	})
	return mux
}

// serveALaw writes an A-law WAV paced in real time (8000 B/s): the device's
// audio when it sends some (after start-talk, or during a call), silence
// otherwise, since a track with no data would stall some players. Jitter
// buffer ≤ 1 s.
func serveALaw(ctx context.Context, w http.ResponseWriter, in <-chan []byte) error {
	rc := http.NewResponseController(w)
	if _, err := w.Write(wavHeaderALaw()); err != nil {
		return err
	}
	const rate, maxFIFO = 8000, 8000
	var fifo []byte
	start := time.Now()
	var written int64
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case alaw, ok := <-in:
			if !ok {
				return nil // media ended
			}
			fifo = append(fifo, alaw...)
			if len(fifo) > maxFIFO {
				fifo = fifo[len(fifo)-maxFIFO:]
			}
			continue
		case <-tick.C:
		}
		due := int64(time.Since(start).Seconds()*rate) - written
		if due <= 0 {
			continue
		}
		out := make([]byte, due)
		n := copy(out, fifo)
		fifo = fifo[n:]
		for i := n; i < len(out); i++ {
			out[i] = alawSilence
		}
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := w.Write(out); err != nil {
			return err
		}
		if err := rc.Flush(); err != nil {
			return err
		}
		written += due
	}
}

func startStreamServer(ctx context.Context, addr string, m *Media, snap *Snapshotter) {
	srv := &http.Server{Addr: addr, Handler: streamHandler(m, snap), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	go func() {
		slog.Info("On-demand local stream", "url", "http://"+addr+"/stream.h264")
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("stream server", "err", err)
		}
	}()
}
