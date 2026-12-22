// Package esi is a read-only client for the EVE ESI API. Copied from
// eve-threat-server and extended with authorized, ETag-aware GETs.
package esi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultBase is the ESI base URL including the path prefix.
	DefaultBase = "https://esi.evetech.net/latest"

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

	// Now and Sleep default to real time; tests replace them.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error

	mu         sync.Mutex
	pauseUntil time.Time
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
		Sleep:     sleepCtx,
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// post sends body as JSON and decodes a 2xx response into out.
func (c *Client) post(ctx context.Context, path string, body, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodPost, path, payload, nil, out)
	return err
}

// Meta is what a response said about caching.
type Meta struct {
	ETag        string
	Expires     time.Time
	NotModified bool
}

// GetAuthed decodes GET path into out. It sends token as a bearer token and
// etag as If-None-Match, each only when not empty. On 304 out is untouched and
// Meta.NotModified is set. A missing or unusable Expires counts as 5 minutes.
func (c *Client) GetAuthed(ctx context.Context, path, token, etag string, out any) (Meta, error) {
	h := http.Header{}
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	if etag != "" {
		h.Set("If-None-Match", etag)
	}
	resp, err := c.do(ctx, http.MethodGet, path, nil, h, out)
	if err != nil {
		return Meta{}, err
	}
	m := Meta{ETag: resp.Header.Get("ETag"), NotModified: resp.StatusCode == http.StatusNotModified}
	if m.Expires, err = http.ParseTime(resp.Header.Get("Expires")); err != nil {
		m.Expires = c.Now().Add(defaultExpires)
	}
	return m, nil
}

// do sends one request (payload, when not nil, as JSON), waiting out a
// pause first, and decodes a 2xx response into out. The returned response is
// for its status and headers; its body is already consumed.
func (c *Client) do(ctx context.Context, method, path string, payload []byte, header http.Header, out any) (*http.Response, error) {
	c.mu.Lock()
	wait := c.pauseUntil.Sub(c.Now())
	c.mu.Unlock()
	if wait > 0 {
		if err := c.Sleep(ctx, wait); err != nil {
			return nil, err
		}
	}

	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		c.observe("error")
		return nil, fmt.Errorf("esi %s: %w", path, err)
	}
	defer resp.Body.Close()
	c.observe(statusClass(resp.StatusCode))
	c.noteErrorLimit(resp.Header)
	c.noteRateLimit(resp.StatusCode, resp.Header)

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("esi %s: read body: %w", path, err)
	}
	if resp.StatusCode == http.StatusNotModified {
		return resp, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		snippet := string(data)
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return nil, &StatusError{Status: resp.StatusCode, Body: snippet}
	}
	if err := json.Unmarshal(data, out); err != nil {
		return nil, fmt.Errorf("esi %s: decode: %w", path, err)
	}
	return resp, nil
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

// rateLimitPause is how long the client stops when ESI limits it and says
// nothing about when to come back, or when a route's token bucket is nearly
// empty (its tokens come back over a floating window we cannot see).
const rateLimitPause = time.Minute

// bucketFloorFraction is the share of a route's token bucket below which the
// client stops: ESI asks clients not to run at the limit.
const bucketFloorFraction = 0.1

// noteRateLimit pauses the client when ESI says it is limiting: a 429 (token
// bucket empty; Retry-After says for how long), a 420 (error limit reached;
// until the error window resets), or X-Ratelimit-Remaining nearly at zero.
func (c *Client) noteRateLimit(status int, h http.Header) {
	var wait time.Duration
	switch status {
	case http.StatusTooManyRequests, 420:
		wait = rateLimitPause
		if s, err := strconv.Atoi(h.Get("Retry-After")); err == nil && s > 0 {
			wait = time.Duration(s) * time.Second
		} else if s, err := strconv.Atoi(h.Get("X-ESI-Error-Limit-Reset")); err == nil && s > 0 {
			wait = time.Duration(s) * time.Second
		}
	default:
		remain, err := strconv.Atoi(h.Get("X-Ratelimit-Remaining"))
		if err != nil {
			return
		}
		limit := 0
		if l, _, ok := strings.Cut(h.Get("X-Ratelimit-Limit"), "/"); ok {
			limit, _ = strconv.Atoi(l)
		}
		floor := int(float64(limit) * bucketFloorFraction)
		if floor < errorLimitFloor {
			floor = errorLimitFloor
		}
		if remain >= floor {
			return
		}
		wait = rateLimitPause
	}
	until := c.Now().Add(wait)
	c.mu.Lock()
	if until.After(c.pauseUntil) {
		c.pauseUntil = until
	}
	c.mu.Unlock()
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

// Paused reports whether the client is holding requests back because ESI is
// limiting it. A caller that must not wait can skip its call instead.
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

// Names returns names for IDs of any category via POST /universe/names/.
func (c *Client) Names(ctx context.Context, ids []int64) (map[int64]string, error) {
	out := make(map[int64]string)
	for start := 0; start < len(ids); start += idsChunk {
		chunk := ids[start:min(start+idsChunk, len(ids))]
		var res []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		}
		if err := c.post(ctx, "/universe/names/", chunk, &res); err != nil {
			return nil, err
		}
		for _, r := range res {
			out[r.ID] = r.Name
		}
	}
	return out, nil
}
