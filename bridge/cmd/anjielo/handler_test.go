package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

type msg struct {
	topic, payload string
	retain         bool
}

type fakePub struct{ msgs []msg }

func (f *fakePub) Publish(topic string, payload any, retain bool) {
	var s string
	switch v := payload.(type) {
	case string:
		s = v
	case []byte:
		s = string(v)
	default:
		b, _ := json.Marshal(v)
		s = string(b)
	}
	f.msgs = append(f.msgs, msg{topic, s, retain})
}

func (f *fakePub) last(topic string) (msg, bool) {
	for i := len(f.msgs) - 1; i >= 0; i-- {
		if f.msgs[i].topic == topic {
			return f.msgs[i], true
		}
	}
	return msg{}, false
}

func (f *fakePub) count(topic string) int {
	n := 0
	for _, m := range f.msgs {
		if m.topic == topic {
			n++
		}
	}
	return n
}

func newTestHandler() (*Handler, *fakePub, *time.Time) {
	cfg := &Config{DeviceID: "dev", Name: "Intercom"}
	p := &fakePub{}
	h := NewHandler(cfg, p)
	now := time.Unix(1000, 0)
	h.now = func() time.Time { return now }
	return h, p, &now
}

const base = "" // topics are relative

// withoutEventID checks that an event payload has an event_id and returns it
// without that (random) field.
func withoutEventID(t *testing.T, payload string) string {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(payload), &v); err != nil {
		t.Fatal(err)
	}
	if id, _ := v["event_id"].(string); len(id) != 12 {
		t.Errorf("event_id = %v in %s", v["event_id"], payload)
	}
	delete(v, "event_id")
	b, _ := json.Marshal(v)
	return string(b)
}

// A real QueryDPS snapshot, JSON as sent by the device.
const queryJSON = `{"106":"2","109":"61066112|169344|60896768","110":1,"134":true,"168":true,
"233":"{\"chs\":[{\"id\":0,\"n\":\"Door 1\"}],\"cc\":0,\"res\":1,\"err\":0}","234":"{,235,236,}",
"235":false,"236":false,"241":1}`

func TestInitialSnapshotStates(t *testing.T) {
	h, p, _ := newTestHandler()
	var dps map[string]any
	if err := json.Unmarshal([]byte(queryJSON), &dps); err != nil {
		t.Fatal(err)
	}
	h.HandleDPS(dps, true)
	want := map[string]string{
		"state/motion_detection": "true", "state/motion_zone": "true", "state/motion_sensitivity": "high",
		"state/sd_card": "normal", "state/alarm_interval": "10s", "state/doors": "Door 1",
	}
	for k, v := range want {
		m, ok := p.last(base + k)
		if !ok || m.payload != v || !m.retain {
			t.Errorf("%s = %+v, want %q retained", k, m, v)
		}
	}
	for _, ev := range []string{"event/lock_opened", "event/gate_opened", "event/doorbell", "event/motion", "event/alert"} {
		if p.count(base+ev) != 0 {
			t.Errorf("initial snapshot must not emit %s", ev)
		}
	}
	for _, m := range p.msgs {
		if len(m.topic) > 3 && m.topic[:3] == "dp/" {
			t.Errorf("raw data points are not part of the API: %s", m.topic)
		}
	}
}

func TestZone239(t *testing.T) {
	h, p, _ := newTestHandler()
	z := base64.StdEncoding.EncodeToString([]byte(`[{"ispoly":0,"points":[10,45,45,32,97,13,97,55]}]`))
	h.HandleDPS(map[string]any{"239": z}, false)
	if m, _ := p.last(base + "state/detection_zone"); m.payload != "1 zone" {
		t.Errorf("state/detection_zone = %q", m.payload)
	}
	m, _ := p.last(base + "state/detection_zone_attr")
	var attrs map[string]any
	_ = json.Unmarshal([]byte(m.payload), &attrs)
	if attrs["vertex_count"] != float64(4) || attrs["ispoly"] != float64(0) {
		t.Errorf("detection_zone_attr = %s", m.payload)
	}
}

// DP 239 = base64("[]"): no detection zone defined.
func TestZoneNone(t *testing.T) {
	h, p, _ := newTestHandler()
	h.HandleDPS(map[string]any{"239": "W10="}, false)
	if m, _ := p.last(base + "state/detection_zone"); m.payload != "none" {
		t.Errorf("state/detection_zone = %q", m.payload)
	}
}

