// Package esi is a client for the EVE ESI API, begun as a copy of the one in
// eve-threat-server.
package esi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultBase is the ESI base URL.
	DefaultBase = "https://esi.evetech.net"
	// CompatibilityDate tells ESI which version of its routes this was written for.
	CompatibilityDate = "2026-12-01"

	idsChunk          = 1000
	errorLimitFloor   = 10
	defaultErrorReset = 60 * time.Second
	maxResponseBytes  = 8 << 20
	defaultHTTPTimout = 30 * time.Second
	defaultExpires    = 5 * time.Minute
)

// StatusError is an ESI error response. Error leaves the body out so response
// text never reaches the log.
type StatusError struct {
	Status int
	Body   string
}

func (e *StatusError) Error() string { return fmt.Sprintf("esi: HTTP %d", e.Status) }

// Client talks to ESI. Safe for concurrent use.
type Client struct {
	base      string
	userAgent string
	http      *http.Client

	// Now defaults to real time; tests replace it.
	Now func() time.Time

	mu         sync.Mutex
	pauseUntil time.Time // for everything
	pauses     map[bucket]time.Time
	groups     map[string]string // route -> ESI's rate limit group
	remain     int
	remainOK   bool
	// remainUntil is when ESI's error window that remain belongs to resets.
	remainUntil time.Time
	// counts are the requests since startup by outcome, for Stats.
	counts map[string]int
}

// NewClient builds a client. A nil httpClient gets a default with a timeout.
func NewClient(base, userAgent string, httpClient *http.Client) *Client {
	if base == "" {
		base = DefaultBase
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultHTTPTimout}
	}
	return &Client{
		base:      strings.TrimRight(base, "/"),
		userAgent: userAgent,
		http:      httpClient,
		Now:       time.Now,
		pauses:    map[bucket]time.Time{},
		groups:    map[string]string{},
	}
}

// Meta is what a response said about caching and paging.
type Meta struct {
	ETag        string
	Expires     time.Time
	Modified    time.Time // when EVE made the data; now when it did not say
	NotModified bool
	Pages       int // at least 1
}

// Request is one call. Token is sent when not empty, and is Character's.
type Request struct {
	Method    string // "" is GET
	Path      string
	Character int64
	Token     string
	ETag      string // sent as If-None-Match when not empty
	Body, Out any    // JSON; either may be nil
}

// Do makes a call and decodes a 2xx answer into Out. On 304 Out is untouched
// and Meta.NotModified is set. A missing or unusable Expires counts as 5
// minutes. While ESI limits the caller it fails with a *PausedError.
func (c *Client) Do(ctx context.Context, r Request) (Meta, error) {
	method := r.Method
	if method == "" {
		method = http.MethodGet
	}
	who := bucket{route: method + " " + routeOf(r.Path)}
	if r.Token != "" {
		who.character = r.Character
	}
	if until := c.pausedUntil(who); !until.IsZero() {
		return Meta{}, &PausedError{Until: until}
	}

	var body io.Reader
	if r.Body != nil {
		payload, err := json.Marshal(r.Body)
		if err != nil {
			return Meta{}, err
		}
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+r.Path, body)
	if err != nil {
		return Meta{}, err
	}
	if r.Body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.Token != "" {
		req.Header.Set("Authorization", "Bearer "+r.Token)
	}
	if r.ETag != "" {
		req.Header.Set("If-None-Match", r.ETag)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("X-Compatibility-Date", CompatibilityDate)
	resp, err := c.http.Do(req)
	if err != nil {
		c.observe("error")
		var ue *url.Error // its text has the whole URL, with IDs
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return Meta{}, fmt.Errorf("esi %s: %w", routeOf(r.Path), err)
	}
	defer resp.Body.Close()
	c.observe(statusClass(resp.StatusCode))
	c.noteErrorLimit(resp.Header)
	c.noteRateLimit(who, resp.StatusCode, resp.Header)

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return Meta{}, fmt.Errorf("esi %s: read body: %w", routeOf(r.Path), err)
	}
	m := Meta{ETag: resp.Header.Get("ETag"), NotModified: resp.StatusCode == http.StatusNotModified, Pages: 1}
	if n, err := strconv.Atoi(resp.Header.Get("X-Pages")); err == nil && n > 1 {
		m.Pages = n
	}
	if m.Expires, err = http.ParseTime(resp.Header.Get("Expires")); err != nil {
		m.Expires = c.Now().Add(defaultExpires)
	}
	if m.Modified, err = http.ParseTime(resp.Header.Get("Last-Modified")); err != nil {
		m.Modified = c.Now()
	}
	if m.NotModified {
		return m, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		snippet := string(data)
		if len(snippet) > 2000 {
			snippet = snippet[:2000]
		}
		return Meta{}, &StatusError{Status: resp.StatusCode, Body: snippet}
	}
	if r.Out == nil || len(data) == 0 {
		return m, nil
	}
	if err := json.Unmarshal(data, r.Out); err != nil {
		return Meta{}, fmt.Errorf("esi %s: decode: %w", routeOf(r.Path), err)
	}
	return m, nil
}

