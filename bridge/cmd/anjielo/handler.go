package main

// DP → state/event logic: value tables, payload decoders, DP handling, event firing
// and incoming commands.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	ringDPs   = map[string]bool{"154": true, "136": true}                               // doorbell_pic, doorbell_active
	motionDP  = "115"                                                                   // movement_detect_pic
	alarmDPs  = map[string]bool{"185": true, "212": true}                               // alarm_message, initiative_message
	debounce  = 5 * time.Second                                                         // minimum interval between two identical events
	unlockEvs = map[string]string{"235": photoLock, "236": photoGate, "148": photoLock} // event/<kind>_opened, image/<kind>; 148 = the 86121 lock relay echo
)

// Ordered maps: the order is the order of the options shown in Home Assistant.
type kv struct{ k, v string }

var (
	sensitivity   = []kv{{"0", "low"}, {"1", "medium"}, {"2", "high"}}
	sdStatus      = []kv{{"1", "normal"}, {"2", "error"}, {"3", "full"}, {"4", "formatting"}, {"5", "no_card"}}
	alarmInterval = []kv{{"0", "0s"}, {"1", "10s"}, {"2", "30s"}, {"3", "60s"}}
)

func lookup(m []kv, k string) (string, bool) {
	for _, e := range m {
		if e.k == k {
			return e.v, true
		}
	}
	return "", false
}

func reverse(m []kv, v string) (string, bool) {
	for _, e := range m {
		if e.v == v {
			return e.k, true
		}
	}
	return "", false
}

func values(m []kv) []string {
	out := make([]string, len(m))
	for i, e := range m {
		out[i] = e.v
	}
	return out
}

// alarmSubtypes maps raw alarm subtypes to event types. The order matters
// for the substring search in alarmSubtype.
var alarmSubtypes = []kv{
	{"motion", "motion"}, {"ad_pir", "motion"}, {"pir", "motion"}, {"md", "motion"},
	{"ipc_motion", "motion"}, {"ipc_pir", "motion"},
	{"human", "human"}, {"ad_people", "human"}, {"people", "human"}, {"person", "human"},
	{"ipc_human", "human"}, {"ipc_people", "human"},
	{"doorbell", "doorbell"}, {"ring", "doorbell"}, {"ipc_bell", "doorbell"}, {"bell", "doorbell"},
	{"ipc_doorbell", "doorbell"},
	{"sound", "sound"}, {"ad_sound", "sound"}, {"cry", "sound"}, {"ipc_sound", "sound"},
	{"tamper", "tamper"}, {"pull", "tamper"}, {"ipc_tamper", "tamper"},
	{"call", "call"}, {"invite", "call"}, {"ipc_call", "call"},
}

// alarmEventTypes is the list of event types declared to Home Assistant.
var alarmEventTypes = []string{"motion", "human", "doorbell", "sound", "tamper", "call", "unknown"}

// dpCodes names the known DPs (used by the DP probe logs).
var dpCodes = map[string]string{
	"106": "motion_sensitivity", "109": "sd_storge", "110": "sd_status",
	"115": "movement_detect_pic", "134": "motion_switch", "136": "doorbell_active",
	"154": "doorbell_pic", "168": "motion_area_switch", "169": "motion_area",
	"185": "alarm_message", "212": "initiative_message",
	"233": "door_status", "234": "door_unlock_ref", "235": "unlock_lock",
	"236": "unlock_gate", "239": "detection_zone", "241": "alarm_interval",
}

// ---------------------------------------------------------------- helpers

// pyStr renders a decoded JSON value as a string, in the format the published
// values use: integers without ".0", booleans as True/False, nil as None.
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e15 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		if x {
			return "True"
		}
		return "False"
	}
	return fmt.Sprint(v)
}

// truthy reports whether a decoded JSON value is non-empty / non-zero.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func b64Strict(s string) ([]byte, bool) {
	if s == "" || strings.ContainsAny(s, " \t\r\n") {
		return nil, false
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	return raw, err == nil
}

func isJPEG(b []byte) bool { return len(b) >= 3 && b[0] == 0xff && b[1] == 0xd8 && b[2] == 0xff }

