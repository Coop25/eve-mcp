// Package netguard restricts an HTTP handler to an allowlist of client IPs.
package netguard

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	logEvery = time.Minute
	// maxTracked bounds the log-throttle map.
	maxTracked = 4096
)

// Guard lets only allowlisted client addresses through.
type Guard struct {
	allowed map[netip.Addr]bool
	trusted []netip.Prefix
	logf    func(format string, args ...any)
	now     func() time.Time

	mu     sync.Mutex
	logged map[netip.Addr]time.Time
}

// New builds a Guard. X-Forwarded-For is believed only from trusted peers.
func New(allowed []netip.Addr, trusted []netip.Prefix, logf func(format string, args ...any)) *Guard {
	g := &Guard{allowed: map[netip.Addr]bool{}, trusted: trusted, logf: logf, now: time.Now, logged: map[netip.Addr]time.Time{}}
	for _, a := range allowed {
		g.allowed[a.Unmap()] = true
	}
	return g
}

// ClientIP is the address of the client: the TCP peer or, when the peer is a
// trusted proxy, the rightmost entry of the last X-Forwarded-For header (the
// one that proxy appended). ok is false when that address is unusable.
func (g *Guard) ClientIP(r *http.Request) (addr netip.Addr, ok bool) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}, false
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	peer = peer.Unmap()
	xff := r.Header.Values("X-Forwarded-For")
	if len(xff) == 0 || !g.isTrusted(peer) {
		return peer, true
	}
	last := xff[len(xff)-1]
	last = strings.TrimSpace(last[strings.LastIndexByte(last, ',')+1:])
	client, err := netip.ParseAddr(last)
	if err != nil {
		return peer, false
	}
	return client.Unmap(), true
}

func (g *Guard) isTrusted(a netip.Addr) bool {
	for _, p := range g.trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

type ctxKey struct{}

// FromContext returns the client address Middleware resolved.
func FromContext(ctx context.Context) (netip.Addr, bool) {
	a, ok := ctx.Value(ctxKey{}).(netip.Addr)
	return a, ok
}

// Middleware answers 403 to every client not on the allowlist.
func (g *Guard) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, ok := g.ClientIP(r)
		if !ok || !g.allowed[ip] {
			g.logDenied(ip)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, ip)))
	})
}

func (g *Guard) logDenied(ip netip.Addr) {
	now := g.now()
	g.mu.Lock()
	last, seen := g.logged[ip]
	if seen && now.Sub(last) < logEvery {
		g.mu.Unlock()
		return
	}
	if len(g.logged) >= maxTracked {
		clear(g.logged)
	}
	g.logged[ip] = now
	g.mu.Unlock()
	g.logf("denied client %s", ip)
}