func TestUnlockPulseDebounce(t *testing.T) {
	h, p, now := newTestHandler()
	h.HandleDPS(map[string]any{"235": true}, false)
	h.HandleDPS(map[string]any{"235": false}, false)
	h.HandleDPS(map[string]any{"235": true}, false) // < 5 s: debounced
	if n := p.count(base + "event/lock_opened"); n != 1 {
		t.Fatalf("event/lock_opened x%d, want 1", n)
	}
	*now = now.Add(6 * time.Second)
	h.HandleDPS(map[string]any{"235": true}, false)
	if n := p.count(base + "event/lock_opened"); n != 2 {
		t.Fatalf("after 6 s: x%d, want 2", n)
	}
	m, _ := p.last(base + "event/lock_opened")
	if withoutEventID(t, m.payload) != `{"dp":"235","event_type":"opened","source":"lock"}` {
		t.Errorf("payload = %s", m.payload)
	}
	h.HandleDPS(map[string]any{"236": true}, false)
	if p.count(base+"event/gate_opened") != 1 {
		t.Error("event/gate_opened missing")
	}
}

// Real DP 212 payload: cloud reference, cmd=ipc_doorbell, type=image →
// doorbell alert + event/doorbell.
func TestAlarmDoorbellRouting(t *testing.T) {
	h, p, _ := newTestHandler()
	var snaps []string
	h.snapshot = func(k, _ string) { snaps = append(snaps, k) }
	payload := base64.StdEncoding.EncodeToString([]byte(
		`{"v":"3.0","bucket":"ty-eu-storage30","cmd":"ipc_doorbell","type":"image","files":[["/x.jpeg","k"]]}`))
	h.HandleDPS(map[string]any{"212": payload}, false)
	m, ok := p.last(base + "event/alert")
	if !ok {
		t.Fatal("no event/alert")
	}
	var a map[string]any
	_ = json.Unmarshal([]byte(m.payload), &a)
	if a["event_type"] != "doorbell" || a["raw_subtype"] != "ipc_doorbell" || a["dp"] != "212" || a["bucket"] != "ty-eu-storage30" {
		t.Errorf("alert = %s", m.payload)
	}
	if _, has := a["files"]; has {
		t.Error("files (non-scalar) must not be an attribute")
	}
	r, ok := p.last(base + "event/doorbell")
	if !ok {
		t.Fatal("not routed to event/doorbell")
	}
	_ = json.Unmarshal([]byte(r.payload), &a)
	if a["event_type"] != "ring" {
		t.Errorf("ring = %s", r.payload)
	}
	time.Sleep(10 * time.Millisecond) // snapshotAsync runs in a goroutine
}

func TestAlarmSubtype(t *testing.T) {
	cases := []struct {
		attrs      map[string]any
		et, rawKey string
	}{
		{map[string]any{"cmd": "ipc_human", "type": "image"}, "human", "ipc_human"},
		{map[string]any{"type": "image"}, "unknown", "image"},
		{map[string]any{"cmd": "ad_people_motion"}, "human", "ad_people_motion"},
		{map[string]any{"event": "xx_motion_yy"}, "motion", "xx_motion_yy"},
		{map[string]any{}, "unknown", ""},
	}
	for _, c := range cases {
		et, raw := alarmSubtype(c.attrs)
		if et != c.et || raw != c.rawKey {
			t.Errorf("%v → (%s,%s), want (%s,%s)", c.attrs, et, raw, c.et, c.rawKey)
		}
	}
}