// routeOf is a path without its query and with {} for its IDs, which are
// nobody's business in a log.
func routeOf(path string) string {
	path, _, _ = strings.Cut(path, "?")
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if strings.ContainsAny(p, "0123456789") {
			parts[i] = "{}"
		}
	}
	return strings.Join(parts, "/")
}

// noteErrorLimit schedules a pause until the error window resets when the
// remaining budget is below the floor.
func (c *Client) noteErrorLimit(h http.Header) {
	remain, err := strconv.Atoi(h.Get("X-ESI-Error-Limit-Remain"))
	if err != nil {
		return
	}
	// A missing or unusable reset header counts as a full window,
	// conservatively.
	wait := defaultErrorReset
	if reset, err := strconv.Atoi(h.Get("X-ESI-Error-Limit-Reset")); err == nil && reset > 0 {
		wait = time.Duration(reset) * time.Second
	}
	until := c.Now().Add(wait)
	c.mu.Lock()
	c.remain, c.remainOK, c.remainUntil = remain, true, until
	c.mu.Unlock()
	if remain >= errorLimitFloor {
		return
	}
	c.mu.Lock()
	if until.After(c.pauseUntil) {
		c.pauseUntil = until
	}
	c.mu.Unlock()
}

const (
	// rateLimitPause is how long a caller stops when ESI limits it and says
	// nothing about when to come back, or when a token bucket is nearly empty
	// (its tokens come back over a floating window we cannot see).
	rateLimitPause = time.Minute
	// bucketFloorFraction is the share of a token bucket below which its
	// caller stops, at least bucketFloor tokens: an error costs 5.
	bucketFloorFraction = 0.1
	bucketFloor         = 5
)

// bucket is what ESI limits together: a group of routes for one character, or
// for this server where no character is involved (0). ESI names the group in
// its answers; until then a route counts by itself.
type bucket struct {
	character int64
	route     string
}

// PausedError means that nothing was requested, because ESI is limiting this
// server or the character until then.
type PausedError struct{ Until time.Time }

func (e *PausedError) Error() string { return "esi: paused while ESI is limiting requests" }

// key is the bucket with its group in place of the route. c.mu is held.
func (c *Client) key(b bucket) bucket {
	if g := c.groups[b.route]; g != "" {
		b.route = g
	}
	return b
}

// pausedUntil is when a call may be made, or zero for now.
func (c *Client) pausedUntil(b bucket) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	until := c.pauseUntil
	if t := c.pauses[c.key(b)]; t.After(until) {
		until = t
	}
	if !c.Now().Before(until) {
		return time.Time{}
	}
	return until
}

