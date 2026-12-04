package tuyalan

import (
	"context"
	"net"
	"testing"
	"time"
)

// The camera behind a NAT announces 198.51.100.101 while the session reached
// it at 192.0.2.2: with PeerFromSession the media goes to the session
// address on the announced port; without it, to the announced address.
func TestPeerFromSession(t *testing.T) {
	session := net.ParseIP("192.0.2.2")
	frames := func() func(time.Duration) (*SignalFrame, error) {
		list := []*SignalFrame{
			{Header: SignalHeader{Type: TypeAnswer}, Msg: SignalMessage{SDP: "a=ice-ufrag:u\r\na=ice-pwd:p\r\na=aes-key:00112233445566778899aabbccddeeff\r\n"}},
			{Header: SignalHeader{Type: TypeCandidate}, Msg: SignalMessage{Candidate: hostCandidate(net.ParseIP("198.51.100.101"), 40000)}},
		}
		return func(time.Duration) (*SignalFrame, error) {
			if len(list) == 0 {
				return nil, ErrNoSignal
			}
			f := list[0]
			list = list[1:]
			return f, nil
		}
	}
	for _, tc := range []struct {
		on   bool
		want string
	}{{true, "192.0.2.2:40000"}, {false, "198.51.100.101:40000"}} {
		c := &Client{PeerFromSession: tc.on}
		start := time.Now()
		_, _, peer, err := c.collectAnswer(context.Background(), session, frames())
		if err != nil {
			t.Fatalf("on=%v: %v", tc.on, err)
		}
		if peer.String() != tc.want {
			t.Fatalf("on=%v: peer %s, want %s", tc.on, peer, tc.want)
		}
		if tc.on && time.Since(start) > 500*time.Millisecond {
			t.Fatalf("mapped candidate should be taken at once, took %s", time.Since(start))
		}
	}
}