// decodePayload decodes an event DP value. It returns the JPEG image if the
// value is one, and the scalar attributes of a JSON payload otherwise.
func decodePayload(value any) ([]byte, map[string]any) {
	attrs := map[string]any{}
	s, ok := value.(string)
	if !ok || s == "" {
		return nil, attrs
	}
	raw, isB64 := b64Strict(s)
	if isB64 && isJPEG(raw) {
		return raw, attrs
	}
	text := s
	if isB64 && len(raw) > 0 {
		text = strings.ToValidUTF8(string(raw), "�")
	}
	var parsed any
	if err := json.Unmarshal([]byte(text), &parsed); err == nil {
		if m, ok := parsed.(map[string]any); ok {
			for k, v := range m {
				switch v.(type) {
				case string, float64, bool:
					attrs[k] = v
				}
			}
			return nil, attrs
		}
	}
	attrs["data"] = truncRunes(text, 500)
	return nil, attrs
}

// decodeDoor decodes DP 233 (door list) into a summary and attributes.
func decodeDoor(value any) (string, map[string]any) {
	data := value
	if s, ok := value.(string); ok {
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			return truncRunes(s, 80), map[string]any{"raw": truncRunes(s, 200)}
		}
		data = v
	}
	m, ok := data.(map[string]any)
	if !ok {
		return truncRunes(pyStr(data), 80), map[string]any{}
	}
	names := []string{}
	if chs, ok := m["chs"].([]any); ok {
		for _, c := range chs {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			if n, ok := cm["n"]; ok && truthy(n) {
				names = append(names, pyStr(n))
			} else {
				names = append(names, "door "+pyStr(cm["id"]))
			}
		}
	}
	attrs := map[string]any{"doors": names, "cc": m["cc"], "res": m["res"], "err": m["err"]}
	summary := "?"
	if len(names) > 0 {
		summary = strings.Join(names, ", ")
	}
	if truthy(m["err"]) {
		summary += fmt.Sprintf(" (err=%s)", pyStr(m["err"]))
	}
	return summary, attrs
}

// decodeZone decodes DP 239 (detection zone, base64 of JSON
// [{ispoly, points[]}]) into a summary and attributes.
func decodeZone(value any) (string, map[string]any) {
	data := value
	if s, ok := value.(string); ok {
		txt := s
		if raw, ok := b64Strict(s); ok {
			txt = strings.ToValidUTF8(string(raw), "�")
		}
		var v any
		if err := json.Unmarshal([]byte(txt), &v); err != nil {
			return truncRunes(s, 80), map[string]any{"raw": truncRunes(s, 200)}
		}
		data = v
	}
	zones, ok := data.([]any)
	if !ok {
		zones = []any{data}
	}
	// Attributes of the first zone kept as before (vertex_count, ispoly, points).
	pts := []any{}
	var ispoly any
	if len(zones) > 0 {
		if z, ok := zones[0].(map[string]any); ok {
			if p, ok := z["points"].([]any); ok {
				pts = p
			}
			ispoly = z["ispoly"]
		}
	}
	n := len(pts) / 2
	summary := "none" // no detection zone defined
	if n > 0 {
		summary = "1 zone"
		if len(zones) > 1 {
			summary = fmt.Sprintf("%d zones", len(zones))
		}
	}
	return summary, map[string]any{"vertex_count": n, "ispoly": ispoly, "points": pts, "zones": zones}
}

// alarmSubtype classifies an alarm payload. `cmd` is checked first and `type`
// (the media type) last. It returns the event type and the raw subtype.
func alarmSubtype(attrs map[string]any) (string, string) {
	first := ""
	for _, key := range []string{"cmd", "event", "sub_type", "subtype", "action", "msg_type", "type"} {
		v, ok := attrs[key]
		if !ok || v == nil || v == "" {
			continue
		}
		raw := strings.ToLower(strings.TrimSpace(pyStr(v)))
		if first == "" {
			first = raw
		}
		if et, ok := lookup(alarmSubtypes, raw); ok {
			return et, raw
		}
		generic := ""
		for _, e := range alarmSubtypes {
			if strings.Contains(raw, e.k) {
				if e.v == "motion" {
					generic = e.v
				} else {
					return e.v, raw
				}
			}
		}
		if generic != "" {
			return generic, raw
		}
	}
	return "unknown", first
}

