package intel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The rules here are those of docs/activity-api.md in the threat server's
// repository: above all, that no answer never looks like a quiet system.
const (
	windowHours = 168
	maxSystems  = 200 // in one request

	threatTimeout = 5 * time.Second  // the server stops at 4
	threatPace    = time.Second      // from one request to the next
	refreshAge    = time.Minute      // a younger answer is not asked for again
	threatFresh   = 2 * time.Minute  // an older one says nothing
	personWait    = 10 * time.Minute // somebody has to act: the token or the address is wrong
	maxWait       = 24 * time.Hour
	maxAnswer     = 4 << 20
	soon          = 6 * time.Second // a pause this short is worth waiting for
)

// Coverage says whether kills may be missing from an answer.
type Coverage struct {
	Complete   bool       `json:"complete"`
	Live       bool       `json:"live"`
	CaughtUpAt *time.Time `json:"caught_up_at"`
}

// Count is ships and pods destroyed. Structures are neither.
type Count struct {
	Ships int `json:"ships"`
	Pods  int `json:"pods"`
}

// Activity is a system's kills over 7 days.
type Activity struct {
	SystemID int64 `json:"system_id"`
	Known    bool  `json:"known"`
	Kills    struct {
		Hour Count `json:"last_1h"`
		Day  Count `json:"last_24h"`
		Week Count `json:"last_7d"`
	} `json:"kills"`
	Categories struct {
		Hunter       int `json:"hunter"`
		PvEVictim    int `json:"pve_victim"`
		Fleet        int `json:"fleet"`
		Gank         int `json:"gank"`
		Structure    int `json:"structure"`
		Other        int `json:"other"`
		Unclassified int `json:"unclassified"`
	} `json:"categories"`
	GangSizes struct {
		Solo   int `json:"solo"`
		Small  int `json:"small"`
		Medium int `json:"medium"`
		Large  int `json:"large"`
	} `json:"gang_sizes"`
	LastKillAt       *time.Time   `json:"last_kill_at"`
	ByHour           []int        `json:"kills_by_hour"` // of the day, in UTC
	TopAttackerShips []TopShip    `json:"top_attacker_ships"`
	RecentKills      []RecentKill `json:"recent_kills"`
}

