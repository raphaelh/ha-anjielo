package main

import (
	"net"
	"net/http"
	"sync"
	"time"
)

// Repeated wrong tokens from one address block that address for a while, so
// the token cannot be guessed by trying (the API and RTSP are reachable by
// the other add-ons of the machine, see expose_on_network).
const (
	authMaxFailures = 5               // wrong tokens in a row before the block
	authBlockFor    = 1 * time.Minute // how long the address is refused
)

type authLimiter struct {
	mu   sync.Mutex
	now  func() time.Time
	seen map[string]*authFailures
}

type authFailures struct {
	count int
	until time.Time // blocked until then
}

func newAuthLimiter() *authLimiter {
	return &authLimiter{now: time.Now, seen: map[string]*authFailures{}}
}

// blocked reports whether addr is refused right now.
func (l *authLimiter) blocked(addr string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	f := l.seen[addr]
	if f == nil || f.count < authMaxFailures {
		return false
	}
	if l.now().Before(f.until) {
		return true
	}
	delete(l.seen, addr) // block over: a fresh start
	return false
}

// failed counts a wrong token from addr.
func (l *authLimiter) failed(addr string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f := l.seen[addr]
	if f == nil {
		f = &authFailures{}
		l.seen[addr] = f
	}
	f.count++
	if f.count >= authMaxFailures {
		f.until = l.now().Add(authBlockFor)
	}
}

// succeeded forgets the failures of addr.
func (l *authLimiter) succeeded(addr string) {
	l.mu.Lock()
	delete(l.seen, addr)
	l.mu.Unlock()
}

// remoteHost is the client's address without its port.
func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
