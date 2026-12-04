package main

import (
	"net/http"
	"os/exec"
	"testing"
	"time"
)

// The token in the address is for the event stream only (EventSource cannot
// set a header); everywhere else it must come in the Authorization header.
func TestAPITokenInQueryOnlyForEvents(t *testing.T) {
	_, srv, _ := newTestAPI(t)
	if code, _ := apiGet(t, srv.URL+"/api/info?token=tok", ""); code != http.StatusUnauthorized {
		t.Errorf("/api/info?token=: %d, want 401", code)
	}
	req, _ := http.NewRequest("GET", srv.URL+"/api/events?token=tok", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("/api/events?token=: %d, want 200", resp.StatusCode)
	}
}

// Repeated wrong tokens from one address are refused for a while, even with
// the right token: guessing it from another add-on is not possible.
func TestAuthLimiterBlocksRepeatedFailures(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newAuthLimiter()
	l.now = func() time.Time { return now }
	for i := 0; i < authMaxFailures; i++ {
		if l.blocked("10.0.0.5") {
			t.Fatalf("blocked after %d failures", i)
		}
		l.failed("10.0.0.5")
	}
	if !l.blocked("10.0.0.5") {
		t.Fatal("not blocked after the maximum of failures")
	}
	if l.blocked("10.0.0.6") {
		t.Error("another address is blocked too")
	}
	now = now.Add(authBlockFor + time.Second)
	if l.blocked("10.0.0.5") {
		t.Error("still blocked after the block time")
	}
}

func TestAPIRefusesAfterRepeatedWrongTokens(t *testing.T) {
	_, srv, _ := newTestAPI(t)
	for i := 0; i < authMaxFailures; i++ {
		_, _ = apiGet(t, srv.URL+"/api/state", "wrong")
	}
	if code, _ := apiGet(t, srv.URL+"/api/state", "tok"); code != http.StatusTooManyRequests {
		t.Errorf("right token right after %d wrong ones: %d, want 429", authMaxFailures, code)
	}
	// The watchdog's health check needs no token and is never blocked.
	if code, _ := apiGet(t, srv.URL+"/api/health", ""); code != http.StatusOK {
		t.Errorf("/api/health while blocked: %d, want 200", code)
	}
}

// RTSP: the anonymous first request of every client (the auth challenge) does
// not count; repeated wrong passwords block the address, even for the right one.
func TestRTSPRefusesAfterRepeatedWrongPasswords(t *testing.T) {
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not found")
	}
	m, _ := newFakeMedia(testH264(t))
	addr := freePort(t)
	rs, err := newRTSPServer(m, addr, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	for i := 0; i < authMaxFailures+1; i++ { // challenges alone never block
		if _, err := ffprobeRTSP(t, "rtsp://"+addr+"/anjielo_video"); err == nil {
			t.Fatal("access without password accepted")
		}
	}
	if out, err := ffprobeRTSP(t, "rtsp://anjielo:s3cret@"+addr+"/anjielo_video"); err != nil {
		t.Fatalf("right password after anonymous requests refused: %v %s", err, out)
	}
	waitClosed(t, m)
	for i := 0; i < authMaxFailures; i++ {
		_, _ = ffprobeRTSP(t, "rtsp://anjielo:wrong@"+addr+"/anjielo_video") // refused on purpose
	}
	if _, err := ffprobeRTSP(t, "rtsp://anjielo:s3cret@"+addr+"/anjielo_video"); err == nil {
		t.Fatal("right password accepted right after repeated wrong ones")
	}
}
