package tuyalan

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

func TestNATPeers(t *testing.T) {
	cand := &net.UDPAddr{IP: net.ParseIP("198.51.100.101"), Port: 40000}
	if got := natPeers(cand, net.ParseIP("198.51.100.101")); len(got) != 1 || got[0] != cand {
		t.Errorf("same address: %v", got)
	}
	got := natPeers(cand, net.ParseIP("192.0.2.2"))
	if len(got) != 2 || got[0] != cand || got[1].String() != "192.0.2.2:40000" {
		t.Errorf("behind NAT: %v", got)
	}
}

// loopbackSocket listens on 127.0.0.<host>:port (port 0 = any).
func loopbackSocket(t *testing.T, host byte, port int) *net.UDPConn {
	t.Helper()
	sock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, host), Port: port})
	if err != nil {
		t.Skipf("cannot listen on 127.0.0.%d: %v", host, err)
	}
	t.Cleanup(func() { sock.Close() })
	return sock
}

// The camera announces an address this host cannot use (127.0.0.3, nobody
// there) while it answers on the session address (127.0.0.2) on the same
// port: the check finds it there, reports the NAT once, and the next session
// maps the candidate straight away.
func TestConnectICEFindsTheCameraBehindNAT(t *testing.T) {
	ours := loopbackSocket(t, 1, 0)
	camera := loopbackSocket(t, 2, 0)
	go answerChecks(camera)
	port := camera.LocalAddr().(*net.UDPAddr).Port
	announced := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 3), Port: port}

	var mapped []string
	c := &Client{DeviceID: "dev", OnPeerMapped: func(a, u *net.UDPAddr) { mapped = append(mapped, a.String()+"->"+u.String()) }}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	local := iceCreds{Ufrag: "abcd", Pwd: "0123456789abcdefghijklmn"}
	remote := iceCreds{Ufrag: "wxyz", Pwd: "nmlkjihgfedcba9876543210"}
	peer, err := c.connectICE(ctx, ours, announced, net.IPv4(127, 0, 0, 2), local, remote)
	if err != nil {
		t.Fatal(err)
	}
	if !peer.IP.Equal(net.IPv4(127, 0, 0, 2)) || peer.Port != port {
		t.Fatalf("peer %s, want the session address on port %d", peer, port)
	}
	if len(mapped) != 1 || !c.natSeen.Load() {
		t.Fatalf("NAT not reported once: %v", mapped)
	}
}

func TestConnectICEHintsAtTheForwardWhenNothingAnswers(t *testing.T) {
	ours := loopbackSocket(t, 1, 0)
	silent := loopbackSocket(t, 2, 0) // never answers
	port := silent.LocalAddr().(*net.UDPAddr).Port
	c := &Client{DeviceID: "dev"}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	_, err := c.connectICE(ctx, ours, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 3), Port: port}, net.IPv4(127, 0, 0, 2),
		iceCreds{Ufrag: "abcd", Pwd: "0123456789abcdefghijklmn"}, iceCreds{Ufrag: "wxyz", Pwd: "nmlkjihgfedcba9876543210"})
	if err == nil || !strings.Contains(err.Error(), "forward UDP") {
		t.Fatalf("err = %v, want a hint about the UDP forward", err)
	}
}

// Once a session went through NAT, the next answer's candidate is mapped to
// the session address at once, without waiting candidateGrace.
func TestCollectAnswerMapsAtOnceAfterNAT(t *testing.T) {
	session := net.ParseIP("192.0.2.2")
	frames := []*SignalFrame{
		{Header: SignalHeader{Type: TypeAnswer}, Msg: SignalMessage{SDP: "a=ice-ufrag:u\r\na=ice-pwd:p\r\na=aes-key:00112233445566778899aabbccddeeff\r\n"}},
		{Header: SignalHeader{Type: TypeCandidate}, Msg: SignalMessage{Candidate: hostCandidate(net.ParseIP("198.51.100.101"), 40000)}},
	}
	next := func(time.Duration) (*SignalFrame, error) {
		if len(frames) == 0 {
			return nil, ErrNoSignal
		}
		f := frames[0]
		frames = frames[1:]
		return f, nil
	}
	c := &Client{}
	c.natSeen.Store(true)
	start := time.Now()
	_, _, peer, err := c.collectAnswer(context.Background(), session, next)
	if err != nil {
		t.Fatal(err)
	}
	if peer.String() != "192.0.2.2:40000" {
		t.Fatalf("peer %s", peer)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("waited %s for a better candidate", time.Since(start))
	}
}
