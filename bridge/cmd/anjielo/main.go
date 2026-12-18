// Command anjielo is a local bridge between an Anjielo video intercom (Tuya
// protocol 3.4) and Home Assistant: device control, events, live video and
// audio, without any cloud round trip per session.
//
// The intercom accepts a single local session (TCP 6668): the bridge keeps it
// open for control (DPs) and opens the media stream on that same session only
// while someone is watching. Run with -h for the configuration variables.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	tuyalan "github.com/luukvisser/tuya-lan"
)

const usage = `anjielo - local bridge for the Anjielo video intercom

Usage: anjielo [-h]

Configuration is read from environment variables.

Device:
  TUYA_DEVICE_ID           device id (required)
  TUYA_IP                  intercom IP address (required)
  TUYA_LOCAL_KEY           local key (required), or TUYA_LOCAL_KEY_FILE
  DEVICE_PASSWORD          media login password, or DEVICE_PASSWORD_FILE
  DEVICES_JSON             optional file [{"id","key","ip","name"}] filling the above
  DEVICE_NAME              name shown in Home Assistant (default Intercom)
  DEVICE_MODEL             optional model shown in Home Assistant (not readable locally)
  TUYA_VERSION             Tuya protocol version: 3.4 (default) or 3.3, spoken by
                           the Anjielo Smart 86121 and its clones
  UNLOCK_DP                data point written by the open lock button (default 235;
                           148 = the Anjielo Smart 86121 "Accessory lock" relay)
  UNLOCK_MEDIA             1 = hold a media session open for the unlock pulse
                           (about 3 s), required by the 86121
  MEDIA_PEER_FROM_SESSION  1 = always send media to the session address (intercom behind
                           NAT); otherwise detected on the first video session

API and streams (all protected by the same token):
  API_ADDR                 HTTP API for the Home Assistant integration (default :8565, "" = off)
  RTSP_ADDR                RTSP server, paths /anjielo, /anjielo_video, /anjielo_talk
                           (push-to-talk) and /anjielo_talk_sd (push-to-talk, video
                           re-encoded in SD for slow links) (default :8564, "" = off)
                           RTSP user "anjielo", password = token
  API_TOKEN                token; if empty it is read from API_TOKEN_FILE
  API_TOKEN_FILE           token file (default api_token), generated (mode 0600) if missing
  STREAM_ADDR              raw H.264 HTTP stream for go2rtc (default "" = off)

Media:
  AUDIO_GAIN_DB            gain applied to the intercom audio (default 24, 0 = unchanged)
  TALK_ROTATE              reopen the talk session before the intercom's 2 min call
                           limit (default 110s, 0 = never)
  SNAPSHOT_ON_EVENT        take a photo on doorbell/motion/alert (default 1)
  SNAPSHOT_TIMEOUT         (default 20s)
  FFMPEG                   ffmpeg binary used for photos (default ffmpeg)
  PHOTO_DIR                directory where the last photo of each kind is kept across
                           restarts (default "" = memory only)

Diagnostics:
  LOG_LEVEL                debug (protocol traces and every data point the
                           intercom reports), info (default), warning, error
  DP_PROBE                 1 = log every data point at any log level

Durations accept Go syntax (5s, 2m) or a number of seconds.
`

type Config struct {
	DeviceID, IP, LocalKey, Password, Name string
	Model                                  string // optional, set by the user
	TuyaVersion                            string // Tuya protocol version: "3.4" (default) or "3.3"
	UnlockDP                               string // data point written by the open lock button ("235")
	UnlockMedia                            bool   // hold a media session open for the unlock pulse
	DPProbe                                bool

	StreamAddr, FFmpeg  string
	Linger, SnapTimeout time.Duration
	SnapshotOnEvent     bool
	PhotoSeries         int // photos after the first one of an event (0 = off)
	AudioGainDB         float64
	PeerFromSession     bool
	RTSPAddr, APIToken  string
	APIAddr             string
}