// TopShip is a ship group attackers flew, and on how many kills.
type TopShip struct {
	Kind  string `json:"kind"`
	ID    int32  `json:"id"`
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// RecentKill is one of a system's newest kills.
type RecentKill struct {
	ID               int64     `json:"killmail_id"`
	At               time.Time `json:"at"`
	ShipTypeID       int32     `json:"victim_ship_type_id"`
	ShipName         string    `json:"victim_ship_name"`
	Attackers        int       `json:"attacker_count"`
	AttackerCorp     int64     `json:"attacker_corp_id"`
	AttackerAlliance int64     `json:"attacker_alliance_id"`
	Category         string    `json:"category"`
}

// State is what may be said about a system.
type State string

const (
	Unknown State = "unknown"  // never the same as quiet or safe
	Quiet   State = "quiet"    // no kills reported in 7 days
	Active  State = "active"   // kills reported in 7 days
	AtLeast State = "at_least" // the same, but more may be missing
)

// Threat is what the threat server said about a system.
type Threat struct {
	Activity
	Coverage
	Generated time.Time
	asked     time.Time
}

func (t Threat) hasKills() bool {
	var none Activity
	return t.LastKillAt != nil || t.Kills != none.Kills || t.Categories != none.Categories || t.GangSizes != none.GangSizes ||
		len(t.RecentKills) > 0 || len(t.TopAttackerShips) > 0 || slices.ContainsFunc(t.ByHour, func(n int) bool { return n != 0 })
}

// State of the zero Threat is Unknown.
func (t Threat) State() State {
	covered := t.Complete && t.Live
	switch {
	case !t.Known:
		return Unknown
	case t.hasKills() && covered:
		return Active
	case t.hasKills():
		return AtLeast
	case covered:
		return Quiet
	}
	return Unknown
}

type threatClient struct {
	url, token, agent string
	http              *http.Client
	now               func() time.Time
	pace              time.Duration
	meter             meter

	turn chan struct{} // held by the one call that may send
	next time.Time     // of the holder of turn

	mu       sync.Mutex
	entries  map[int64]Threat
	until    time.Time // nothing is sent before
	why      error
	coverage *Coverage
}

func newThreat(url, token, agent string, now func() time.Time) *threatClient {
	return &threatClient{url: url, token: token, agent: agent, http: httpClient(url, threatTimeout), now: now, pace: threatPace,
		turn: make(chan struct{}, 1), entries: map[int64]Threat{}}
}

func (c *threatClient) health() Health {
	h := c.meter.health(ThreatServer)
	c.mu.Lock()
	defer c.mu.Unlock()
	h.PausedUntil, h.Coverage = c.until, c.coverage
	if !c.now().Before(c.until) {
		h.PausedUntil = time.Time{}
	}
	return h
}

// Threats asks for these systems' kills. Systems without a fresh answer are
// missing, and unknown; the error says why some are.
func (c *Client) Threats(ctx context.Context, systems []int64) (map[int64]Threat, error) {
	if c.threat == nil {
		return nil, ErrOff
	}
	return c.threat.get(ctx, systems)
}

func (c *threatClient) get(ctx context.Context, systems []int64) (map[int64]Threat, error) {
	if len(c.due(systems)) == 0 {
		c.meter.hit()
		return c.held(systems), nil
	}
	select {
	case c.turn <- struct{}{}:
		defer func() { <-c.turn }()
	case <-ctx.Done():
		return c.held(systems), errors.New("no answer in time")
	}
	due := c.due(systems) // some may have come meanwhile
	var err error
	for len(due) > 0 && err == nil {
		batch := due[:min(len(due), maxSystems)]
		if err = c.fetch(ctx, batch); err == nil {
			due = due[len(batch):]
		}
	}
	if err != nil { // a refresh that failed makes them unknown at once
		c.mu.Lock()
		for _, id := range due {
			delete(c.entries, id)
		}
		c.mu.Unlock()
	}
	return c.held(systems), err
}

func (c *threatClient) held(systems []int64) map[int64]Threat {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[int64]Threat, len(systems))
	for _, id := range systems {
		if t, ok := c.entries[id]; ok && c.now().Sub(t.asked) <= threatFresh {
			out[id] = t
		}
	}
	return out
}

func (c *threatClient) due(systems []int64) (due []int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := map[int64]bool{}
	for _, id := range systems {
		if id <= 0 || id > 1<<31-1 || seen[id] { // one bad ID fails the whole request
			continue
		}
		seen[id] = true
		if t, ok := c.entries[id]; !ok || c.now().Sub(t.asked) >= refreshAge {
			due = append(due, id)
		}
	}
	return due
}

func wait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return errors.New("no answer in time")
	}
}

// fetch asks for at most maxSystems systems, a second time after a short pause.
func (c *threatClient) fetch(ctx context.Context, systems []int64) error {
	for try := 0; ; try++ {
		c.mu.Lock()
		pause, why := c.until.Sub(c.now()), c.why
		c.mu.Unlock()
		if pause > 0 && (pause > soon || try == 0) {
			return why
		}
		if err := wait(ctx, max(pause, c.next.Sub(c.now()))); err != nil {
			return err
		}
		asked, began := c.now(), time.Now()
		c.next = asked.Add(c.pace)
		a, hold, err := c.send(ctx, systems)
		c.meter.done(asked, time.Since(began), err)
		c.mu.Lock()
		if err == nil {
			c.until, c.why, c.coverage = time.Time{}, nil, &a.Coverage
			maps.DeleteFunc(c.entries, func(_ int64, t Threat) bool { return asked.Sub(t.asked) > threatFresh })
			for _, s := range a.Systems {
				c.entries[s.SystemID] = Threat{Activity: s, Coverage: a.Coverage, Generated: a.Generated, asked: asked}
			}
			c.mu.Unlock()
			return nil
		}
		if ctx.Err() == nil {
			c.until, c.why = c.now().Add(hold), err
		}
		c.mu.Unlock()
		if try > 0 || hold > soon || ctx.Err() != nil {
			return err
		}
	}
}