func TestMotionAndRingDPs(t *testing.T) {
	h, p, _ := newTestHandler()
	h.HandleDPS(map[string]any{"115": "$"}, false) // "$" is ignored
	if p.count(base+"event/motion") != 0 {
		t.Error("115='$' must not emit anything")
	}
	h.HandleDPS(map[string]any{"115": "abc"}, false)
	if m, _ := p.last(base + "event/motion"); withoutEventID(t, m.payload) != `{"data":"abc","event_type":"detected"}` {
		t.Errorf("motion = %s", m.payload)
	}
	raw := []byte{0xff, 0xd8, 0xff, 0xe0, 1, 2}
	h.HandleDPS(map[string]any{"154": base64.StdEncoding.EncodeToString(raw)}, false)
	// The stream only carries a notice; the JPEG is in the photo store.
	m, _ := p.last(base + "image/doorbell")
	var notice map[string]any
	if err := json.Unmarshal([]byte(m.payload), &notice); err != nil || !m.retain ||
		notice["size"] != float64(len(raw)) || notice["time"] == nil {
		t.Errorf("image/doorbell = %+v", m)
	}
	if ph, ok := h.photos.get("doorbell"); !ok || string(ph.jpeg) != string(raw) {
		t.Errorf("stored photo = %x", ph.jpeg)
	}
}

func TestCommands(t *testing.T) {
	h, _, _ := newTestHandler()
	type set struct {
		dp string
		v  any
	}
	var got []set
	h.setDP = func(dp string, v any) { got = append(got, set{dp, v}) }
	h.HandleCommand("open_lock", "PRESS")
	h.HandleCommand("open_gate", "PRESS")
	h.HandleCommand("unlock/235", "PRESS") // old API: ignored
	h.HandleCommand("motion_detection", "false")
	h.HandleCommand("motion_zone", "ON")
	h.HandleCommand("motion_sensitivity", "medium")
	h.HandleCommand("motion_sensitivity", "maximum") // not an option: ignored
	h.HandleCommand("alarm_interval", "30s")
	h.HandleCommand("alarm_interval", "bogus")
	want := []set{{"235", true}, {"236", true}, {"134", false}, {"168", true}, {"106", "1"}, {"241", 2}}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("#%d %v, want %v", i, got[i], want[i])
		}
	}
}

// open_lock writes the configured unlock data point; unlock_media holds a
// media session for the pulse (the 86121 ignores the write without it).
func TestUnlockDP(t *testing.T) {
	h, _, _ := newTestHandler()
	var got []string
	h.setDP = func(dp string, _ any) { got = append(got, dp) }
	h.HandleCommand("open_lock", "PRESS")
	if len(got) != 1 || got[0] != "235" {
		t.Fatalf("default unlock_dp: %v", got)
	}

	cfg := &Config{DeviceID: "dev", Name: "Intercom", UnlockDP: "148", UnlockMedia: true}
	h = NewHandler(cfg, &fakePub{})
	var acq, rel int
	h.mediaAcquire = func(context.Context, time.Duration) (*subscriber, error) {
		acq++
		return &subscriber{}, nil
	}
	h.mediaRelease = func(*subscriber) { rel++ }
	got = nil
	h.setDP = func(dp string, _ any) { got = append(got, dp) }
	h.HandleCommand("open_lock", "PRESS")
	if acq != 1 || rel != 1 {
		t.Errorf("media session: acquire %d, release %d", acq, rel)
	}
	if len(got) != 1 || got[0] != "148" {
		t.Errorf("unlock_dp=148: %v", got)
	}

	// No media session to acquire: the data point is sent anyway.
	h.mediaAcquire = func(context.Context, time.Duration) (*subscriber, error) {
		acq++
		return nil, errors.New("busy")
	}
	acq = 0
	h.HandleCommand("open_lock", "PRESS")
	if acq != 1 || len(got) != 2 || got[1] != "148" {
		t.Errorf("failed acquire: acquire %d, writes %v", acq, got)
	}
}

func TestDiscovery(t *testing.T) {
	ents := Discovery()
	if len(ents) != 17 {
		t.Fatalf("%d entities, want 17", len(ents))
	}
	keys := map[string]bool{}
	for _, e := range ents {
		if keys[e.key] {
			t.Errorf("duplicate key %s", e.key)
		}
		keys[e.key] = true
		for _, f := range []string{"unique_id", "object_id", "device", "availability"} {
			if _, ok := e.conf[f]; ok {
				t.Errorf("%s: MQTT-only field %s", e.key, f)
			}
		}
		// Topics are named after the entity key (attributes: <key>_attr).
		if st, ok := e.conf["state_topic"].(string); ok && st != "state/"+e.key && st != "event/"+e.key {
			t.Errorf("%s: state_topic %s", e.key, st)
		}
		if ct, ok := e.conf["command_topic"].(string); ok && ct != "cmd/"+e.key {
			t.Errorf("%s: command_topic %s", e.key, ct)
		}
	}
	for _, k := range []string{"doorbell", "motion_sensitivity", "sd_card", "open_gate", "detection_zone"} {
		if !keys[k] {
			t.Errorf("entity %s missing", k)
		}
	}
}

