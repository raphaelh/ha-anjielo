package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newTestAPI(t *testing.T) (*Handler, *httptest.Server, *[]string) {
	t.Helper()
	h, _, _ := newTestHandler()
	hub := NewHub()
	h.pub = hub
	var cmds []string
	h.setDP = func(dp string, v any) { cmds = append(cmds, dp+"="+payloadString(v)) }
	cfg := &Config{DeviceID: "dev", Name: "Intercom", RTSPAddr: ":8564"}
	h.cfg = cfg
	srv := httptest.NewServer((&apiServer{cfg: cfg, h: h, hub: hub, token: "tok"}).handler())
	t.Cleanup(srv.Close)
	return h, srv, &cmds
}

func apiGet(t *testing.T, url, token string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func TestAPIAuth(t *testing.T) {
	_, srv, _ := newTestAPI(t)
	for _, tok := range []string{"", "wrong"} {
		if code, _ := apiGet(t, srv.URL+"/api/state", tok); code != http.StatusUnauthorized {
			t.Errorf("token %q: %d, want 401", tok, code)
		}
	}
	if code, _ := apiGet(t, srv.URL+"/api/state", "tok"); code != http.StatusOK {
		t.Errorf("valid token: %d", code)
	}
	// The token in the address: TestAPITokenInQueryOnlyForEvents.
}

func TestAPIStateImageCommand(t *testing.T) {
	h, srv, cmds := newTestAPI(t)
	h.HandleDPS(map[string]any{"106": "2", "134": true}, true)
	jpeg := []byte{0xff, 0xd8, 0xff, 0xe0, 1, 2, 3}
	h.publishPhoto("alert", jpeg, "")

	_, b := apiGet(t, srv.URL+"/api/state", "tok")
	var st map[string]string
	_ = json.Unmarshal(b, &st)
	if st["state/motion_sensitivity"] != "high" || st["state/motion_detection"] != "true" {
		t.Errorf("state = %s", b)
	}
	if v := st["image/alert"]; !strings.Contains(v, `"size":7`) {
		t.Errorf("image/alert must be a small notice, got %q", v)
	}
	code, img := apiGet(t, srv.URL+"/api/image/alert", "tok")
	if code != 200 || string(img) != string(jpeg) {
		t.Errorf("image: %d %x", code, img)
	}
	if code, _ := apiGet(t, srv.URL+"/api/image/doorbell", "tok"); code != 404 {
		t.Errorf("missing photo: %d", code)
	}

	req, _ := http.NewRequest("POST", srv.URL+"/api/cmd/open_lock", strings.NewReader("PRESS"))
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusAccepted {
		t.Fatalf("cmd: %v %v", err, resp)
	}
	req, _ = http.NewRequest("POST", srv.URL+"/api/cmd/motion_sensitivity", strings.NewReader("low"))
	req.Header.Set("Authorization", "Bearer tok")
	_, _ = http.DefaultClient.Do(req)
	if strings.Join(*cmds, ",") != "235=true,106=0" {
		t.Errorf("commands = %v", *cmds)
	}
}

func TestAPIDiscovery(t *testing.T) {
	_, srv, _ := newTestAPI(t)
	_, b := apiGet(t, srv.URL+"/api/discovery", "tok")
	var ents []struct {
		Component, Key string
		Config         map[string]any
	}
	if err := json.Unmarshal(b, &ents); err != nil || len(ents) < 17 {
		t.Fatalf("discovery: %v (%d entities)", err, len(ents))
	}
	found := false
	for _, e := range ents {
		if e.Component == "event" && e.Key == "doorbell" {
			found = true
		}
	}
	if !found {
		t.Error("doorbell entity missing")
	}
}

// SSE: an event published by the Handler reaches the client, with a relative topic.
func TestAPIEventsSSE(t *testing.T) {
	h, srv, _ := newTestAPI(t)
	req, _ := http.NewRequest("GET", srv.URL+"/api/events", nil)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type %q", ct)
	}
	rd := bufio.NewReader(resp.Body)
	got := make(chan hubMsg, 8)
	go func() {
		event := ""
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(line, "event: "):
				event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: ") && event == "msg":
				var m hubMsg
				_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &m)
				got <- m
			}
		}
	}()
	time.Sleep(100 * time.Millisecond) // subscription established (after "hello")
	h.HandleDPS(map[string]any{"235": true}, false)
	deadline := time.After(2 * time.Second)
	for {
		select {
		case m := <-got:
			if m.Topic == "event/lock_opened" && strings.Contains(m.Payload, `"opened"`) && !m.Retain {
				return
			}
		case <-deadline:
			t.Fatal("event/lock_opened not received over SSE")
		}
	}
}