type threatAnswer struct {
	Generated   time.Time  `json:"generated_at"`
	WindowHours int        `json:"window_hours"`
	Coverage    Coverage   `json:"coverage"`
	Systems     []Activity `json:"systems"`
}

// send returns the answer, or an error and how long to wait after it. No error
// quotes what was received: a proxy could repeat the token in it.
func (c *threatClient) send(ctx context.Context, systems []int64) (a threatAnswer, hold time.Duration, err error) {
	const short = 5 * time.Second
	body, err := json.Marshal(map[string]any{"systems": systems, "window_hours": windowHours})
	if err != nil {
		return a, short, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return a, personWait, errors.New("the address is not usable")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.agent)
	resp, err := c.http.Do(req)
	if err != nil {
		return a, short, unanswered(err)
	}
	defer resp.Body.Close()
	if s := resp.StatusCode; s != http.StatusOK {
		after, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		hold = min(max(time.Duration(after)*time.Second, short), maxWait)
		switch {
		case s == http.StatusUnauthorized:
			return a, personWait, errors.New("the token is missing, wrong or revoked (status 401)")
		case s == http.StatusForbidden:
			return a, personWait, errors.New("the token may not read kill activity (status 403)")
		case s == http.StatusTooManyRequests, s == http.StatusServiceUnavailable:
		case s >= 500:
			hold = max(hold, 30*time.Second)
		default: // the address, the server's version or a redirect
			hold = personWait
		}
		return a, hold, fmt.Errorf("status %d", s)
	}
	raw, err := readAll(resp.Body, maxAnswer)
	if err != nil {
		return a, short, err
	}
	if a, err = parseThreats(raw, systems); err != nil {
		return a, 30 * time.Second, err
	}
	return a, 0, nil
}

var errBadAnswer = errors.New("the answer is not a full one to what was asked")

// parseThreats refuses an answer that lacks anything: a missing number would
// read as 0, and that as quiet.
func parseThreats(raw []byte, asked []int64) (a threatAnswer, err error) {
	var loose any
	if json.Unmarshal(raw, &loose) != nil || !allThere(loose, reflect.TypeFor[threatAnswer]()) || json.Unmarshal(raw, &a) != nil {
		return a, errBadAnswer
	}
	if a.WindowHours != windowHours || a.Generated.IsZero() || a.Coverage.Live && a.Coverage.CaughtUpAt == nil || len(a.Systems) != len(asked) {
		return a, errBadAnswer
	}
	want := map[int64]bool{}
	for _, id := range asked {
		want[id] = true
	}
	for _, s := range a.Systems {
		if !want[s.SystemID] || len(s.ByHour) != 24 {
			return a, errBadAnswer
		}
		delete(want, s.SystemID) // a second one is not wanted any more
	}
	return a, nil
}

// allThere is whether every field of t is in v, and null only for pointers.
func allThere(v any, t reflect.Type) bool {
	if t == reflect.TypeFor[time.Time]() {
		return v != nil
	}
	switch t.Kind() {
	case reflect.Pointer:
		return v == nil || allThere(v, t.Elem())
	case reflect.Slice:
		l, ok := v.([]any)
		return ok && !slices.ContainsFunc(l, func(e any) bool { return !allThere(e, t.Elem()) })
	case reflect.Struct:
		m, ok := v.(map[string]any)
		if !ok {
			return false
		}
		for i := range t.NumField() {
			name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
			got, ok := m[name]
			if !ok || !allThere(got, t.Field(i).Type) {
				return false
			}
		}
		return true
	}
	return v != nil
}