// noteRateLimit pauses when ESI says it is limiting: everything after a 420
// (error limit reached; until the error window resets), and the caller's
// bucket after a 429 (empty; Retry-After says for how long) or when
// X-Ratelimit-Remaining is nearly at zero.
func (c *Client) noteRateLimit(b bucket, status int, h http.Header) {
	seconds := func(name string) time.Duration {
		if s, err := strconv.Atoi(h.Get(name)); err == nil && s > 0 {
			return time.Duration(s) * time.Second
		}
		return 0
	}
	now := c.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if g := h.Get("X-Ratelimit-Group"); g != "" {
		c.groups[b.route] = g
	}
	b = c.key(b)
	pause := func(d time.Duration) {
		for k, t := range c.pauses {
			if !now.Before(t) {
				delete(c.pauses, k)
			}
		}
		if until := now.Add(d); until.After(c.pauses[b]) {
			c.pauses[b] = until
		}
	}
	switch status {
	case 420:
		wait := cmp.Or(seconds("Retry-After"), seconds("X-ESI-Error-Limit-Reset"), rateLimitPause)
		if until := now.Add(wait); until.After(c.pauseUntil) {
			c.pauseUntil = until
		}
	case http.StatusTooManyRequests:
		pause(cmp.Or(seconds("Retry-After"), rateLimitPause))
	default:
		remain, err := strconv.Atoi(h.Get("X-Ratelimit-Remaining"))
		if err != nil {
			return
		}
		limit := 0
		if l, _, ok := strings.Cut(h.Get("X-Ratelimit-Limit"), "/"); ok {
			limit, _ = strconv.Atoi(l)
		}
		if remain < max(int(float64(limit)*bucketFloorFraction), bucketFloor) {
			pause(rateLimitPause)
		}
	}
}

// ClientStats is what the client has seen since startup, for the admin page.
type ClientStats struct {
	// Requests by outcome: 2xx, 4xx (including 420 and 429), 5xx, and no
	// response at all (timeouts, connection errors).
	OK, ClientErrors, ServerErrors, NoResponse int
	// BudgetRemain is ESI's error budget left in the current window, which
	// resets at BudgetResets; BudgetKnown is false when no response in the
	// current window carried one (the budget is then full).
	BudgetRemain int
	BudgetResets time.Time
	BudgetKnown  bool
	// Paused is whether the client is holding requests back now.
	Paused bool
}

// Stats returns the request counts and ESI's error budget.
func (c *Client) Stats() ClientStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.Now()
	s := ClientStats{
		OK: c.counts["2xx"], ClientErrors: c.counts["4xx"], ServerErrors: c.counts["5xx"], NoResponse: c.counts["error"],
		Paused: now.Before(c.pauseUntil),
	}
	if c.remainOK && now.Before(c.remainUntil) {
		s.BudgetRemain, s.BudgetResets, s.BudgetKnown = c.remain, c.remainUntil, true
	}
	return s
}

// Paused reports whether ESI is limiting the whole server.
func (c *Client) Paused() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Now().Before(c.pauseUntil)
}

func (c *Client) observe(outcome string) {
	c.mu.Lock()
	if c.counts == nil {
		c.counts = map[string]int{}
	}
	c.counts[outcome]++
	c.mu.Unlock()
}

// statusClass buckets an HTTP status for Stats.
func statusClass(code int) string {
	switch {
	case code >= 200 && code < 400:
		return "2xx"
	case code >= 500:
		return "5xx"
	}
	return "4xx"
}

// Named is what an ID stands for.
type Named struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"`
}

// Names looks IDs of any category up. ESI refuses a whole list for one ID it
// does not know, so such a list is halved until those are found; they are
// missing in the result. Each costs about 10 refusals, which EVE counts, so
// after maxNameRefusals it gives up with an error and what it has.
func (c *Client) Names(ctx context.Context, ids []int64) ([]Named, error) {
	left := maxNameRefusals
	return c.names(ctx, ids, &left)
}

const maxNameRefusals = 30

func (c *Client) names(ctx context.Context, ids []int64, left *int) ([]Named, error) {
	var out []Named
	for chunk := range slices.Chunk(ids, idsChunk) {
		var res []Named
		_, err := c.Do(ctx, Request{Method: http.MethodPost, Path: "/universe/names", Body: chunk, Out: &res})
		var se *StatusError
		if errors.As(err, &se) && se.Status == http.StatusNotFound {
			if *left--; *left < 0 {
				return out, errors.New("esi: too many IDs without a name")
			}
			if len(chunk) == 1 {
				continue
			}
			for half := range slices.Chunk(chunk, (len(chunk)+1)/2) {
				l, err := c.names(ctx, half, left)
				if res = append(res, l...); err != nil {
					return append(out, res...), err
				}
			}
		} else if err != nil {
			return out, err
		}
		out = append(out, res...)
	}
	return out, nil
}