// dpPreview renders a short, log-friendly preview of a DP value (DP probe).
func dpPreview(value any) string {
	s, ok := value.(string)
	if !ok {
		b, _ := json.Marshal(value)
		return truncRunes(string(b), 160)
	}
	if s == "" {
		return "'' (empty)"
	}
	if raw, ok := b64Strict(s); ok && len(raw) >= 4 {
		if isJPEG(raw) {
			return fmt.Sprintf("<JPEG %dB>", len(raw))
		}
		head := raw
		if len(head) > 64 {
			head = head[:64]
		}
		for _, b := range head {
			if b < 9 || (b > 13 && b < 32) {
				h := raw
				if len(h) > 24 {
					h = h[:24]
				}
				return fmt.Sprintf("<raw %dB b64; hex=%x…>", len(raw), h)
			}
		}
		return "<b64→" + truncRunes(strings.ToValidUTF8(string(raw), "�"), 160) + ">"
	}
	return truncRunes(s, 200)
}

// ---------------------------------------------------------------- handler

// Publisher publishes a message on a topic. payload is a string, a []byte, or
// a value to be JSON-encoded (map/slice). retain keeps it as the topic's state.
type Publisher interface {
	Publish(topic string, payload any, retain bool)
}

// Handler turns device DPs into published states and events, and incoming
// commands into DP writes.
type Handler struct {
	cfg      *Config
	pub      Publisher
	photos   *photoStore
	snapshot func(kind, eventID string) // snapshot-on-event; nil = disabled
	setDP    func(dp string, value any)
	// writeDP: synchronous DP write (acknowledged by the intercom), for the
	// detection zones (zone.go).
	writeDP func(ctx context.Context, dp string, value any) error

	// mediaAcquire/mediaRelease: open the media (302 call) session briefly.
	// Set in main; nil in the tests. The 86121 ignores the unlock data point
	// write unless a media session is open (unlock_media).
	mediaAcquire func(ctx context.Context, fresh time.Duration) (*subscriber, error)
	mediaRelease func(s *subscriber)

	unlockDP string // data point written by open_lock (UnlockDP, default "235")

	mu        sync.Mutex
	zoneWait  chan any // SetZones waiting for the echo of DP 239
	lastEvent map[string]time.Time
	dpSeen    map[string]any
	now       func() time.Time

	avail string // "online" / "offline" ("" = unknown)
}

func NewHandler(cfg *Config, pub Publisher) *Handler {
	dp := cfg.UnlockDP
	if dp == "" {
		dp = "235" // the data point spoken by the tested DEKCE_IDS07_KXT_M70
	}
	return &Handler{cfg: cfg, pub: pub, unlockDP: dp, photos: newPhotoStore(),
		lastEvent: map[string]time.Time{}, dpSeen: map[string]any{}, now: time.Now}
}

// SetAvailability publishes the device availability, and on a change the
// time of that change first (availability_since: "offline since 06:58").
func (h *Handler) SetAvailability(v string) {
	h.mu.Lock()
	changed := h.avail != v
	h.avail = v
	now := h.now()
	h.mu.Unlock()
	if changed {
		h.pub.Publish(topicAvailabilitySince, now.Format(time.RFC3339), true)
	}
	h.pub.Publish(topicAvailability, v, true)
}

// Availability returns the last device availability ("" = unknown).
func (h *Handler) Availability() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.avail
}

// debounced returns true if key already fired less than debounce ago.
func (h *Handler) debounced(key string) bool {
	now := h.now()
	if last, ok := h.lastEvent[key]; ok && now.Sub(last) < debounce {
		return true
	}
	h.lastEvent[key] = now
	return false
}

func sortedKeys(dps map[string]any) []string {
	keys := make([]string, 0, len(dps))
	for k := range dps {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, ea := strconv.Atoi(keys[i])
		b, eb := strconv.Atoi(keys[j])
		if ea != nil || eb != nil {
			return keys[i] < keys[j]
		}
		return a < b
	})
	return keys
}

