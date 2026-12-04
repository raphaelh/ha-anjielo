package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const zoneA = `[10,10,50,10,90,10,90,50,90,90,50,90,10,90,10,50]`
const zoneB = `[40,30,50,30,60,30,60,50,60,70,50,70,40,70,40,50]`

// zoneHandler: an online handler whose writeDP records the write and, if
// echo, answers with the echo push of DP 239 (as the intercom does).
func zoneHandler(echo func(v any) any) (*Handler, *[]string) {
	h, _, _ := newTestHandler()
	h.SetAvailability("online")
	var writes []string
	h.writeDP = func(_ context.Context, dp string, v any) error {
		writes = append(writes, dp+"="+payloadString(v))
		if echo != nil {
			if e := echo(v); e != nil {
				go h.HandleDPS(map[string]any{"239": e}, false)
			}
		}
		return nil
	}
	return h, &writes
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestSetZonesEncodesAndReturnsEcho(t *testing.T) {
	h, writes := zoneHandler(func(v any) any { return v })
	body := `{"zones":[{"points":` + zoneA + `},{"points":` + zoneB + `}]}`
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	zones, err := h.SetZones(ctx, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	want := "239=" + b64(`[{"ispoly":0,"points":`+zoneA+`},{"ispoly":0,"points":`+zoneB+`}]`)
	if len(*writes) != 1 || (*writes)[0] != want {
		t.Errorf("writes = %v, want %s", *writes, want)
	}
	if len(zones) != 2 {
		t.Errorf("zones = %v", zones)
	}
}

// The intercom rounds some x values: the answer is what it sent back.
func TestSetZonesReturnsRoundedEcho(t *testing.T) {
	rounded := `[{"ispoly":0,"points":[18,10,50,10,90,10,90,50,90,90,50,90,18,90,18,50]}]`
	h, _ := zoneHandler(func(any) any { return b64(rounded) })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	zones, err := h.SetZones(ctx, []byte(`{"zones":[{"points":[19,10,50,10,90,10,90,50,90,90,50,90,19,90,19,50]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	pts := zones[0].(map[string]any)["points"].([]any)
	if pts[0] != float64(18) {
		t.Errorf("first x = %v, want 18 (the echo)", pts[0])
	}
}

func TestSetZonesRejectsInvalid(t *testing.T) {
	pts := func(s string) string { return `{"points":` + s + `}` }
	cases := map[string]string{
		"4 vertices":   `{"zones":[` + pts(`[30,30,70,30,70,70,30,70]`) + `]}`,
		"17 values":    `{"zones":[` + pts(`[10,10,50,10,90,10,90,50,90,90,50,90,10,90,10,50,1]`) + `]}`,
		"101":          `{"zones":[` + pts(`[101,10,50,10,90,10,90,50,90,90,50,90,10,90,10,50]`) + `]}`,
		"negative":     `{"zones":[` + pts(`[-1,10,50,10,90,10,90,50,90,90,50,90,10,90,10,50]`) + `]}`,
		"decimal":      `{"zones":[` + pts(`[10.5,10,50,10,90,10,90,50,90,90,50,90,10,90,10,50]`) + `]}`,
		"text":         `{"zones":[` + pts(`["10",10,50,10,90,10,90,50,90,90,50,90,10,90,10,50]`) + `]}`,
		"no zone":      `{"zones":[]}`,
		"5 zones":      `{"zones":[` + strings.Repeat(pts(zoneA)+",", 4) + pts(zoneA) + `]}`,
		"not json":     `zones`,
		"missing list": `{}`,
	}
	for name, body := range cases {
		h, writes := zoneHandler(nil)
		_, err := h.SetZones(context.Background(), []byte(body))
		if !errors.Is(err, errBadZones) {
			t.Errorf("%s: err = %v, want errBadZones", name, err)
		}
		if len(*writes) != 0 {
			t.Errorf("%s: written %v", name, *writes)
		}
	}
}

// Any vertex order is accepted (Smart Life allows crossed shapes).
func TestSetZonesAnyOrder(t *testing.T) {
	h, writes := zoneHandler(func(v any) any { return v })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := h.SetZones(ctx, []byte(`{"zones":[{"points":[90,90,10,10,90,10,10,90,0,0,100,100,0,100,100,0]}]}`)); err != nil {
		t.Fatal(err)
	}
	if len(*writes) != 1 {
		t.Errorf("writes = %v", *writes)
	}
}

func TestSetZonesOffline(t *testing.T) {
	h, writes := zoneHandler(nil)
	h.SetAvailability("offline")
	_, err := h.SetZones(context.Background(), []byte(`{"zones":[{"points":`+zoneA+`}]}`))
	if !errors.Is(err, errNoSession) || len(*writes) != 0 {
		t.Errorf("err = %v, writes = %v", err, *writes)
	}
}

func TestSetZonesNoEcho(t *testing.T) {
	h, _ := zoneHandler(nil)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := h.SetZones(ctx, []byte(`{"zones":[{"points":`+zoneA+`}]}`))
	if !errors.Is(err, errNoEcho) {
		t.Errorf("err = %v, want errNoEcho", err)
	}
}

func TestSetZonesWriteFails(t *testing.T) {
	h, _ := zoneHandler(nil)
	h.writeDP = func(context.Context, string, any) error { return errNoSession }
	_, err := h.SetZones(context.Background(), []byte(`{"zones":[{"points":`+zoneA+`}]}`))
	if !errors.Is(err, errNoSession) {
		t.Errorf("err = %v", err)
	}
}

func TestZoneSummaryCountsZones(t *testing.T) {
	h, p, _ := newTestHandler()
	z := b64(`[{"ispoly":0,"points":` + zoneA + `},{"ispoly":0,"points":` + zoneB + `}]`)
	h.HandleDPS(map[string]any{"239": z}, false)
	if m, _ := p.last("state/detection_zone"); m.payload != "2 zones" {
		t.Errorf("state/detection_zone = %q", m.payload)
	}
}

func apiDo(t *testing.T, method, url, body string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func TestAPIDetectionZone(t *testing.T) {
	h, srv, cmds := newTestAPI(t)
	body := `{"zones":[{"points":` + zoneA + `}]}`

	// Offline: 503, nothing written.
	h.writeDP = func(_ context.Context, dp string, v any) error {
		go h.HandleDPS(map[string]any{dp: v}, false)
		return nil
	}
	if code, _ := apiDo(t, "POST", srv.URL+"/api/cmd/detection_zone", body); code != http.StatusServiceUnavailable {
		t.Errorf("offline: %d, want 503", code)
	}
	h.SetAvailability("online")

	code, b := apiDo(t, "POST", srv.URL+"/api/cmd/detection_zone", body)
	if code != http.StatusOK {
		t.Fatalf("write: %d %s", code, b)
	}
	var out struct {
		Zones []struct{ Points []int } `json:"zones"`
	}
	if err := json.Unmarshal(b, &out); err != nil || len(out.Zones) != 1 || len(out.Zones[0].Points) != 16 {
		t.Errorf("answer = %s", b)
	}
	if code, _ := apiDo(t, "POST", srv.URL+"/api/cmd/detection_zone", `{"zones":[]}`); code != http.StatusBadRequest {
		t.Errorf("invalid: %d, want 400", code)
	}
	if len(*cmds) != 0 {
		t.Errorf("the zone does not go through setDP: %v", *cmds)
	}
}

func TestAPIDetectionZoneNoEcho(t *testing.T) {
	h, srv, _ := newTestAPI(t)
	h.SetAvailability("online")
	h.writeDP = func(context.Context, string, any) error { return nil }
	old := zoneEchoTimeout
	zoneEchoTimeout = 50 * time.Millisecond
	t.Cleanup(func() { zoneEchoTimeout = old })
	if code, _ := apiDo(t, "POST", srv.URL+"/api/cmd/detection_zone", `{"zones":[{"points":`+zoneA+`}]}`); code != http.StatusGatewayTimeout {
		t.Errorf("no echo: %d, want 504", code)
	}
}

func TestAPISnapshot(t *testing.T) {
	h, _, _ := newTestHandler()
	hub := NewHub()
	h.pub = hub
	cfg := &Config{DeviceID: "dev", Name: "Intercom"}

	// No ffmpeg: no route.
	srv := httptestServer(t, &apiServer{cfg: cfg, h: h, hub: hub, token: "tok"})
	if code, _ := apiGet(t, srv+"/api/snapshot", "tok"); code != http.StatusNotFound {
		t.Errorf("without grab: %d, want 404", code)
	}
	_, info := apiGet(t, srv+"/api/info", "tok")
	if strings.Contains(string(info), `"snapshot":true`) {
		t.Errorf("info announces a snapshot it cannot take: %s", info)
	}

	jpeg := []byte{0xff, 0xd8, 0xff, 0xe0, 9}
	var fail error
	a := &apiServer{cfg: cfg, h: h, hub: hub, token: "tok",
		grab: func(context.Context) ([]byte, error) { return jpeg, fail }}
	srv = httptestServer(t, a)
	_, info = apiGet(t, srv+"/api/info", "tok")
	if !strings.Contains(string(info), `"snapshot":true`) {
		t.Errorf("info = %s", info)
	}
	// Offline: 503 without trying.
	if code, _ := apiGet(t, srv+"/api/snapshot", "tok"); code != http.StatusServiceUnavailable {
		t.Errorf("offline: %d, want 503", code)
	}
	h.SetAvailability("online")
	code, b := apiGet(t, srv+"/api/snapshot", "tok")
	if code != http.StatusOK || string(b) != string(jpeg) {
		t.Errorf("snapshot: %d %x", code, b)
	}
	fail = errors.New("no picture")
	if code, _ := apiGet(t, srv+"/api/snapshot", "tok"); code != http.StatusServiceUnavailable {
		t.Errorf("grab failed: %d, want 503", code)
	}
}

func httptestServer(t *testing.T, a *apiServer) string {
	t.Helper()
	srv := httptest.NewServer(a.handler())
	t.Cleanup(srv.Close)
	return srv.URL
}