func TestAPIHealthWithoutToken(t *testing.T) {
	h, srv, _ := newTestAPI(t)
	code, b := apiGet(t, srv.URL+"/api/health", "")
	if code != http.StatusOK || !strings.Contains(string(b), `"device":"unknown"`) {
		t.Errorf("health: %d %s", code, b)
	}
	h.SetAvailability("online")
	if _, b := apiGet(t, srv.URL+"/api/health", ""); !strings.Contains(string(b), `"device":"online"`) {
		t.Errorf("health after online: %s", b)
	}
}

func TestAPIInfoVersionNoModel(t *testing.T) {
	_, srv, _ := newTestAPI(t)
	_, b := apiGet(t, srv.URL+"/api/info", "tok")
	var info map[string]any
	_ = json.Unmarshal(b, &info)
	if info["version"] != version {
		t.Errorf("version = %v", info["version"])
	}
	if _, ok := info["model"]; ok {
		t.Error("the model must not be hard-coded any more")
	}
	if info["api_version"] != float64(apiVersion) {
		t.Errorf("api_version = %v", info["api_version"])
	}
}

// A model given by the user (DEVICE_MODEL, add-on option) is reported.
func TestAPIInfoModelWhenGiven(t *testing.T) {
	h, srv, _ := newTestAPI(t)
	h.cfg.Model = "DEKCE_IDS07_KXT_M70"
	_, b := apiGet(t, srv.URL+"/api/info", "tok")
	var info map[string]any
	_ = json.Unmarshal(b, &info)
	if info["model"] != "DEKCE_IDS07_KXT_M70" {
		t.Errorf("model = %v", info["model"])
	}
}

// The SSE stream must survive its keep-alive pings: the write deadline is
// renewed for each chunk (it used to expire and close the stream at the
// first ping, 25 s after connecting).
func TestAPIEventsSurvivePings(t *testing.T) {
	oldPing, oldTimeout := ssePing, sseWriteTimeout
	ssePing, sseWriteTimeout = 150*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { ssePing, sseWriteTimeout = oldPing, oldTimeout })

	h, srv, _ := newTestAPI(t)
	req, _ := http.NewRequest("GET", srv.URL+"/api/events", nil)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	lines := make(chan string, 64)
	go func() {
		rd := bufio.NewReader(resp.Body)
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				close(lines)
				return
			}
			lines <- strings.TrimSpace(line)
		}
	}()
	pings := 0
	deadline := time.After(3 * time.Second)
	for pings < 3 {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatalf("stream closed after %d ping(s)", pings)
			}
			if l == ": ping" {
				pings++
			}
		case <-deadline:
			t.Fatalf("only %d ping(s)", pings)
		}
	}
	h.HandleDPS(map[string]any{"235": true}, false)
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatal("stream closed before the event")
			}
			if strings.Contains(l, "event/lock_opened") {
				return
			}
		case <-time.After(2 * time.Second):
			t.Fatal("event not received after the pings")
		}
	}
}

// A subscriber that does not keep up is cut off (its stream ends, the client
// reconnects and reads the whole state again) rather than silently missing
// messages; the others get everything.
func TestHubCutsOffSlowSubscriber(t *testing.T) {
	hb := NewHub()
	slow := hb.subscribe()
	fast := hb.subscribe()
	got := 0
	for i := 0; i < hubBuffer+10; i++ {
		hb.Publish("state/x", i, true)
		<-fast // keeps up
		got++
	}
	n := 0
	for range slow { // must end: the channel is closed
		n++
	}
	if n != hubBuffer {
		t.Errorf("slow subscriber got %d messages before being cut off, want %d", n, hubBuffer)
	}
	hb.unsubscribe(slow) // the handler's deferred unsubscribe: no panic
	hb.Publish("state/x", "after", true)
	if m := <-fast; m.Payload != "after" || got != hubBuffer+10 {
		t.Errorf("fast subscriber: %d messages, last %q", got, m.Payload)
	}
}