// HandleDPS processes a set of DP values. initial means a state snapshot
// (no event is fired).
func (h *Handler) HandleDPS(dps map[string]any, initial bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, dp := range sortedKeys(dps) {
		value := dps[dp]
		if h.cfg.DPProbe {
			prev, seen := h.dpSeen[dp]
			if !seen || !jsonEqual(prev, value) || initial {
				status := "CHANGED"
				if initial {
					status = "SNAPSHOT"
				} else if !seen {
					status = "new"
				}
				code, known := dpCodes[dp]
				flag := ""
				if !known {
					code, flag = "??? UNKNOWN", "  ⬅ UNKNOWN (to be identified!)"
				}
				slog.Info(fmt.Sprintf("[DP_PROBE] DP %-4s %-20s [%-8s] = %s%s", dp, code, status, dpPreview(value), flag))
			}
			h.dpSeen[dp] = value
		}
		if dp == "239" && h.zoneWait != nil {
			select { // the echo SetZones waits for
			case h.zoneWait <- value:
			default:
			}
		}
		switch {
		case dp == "134" || dp == "168":
			h.pub.Publish(stateTopic(switchKeys[dp]), map[bool]string{true: "true", false: "false"}[truthy(value)], true)
		case dp == "106":
			h.pub.Publish(stateTopic("motion_sensitivity"), labelOr(sensitivity, value), true)
		case dp == "110":
			h.pub.Publish(stateTopic("sd_card"), labelOr(sdStatus, value), true)
		case ringDPs[dp] && !initial && truthy(value):
			h.fire(photoDoorbell, value)
		case dp == motionDP && !initial && truthy(value) && value != "$":
			h.fire(photoMotion, value)
		case alarmDPs[dp] && !initial && truthy(value) && value != "$":
			h.fireAlarm(dp, value)
		case unlockEvs[dp] != "" && !initial && truthy(value):
			h.fireUnlock(dp)
		case dp == "233" && truthy(value):
			summary, attrs := decodeDoor(value)
			h.pub.Publish(stateTopic("doors"), summary, true)
			h.pub.Publish(stateTopic("doors_attr"), attrs, true)
		case dp == "239" && truthy(value):
			summary, attrs := decodeZone(value)
			h.pub.Publish(stateTopic("detection_zone"), summary, true)
			h.pub.Publish(stateTopic("detection_zone_attr"), attrs, true)
		case dp == "241":
			h.pub.Publish(stateTopic("alarm_interval"), labelOr(alarmInterval, value), true)
		}
	}
}

