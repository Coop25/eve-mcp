// Package intel reads what is going on in space from outside sources: kills
// from an EVE Threat Server, last hour's kills and jumps from ESI, and wormholes
// from EVE-Scout. All of it is public and the same for everybody, so it is kept
// in memory for all users together. Requests hold solar system IDs at most,
// never whose question it was.
package intel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
)

// ErrOff means that a source is not configured.
var ErrOff = errors.New("intel: this source is not configured")

// Names of the sources.
const (
	ThreatServer = "eve_threat_server"
	ESIActivity  = "esi_activity"
	EVEScout     = "eve_scout"
)

// Options configure a Client. Without a URL a source is off.
type Options struct {
	ThreatURL, ThreatToken string
	ScoutURL               string
	UserAgent              string
}

// Client is safe for concurrent use.
type Client struct {
	threat *threatClient // nil when off
	scout  *scoutClient  // nil when off
	esi    *esi.Client
	now    func() time.Time

	kills shared[Kills]
	jumps shared[Jumps]
}

// New builds a Client.
func New(o Options, e *esi.Client, now func() time.Time) *Client {
	c := &Client{esi: e, now: now}
	if o.ThreatURL != "" {
		c.threat = newThreat(o.ThreatURL, o.ThreatToken, o.UserAgent, now)
	}
	if o.ScoutURL != "" {
		c.scout = newScout(o.ScoutURL, o.UserAgent, now)
	}
	return c
}

// Health is how a source has been doing since the server started.
type Health struct {
	Source      string
	Configured  bool
	LastOK      time.Time // zero for never
	LastFailure time.Time
	Problem     string // of the last request, "" when it worked
	Requests    int
	Failures    int
	CacheHits   int           // questions answered without a request
	Latency     time.Duration // of the last answer
	PausedUntil time.Time     // nothing is sent before
	// Of the threat server: whether kills may be missing.
	Coverage *Coverage
}

// Health tells about every source. It asks none of them.
func (c *Client) Health() []Health {
	out := []Health{{Source: ThreatServer}, c.esiHealth(), {Source: EVEScout}}
	if c.threat != nil {
		out[0] = c.threat.health()
	}
	if c.scout != nil {
		out[2] = c.scout.data.meter.health(EVEScout)
	}
	return out
}

func (c *Client) esiHealth() Health {
	h, j := c.kills.meter.health(ESIActivity), c.jumps.meter.health(ESIActivity)
	h.Requests, h.Failures, h.CacheHits = h.Requests+j.Requests, h.Failures+j.Failures, h.CacheHits+j.CacheHits
	if h.Problem == "" {
		h.Problem = j.Problem
	}
	if j.LastFailure.After(h.LastFailure) {
		h.LastFailure = j.LastFailure
	}
	return h
}

// meter counts what became of a source's requests.
type meter struct {
	mu sync.Mutex
	h  Health
}

func (m *meter) hit() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.h.CacheHits++
}

func (m *meter) done(at time.Time, took time.Duration, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.h.Requests++
	m.h.Problem = ""
	if err != nil {
		m.h.Failures++
		m.h.LastFailure, m.h.Problem = at, err.Error()
		return
	}
	m.h.LastOK, m.h.Latency = at, took
}

func (m *meter) health(source string) Health {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.h
	h.Source, h.Configured = source, true
	return h
}

// shared is one value for everybody that is asked for again when it is too old.
// When that fails, the old one serves until it is older than grace.
type shared[T any] struct {
	meter meter
	turn  chan struct{} // held while asking; made at first use
	once  sync.Once

	mu    sync.Mutex
	v     T
	at    time.Time // when it was asked for; zero for never
	until time.Time
	retry time.Time // not before, after a failure
	err   error
}

const (
	retryAfter = 30 * time.Second
	sharedTime = 15 * time.Second
)

