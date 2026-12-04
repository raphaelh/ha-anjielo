package tuyalan

// A camera behind a router (its own LAN, the client upstream, with TCP 6668 and
// UDP forwarded to it) announces its LAN address as candidate, which the client
// cannot reach; its media arrives from the router's address instead, on the
// announced port. Without PeerFromSession the client used to drop those
// datagrams and the ICE check timed out. The check now also tries the address
// the TCP session reached, on the announced port, and keeps whichever answers:
// on a flat network both are the same and nothing changes. Once a session went
// through the session address, later ones map the candidate straight away, as
// PeerFromSession does, instead of waiting candidateGrace for a better one.

import (
	"context"
	"fmt"
	"net"
)

// natPeers lists the addresses to check for the camera's candidate: the
// candidate itself and, when it differs, the session address on its port.
func natPeers(candidate *net.UDPAddr, sessionIP net.IP) []*net.UDPAddr {
	if sessionIP == nil || candidate.IP.Equal(sessionIP) {
		return []*net.UDPAddr{candidate}
	}
	return []*net.UDPAddr{candidate, {IP: sessionIP, Port: candidate.Port}}
}

// connectICE runs the ICE check against the candidate (and the session
// address, see natPeers) and returns the address that answered: the media
// goes there. OnPeerMapped is told when that is the session address.
func (c *Client) connectICE(ctx context.Context, sock *net.UDPConn, candidate *net.UDPAddr, sessionIP net.IP, local, remote iceCreds) (*net.UDPAddr, error) {
	peers := natPeers(candidate, sessionIP)
	peer, err := iceConnect(ctx, sock, func() []*net.UDPAddr { return peers }, local, remote)
	if err != nil {
		if len(peers) > 1 {
			return nil, fmt.Errorf("%w (no answer from %s nor %s: if the camera is behind a router, forward UDP from this host to it)", err, peers[0], peers[1])
		}
		return nil, err
	}
	if !peer.IP.Equal(candidate.IP) {
		debugf("tuyalan: %s reached through NAT: media via %s (announced %s)", c.DeviceID, peer, candidate)
		c.natSeen.Store(true) // later sessions map the candidate at once
		if c.OnPeerMapped != nil {
			c.OnPeerMapped(candidate, peer)
		}
	}
	return peer, nil
}