func labelOr(m []kv, value any) string {
	k := pyStr(value)
	if v, ok := lookup(m, k); ok {
		return v
	}
	return k
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// withAttrs merges attrs and fixed. Fixed keys win: event_type must remain a
// type declared to Home Assistant.
func withAttrs(attrs map[string]any, fixed map[string]any) map[string]any {
	out := make(map[string]any, len(attrs)+len(fixed))
	for k, v := range attrs {
		out[k] = v
	}
	for k, v := range fixed {
		out[k] = v
	}
	return out
}

// newEventID returns the id of a new event: its photo's notice carries it
// (image/<kind> "event_id"), so a client knows which event a photo is for,
// however late it comes.
func newEventID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// fire publishes a ring or motion event (and its image, if any).
func (h *Handler) fire(kind string, value any) {
	jpeg, attrs := decodePayload(value)
	if h.debounced(kind) {
		if jpeg != nil {
			h.publishPhoto(kind, jpeg, "") // no event of its own
		}
		return
	}
	id := newEventID()
	if jpeg != nil {
		h.publishPhoto(kind, jpeg, id)
	}
	slog.Info("Event " + kind)
	et := "detected"
	if kind == photoDoorbell {
		et = "ring"
	}
	h.pub.Publish(eventTopic(kind), withAttrs(attrs, map[string]any{"event_type": et, "event_id": id}), false)
	if jpeg == nil {
		h.snapshotAsync(kind, id)
	}
}

// fireUnlock publishes an unlock event (235 lock / 236 gate, on a True edge)
// and takes a photo of who is let in (image/gate, image/lock).
func (h *Handler) fireUnlock(dp string) {
	kind := unlockEvs[dp]
	if h.debounced("unlock/" + kind) {
		return
	}
	slog.Info(fmt.Sprintf("Unlock %s (DP %s)", kind, dp))
	id := newEventID()
	h.pub.Publish(eventTopic(kind+"_opened"), map[string]any{"event_type": "opened", "source": kind, "dp": dp, "event_id": id}, false)
	h.snapshotAsync(kind, id)
}

// fireAlarm publishes an alarm event (DP 185 / 212) and routes doorbell and
// motion subtypes to the ring / motion events.
func (h *Handler) fireAlarm(dp string, value any) {
	jpeg, attrs := decodePayload(value)
	etype, raw := alarmSubtype(attrs)
	// No duplicate photo: the device reports doorbell and detections through
	// DP 212; their image goes to the doorbell / motion photo entities. The
	// alert photo only keeps the other types (sound, tamper, unknown…).
	photo := alarmPhotoKind(etype)
	if h.debounced("alert/" + etype + "/" + raw) {
		if jpeg != nil {
			h.publishPhoto(photo, jpeg, "") // no event of its own
		}
		return
	}
	// One id for the alert and the doorbell / motion event it is routed to:
	// they are the same detection.
	id := newEventID()
	if jpeg != nil {
		h.publishPhoto(photo, jpeg, id)
	}
	if etype == "unknown" {
		slog.Info(fmt.Sprintf("[ALERT] DP %s UNKNOWN subtype (raw=%q) attrs=%v — add it to alarmSubtypes", dp, raw, attrs))
	} else {
		slog.Info(fmt.Sprintf("Alert event: %s (DP %s, raw=%q)", etype, dp, raw))
	}
	h.pub.Publish(eventTopic("alert"), withAttrs(attrs, map[string]any{"event_type": etype, "dp": dp, "raw_subtype": raw, "event_id": id}), false)
	switch etype {
	case "doorbell":
		h.pub.Publish(eventTopic("doorbell"), withAttrs(attrs, map[string]any{"event_type": "ring", "dp": dp, "raw_subtype": raw, "event_id": id}), false)
	case "motion", "human":
		h.pub.Publish(eventTopic("motion"), withAttrs(attrs, map[string]any{"event_type": "detected", "dp": dp, "raw_subtype": raw, "subtype": etype, "event_id": id}), false)
	}
	if jpeg == nil {
		h.snapshotAsync(photo, id)
	}
}

// alarmPhotoKind returns the photo entity (image/… topic suffix) for an alarm
// subtype.
func alarmPhotoKind(etype string) string {
	switch etype {
	case "doorbell":
		return photoDoorbell
	case "motion", "human":
		return photoMotion
	}
	return photoAlert
}

func (h *Handler) snapshotAsync(kind, eventID string) {
	if h.snapshot != nil {
		go h.snapshot(kind, eventID)
	}
}

// switchKeys maps the boolean DPs to their entity key (state/<key>, cmd/<key>).
var switchKeys = map[string]string{"134": "motion_detection", "168": "motion_zone"}

// HandleCommand handles POST /api/cmd/<key>: key is the entity key of the
// command_topic, payload the request body.
func (h *Handler) HandleCommand(key, payload string) {
	payload = strings.TrimSpace(payload)
	send := func(dp string, v any) {
		if h.setDP != nil {
			h.setDP(dp, v)
		}
	}
	switch key {
	case "open_lock":
		// The 86121 wires the lock to the "Accessory lock" relay, data point
		// 148, and ignores the unlock write unless a media session is open;
		// the tested DEKCE_IDS07_KXT_M70 unlocks on data point 235 without
		// that requirement (unlock_dp, unlock_media).
		if h.cfg.UnlockMedia && h.mediaAcquire != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if sub, err := h.mediaAcquire(ctx, 0); err == nil {
				defer h.mediaRelease(sub)
				defer func() { time.Sleep(2 * time.Second) }() // hold the session through the unlock pulse
			} else {
				slog.Warn("open_lock: no media session, sending the unlock data point anyway", "err", err)
			}
		}
		send(h.unlockDP, true)
	case "open_gate":
		send("236", true)
	case "motion_detection", "motion_zone":
		dp := "134"
		if key == "motion_zone" {
			dp = "168"
		}
		p := strings.ToLower(payload)
		send(dp, p == "true" || p == "on" || p == "1")
	case "motion_sensitivity":
		if k, ok := reverse(sensitivity, payload); ok {
			send("106", k) // string (Tuya enum)
		}
	case "alarm_interval":
		if k, ok := reverse(alarmInterval, payload); ok {
			n, _ := strconv.Atoi(k)
			send("241", n) // integer
		}
	default:
		slog.Warn(fmt.Sprintf("Ignored command: cmd/%s %s", key, payload))
	}
}