// Every command_topic of the discovery reaches a DP write.
func TestDiscoveryCommandsHandled(t *testing.T) {
	h, _, _ := newTestHandler()
	payloads := map[string]string{"button": "PRESS", "switch": "true"}
	for _, e := range Discovery() {
		ct, ok := e.conf["command_topic"].(string)
		if !ok {
			continue
		}
		payload := payloads[e.component]
		if opts, ok := e.conf["options"].([]string); ok {
			payload = opts[len(opts)-1]
		}
		n := 0
		h.setDP = func(string, any) { n++ }
		h.HandleCommand(ct[len("cmd/"):], payload)
		if n != 1 {
			t.Errorf("%s (%s %q): %d DP writes", e.key, ct, payload, n)
		}
	}
}

// No duplicate photo: each DP 212 alert feeds exactly ONE photo entity.
func TestAlarmPhotoRouting(t *testing.T) {
	cases := map[string]string{"ipc_doorbell": "doorbell", "ipc_human": "motion", "ipc_motion": "motion", "ipc_tamper": "alert", "xyz": "alert"}
	for cmd, want := range cases {
		h, p, _ := newTestHandler()
		var got []string
		done := make(chan struct{}, 1)
		h.snapshot = func(k, _ string) { got = append(got, k); done <- struct{}{} }
		payload := base64.StdEncoding.EncodeToString([]byte(`{"cmd":"` + cmd + `","type":"image"}`))
		h.HandleDPS(map[string]any{"212": payload}, false)
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatalf("%s: no snapshot", cmd)
		}
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s → snapshot %v, want [%s]", cmd, got, want)
		}
		// No duplicate on image/alert for doorbell / motion.
		if want != "alert" && p.count(base+"image/alert") != 0 {
			t.Errorf("%s: duplicate on image/alert", cmd)
		}
	}
	if alarmPhotoKind("human") != "motion" || alarmPhotoKind("sound") != "alert" {
		t.Fatal("alarmPhotoKind")
	}
}

// Opening the gate / the lock takes a photo of that kind (image/gate, image/lock).
// The 86121 reports its "Accessory lock" relay on data point 148, mapped to lock too.
func TestUnlockPhoto(t *testing.T) {
	for dp, want := range map[string]string{"236": "gate", "235": "lock", "148": "lock"} {
		h, _, _ := newTestHandler()
		done := make(chan string, 1)
		h.snapshot = func(k, _ string) { done <- k }
		h.HandleDPS(map[string]any{dp: true}, false)
		select {
		case got := <-done:
			if got != want {
				t.Errorf("DP %s → snapshot %q, want %q", dp, got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("DP %s: no snapshot", dp)
		}
	}
}

// availability_since: the time of each availability change, published before
// the availability itself, and not again on a repeat (Device.Run publishes
// "offline" after every failed attempt).
func TestAvailabilitySince(t *testing.T) {
	h, p, now := newTestHandler()
	*now = time.Date(2026, 11, 26, 6, 58, 23, 0, time.UTC)
	h.SetAvailability("offline")
	*now = now.Add(time.Minute)
	h.SetAvailability("offline")
	if n := p.count(topicAvailabilitySince); n != 1 {
		t.Fatalf("since published %d times, want 1", n)
	}
	if m, _ := p.last(topicAvailabilitySince); m.payload != "2026-11-26T06:58:23Z" || !m.retain {
		t.Fatalf("since = %+v", m)
	}
	*now = time.Date(2026, 11, 26, 7, 1, 40, 0, time.UTC)
	h.SetAvailability("online")
	n := len(p.msgs)
	if p.msgs[n-2].topic != topicAvailabilitySince || p.msgs[n-2].payload != "2026-11-26T07:01:40Z" ||
		p.msgs[n-1].topic != topicAvailability || p.msgs[n-1].payload != "online" {
		t.Fatalf("want since then availability, got %+v", p.msgs[n-2:])
	}
}