func envDur(k string, def time.Duration) time.Duration {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	if d, err := time.ParseDuration(v); err == nil {
		return d
	}
	if n, err := strconv.ParseFloat(v, 64); err == nil {
		return time.Duration(n * float64(time.Second))
	}
	return def
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func isOn(v string) bool {
	switch strings.ToLower(v) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

func loadConfig() (*Config, error) {
	cfg := &Config{
		DeviceID:        os.Getenv("TUYA_DEVICE_ID"),
		IP:              os.Getenv("TUYA_IP"),
		Name:            os.Getenv("DEVICE_NAME"),
		Model:           strings.TrimSpace(os.Getenv("DEVICE_MODEL")),
		TuyaVersion:     strings.TrimSpace(os.Getenv("TUYA_VERSION")),
		UnlockDP:        strings.TrimSpace(os.Getenv("UNLOCK_DP")),
		UnlockMedia:     isOn(os.Getenv("UNLOCK_MEDIA")),
		DPProbe:         isOn(os.Getenv("DP_PROBE")) || logLevel(os.Getenv("LOG_LEVEL")) == slog.LevelDebug,
		FFmpeg:          env("FFMPEG", "ffmpeg"),
		Linger:          5 * time.Second,
		SnapTimeout:     envDur("SNAPSHOT_TIMEOUT", 20*time.Second),
		SnapshotOnEvent: isOn(env("SNAPSHOT_ON_EVENT", "1")),
		PhotoSeries:     4,
		AudioGainDB:     24,
		PeerFromSession: isOn(os.Getenv("MEDIA_PEER_FROM_SESSION")),
	}
	if v, err := strconv.ParseFloat(os.Getenv("AUDIO_GAIN_DB"), 64); err == nil {
		cfg.AudioGainDB = v
	}
	cfg.RTSPAddr = ":8564"
	cfg.APIAddr = ":8565"
	if v, ok := os.LookupEnv("API_ADDR"); ok {
		cfg.APIAddr = v
	}
	if v, ok := os.LookupEnv("RTSP_ADDR"); ok {
		cfg.RTSPAddr = v
	}
	if v, ok := os.LookupEnv("STREAM_ADDR"); ok {
		cfg.StreamAddr = v
	}
	var err error
	if cfg.LocalKey, err = secret("TUYA_LOCAL_KEY"); err != nil {
		return nil, err
	}
	if path := os.Getenv("DEVICES_JSON"); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var devs []struct{ ID, Key, IP, Name string }
		if err := json.Unmarshal(raw, &devs); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		for _, d := range devs {
			if cfg.DeviceID != "" && d.ID != cfg.DeviceID {
				continue
			}
			cfg.DeviceID = d.ID
			if cfg.IP == "" {
				cfg.IP = d.IP
			}
			if cfg.LocalKey == "" {
				cfg.LocalKey = d.Key
			}
			if cfg.Name == "" {
				cfg.Name = d.Name
			}
			break
		}
	}
	if cfg.Password, err = secret("DEVICE_PASSWORD"); err != nil {
		return nil, err
	}
	if cfg.Name == "" {
		cfg.Name = "Intercom"
	}
	var missing []string
	for k, v := range map[string]string{"device_id": cfg.DeviceID, "ip": cfg.IP, "local_key": cfg.LocalKey} {
		if v == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return nil, errors.New("incomplete configuration, missing: " + strings.Join(missing, ", "))
	}
	switch cfg.TuyaVersion {
	case "", "3.4":
		cfg.TuyaVersion = "3.4"
	case "3.3":
	default:
		return nil, fmt.Errorf("unsupported TUYA_VERSION %q (want 3.3 or 3.4)", cfg.TuyaVersion)
	}
	if cfg.UnlockDP == "" {
		cfg.UnlockDP = "235"
	}
	if n, err := strconv.Atoi(cfg.UnlockDP); err != nil || n < 0 {
		return nil, fmt.Errorf("unsupported UNLOCK_DP %q (want a data point number)", cfg.UnlockDP)
	}
	cfg.APIToken = strings.TrimSpace(os.Getenv("API_TOKEN"))
	if cfg.APIToken == "" && (cfg.APIAddr != "" || cfg.RTSPAddr != "") {
		if cfg.APIToken, err = loadOrCreateToken(env("API_TOKEN_FILE", "api_token")); err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

// logLevel parses LOG_LEVEL (debug, info, warning/warn, error; any case).
func logLevel(v string) slog.Level {
	switch strings.ToLower(v) {
	case "debug":
		return slog.LevelDebug
	case "warning", "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	}
	return slog.LevelInfo
}

func main() {
	flag.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	flag.Parse()
	level := logLevel(os.Getenv("LOG_LEVEL"))
	if level == slog.LevelDebug {
		tuyalan.Debugf = func(f string, a ...any) { slog.Debug(fmt.Sprintf(f, a...)) }
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))

	cfg, err := loadConfig()
	if err != nil {
		slog.Error(err.Error())
		os.Exit(2)
	}
	slog.Info("anjielo bridge starting", "version", version, "device", cfg.DeviceID, "ip", cfg.IP,
		"device_password", cfg.Password != "")

	slog.Info("Only tested with the Anjielo " + testedModel + " monitor; other Tuya intercoms may work partially")
	if cfg.TuyaVersion != "3.4" {
		slog.Info("Tuya protocol version set by TUYA_VERSION", "version", cfg.TuyaVersion)
	}

	hub := NewHub()
	h := NewHandler(cfg, hub)
	if dir := os.Getenv("PHOTO_DIR"); dir != "" {
		h.LoadPhotos(dir)
	}
	dev := NewDevice(cfg, h)

	// On-demand media on the same session.
	media := NewMedia(dev)
	media.Linger = cfg.Linger
	h.mediaAcquire = media.AcquireFresh
	h.mediaRelease = media.Release
	media.RotateAfter = envDur("TALK_ROTATE", 110*time.Second)
	if cfg.AudioGainDB != 0 {
		media.gain = gainTable(cfg.AudioGainDB)
		slog.Info("Audio gain", "dB", cfg.AudioGainDB)
	}
	dev.OnFrame = media.OnFrame
	dev.OnAudio = media.OnAudio
	media.extraStatus = func() map[string]any {
		c := dev.Client()
		if c == nil {
			return nil
		}
		st := c.Snapshot()
		other := map[string]int{}
		for k, v := range st.Other {
			other[fmt.Sprintf("%#08x", k)] = v
		}
		return map[string]any{"video": st.Video, "audio": st.Audio, "reads": st.Reads,
			"open_errors": st.OpenErrors, "malformed": st.Malformed, "conversations": st.Conversations,
			"datagrams": st.RouterDatagrams, "queue_full": st.RouterQueueFull, "other_cmds": other}
	}
	dev.OnMediaEnd = func(err error) { media.ended(err.Error()) }
	dev.OnSessionEnd = func() { media.ended("intercom session lost") }
	snap := NewSnapshotter(media, cfg.FFmpeg, cfg.SnapTimeout)
	snap.SeriesCount = cfg.PhotoSeries
	if cfg.SnapshotOnEvent {
		if _, err := exec.LookPath(cfg.FFmpeg); err != nil {
			slog.Warn("ffmpeg not found: snapshot on event disabled", "ffmpeg", cfg.FFmpeg)
		} else {
			h.snapshot = snap.publishTo(h)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if cfg.StreamAddr != "" {
		startStreamServer(ctx, cfg.StreamAddr, media, snap)
	}
	var lease *viewerLease
	var endCalls func() int
	if cfg.RTSPAddr != "" {
		rs, err := newRTSPServerFFmpeg(media, cfg.RTSPAddr, cfg.APIToken, cfg.FFmpeg)
		if err != nil {
			slog.Error("RTSP server", "err", err)
		} else {
			defer rs.Close()
			lease = newViewerLease()
			rs.setGuards(lease, func() bool { return h.Availability() == "online" })
			rs.setShutdown(ctx.Done())
			endCalls = rs.EndCalls
		}
	}
	if cfg.APIAddr != "" {
		var grab func(context.Context) ([]byte, error)
		if _, err := exec.LookPath(cfg.FFmpeg); err == nil {
			grab = snap.Grab // zone card's picture (GET /api/snapshot)
		}
		startAPIServer(ctx, cfg.APIAddr, &apiServer{cfg: cfg, h: h, hub: hub, token: cfg.APIToken, lease: lease, endCalls: endCalls, wake: dev.Wake, grab: grab})
	}
	hub.Publish(topicBridge, "online", true)
	dev.Run(ctx)

	slog.Info("Stopping")
	hub.Publish(topicBridge, "offline", true)
}