func (s *shared[T]) get(ctx context.Context, now func() time.Time, grace time.Duration, ask func(context.Context) (T, time.Time, error)) (T, error) {
	v, _, err := s.getAged(ctx, now, grace, ask)
	return v, err
}

// getAged is get that also tells whether an old value serves for one that could
// not be had.
func (s *shared[T]) getAged(ctx context.Context, now func() time.Time, grace time.Duration, ask func(context.Context) (T, time.Time, error)) (v T, old bool, err error) {
	s.once.Do(func() { s.turn = make(chan struct{}, 1) })
	if v, old, err, ok := s.held(now(), grace); ok {
		s.meter.hit()
		return v, old, err
	}
	var none T
	select {
	case s.turn <- struct{}{}:
		defer func() { <-s.turn }()
	case <-ctx.Done():
		return none, false, ctx.Err()
	}
	if v, old, err, ok := s.held(now(), grace); ok { // another call got it meanwhile
		s.meter.hit()
		return v, old, err
	}
	// One caller giving up is no reason for the others to go without.
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sharedTime)
	defer cancel()
	began := time.Now()
	var until time.Time
	v, until, err = ask(actx)
	at := now()
	s.meter.done(at, time.Since(began), err)
	s.mu.Lock()
	if err == nil {
		// An answer that is due for a new one already still is one, for a moment.
		if soonest := at.Add(retryAfter); until.Before(soonest) {
			until = soonest
		}
		s.v, s.at, s.until, s.err, s.retry = v, at, until, nil, time.Time{}
		s.mu.Unlock()
		return v, false, nil
	}
	s.err, s.retry = err, at.Add(retryAfter)
	s.mu.Unlock()
	v, old, err, _ = s.held(at, grace)
	return v, old, err
}

// held is what there is without asking, and whether it is old: one that serves
// after a failure. ok is false when it is time to ask.
func (s *shared[T]) held(now time.Time, grace time.Duration) (v T, old bool, err error, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fresh := !s.at.IsZero() && now.Before(s.until)
	waiting := s.err != nil && now.Before(s.retry)
	switch {
	case fresh, waiting && !s.at.IsZero() && now.Before(s.until.Add(grace)):
		return s.v, !fresh, nil, true
	case waiting:
		return v, false, s.err, true
	}
	return v, false, nil, false
}

// httpClient follows no redirects: one could take a token to another host.
// Without TLS it connects to private addresses only, whatever a name stands
// for, and through no proxy.
func httpClient(url string, timeout time.Duration) *http.Client {
	dial, proxy := &net.Dialer{Timeout: 5 * time.Second}, http.ProxyFromEnvironment
	if !strings.HasPrefix(strings.ToLower(url), "https:") {
		dial.Control, proxy = privateOnly, nil
	}
	return &http.Client{Timeout: timeout,
		Transport: &http.Transport{Proxy: proxy, MaxIdleConnsPerHost: 4, IdleConnTimeout: 90 * time.Second,
			DialContext: dial.DialContext, TLSHandshakeTimeout: 5 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// privateOnly refuses to connect to an address that is not in this machine or
// network. It gets the address a name was resolved to.
func privateOnly(_, address string, _ syscall.RawConn) error {
	a, err := netip.ParseAddrPort(address)
	if ip := a.Addr().Unmap(); err != nil || !ip.IsLoopback() && !ip.IsPrivate() {
		return errors.New("not a private address")
	}
	return nil
}

// unanswered is a failed request without its cause, which can quote the URL.
func unanswered(err error) error {
	var e net.Error
	if errors.As(err, &e) && e.Timeout() || errors.Is(err, context.DeadlineExceeded) {
		return errors.New("no answer in time")
	}
	return errors.New("could not connect, or the answer broke off")
}

func readAll(r io.Reader, most int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, most+1))
	if err != nil {
		return nil, unanswered(err)
	}
	if int64(len(b)) > most {
		return nil, fmt.Errorf("the answer is longer than %d bytes", most)
	}
	return b, nil
}
