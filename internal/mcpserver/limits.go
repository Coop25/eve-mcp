package mcpserver

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

const (
	// callsPerUser and callsAtOnce are how many calls run at the same time;
	// others wait. Each may load a lot of records.
	callsPerUser = 3
	callsAtOnce  = 8
	// maxRefusals is how many questions of one user EVE may refuse in
	// refusalSpan. EVE counts them for the whole server, at about 100 a minute.
	maxRefusals = 40
	refusalSpan = time.Minute
)

// limits keep one user from using up what all share.
type limits struct {
	all chan struct{}

	mu       sync.Mutex
	users    map[string]chan struct{}
	refusals map[string][]time.Time
}

// Limits are shared by all that work on users' data: the tools and the panel's
// dashboard. One user's turns and refusals count for both together.
type Limits = limits

// NewLimits is for Security and NewDashboards, the same for both.
func NewLimits() *Limits { return newLimits() }

func newLimits() *limits {
	return &limits{all: make(chan struct{}, callsAtOnce), users: map[string]chan struct{}{}, refusals: map[string][]time.Time{}}
}

// enter waits for a turn. ok is false when ctx ended first.
func (l *limits) enter(ctx context.Context, user string) (leave func(), ok bool) {
	l.mu.Lock()
	mine := l.users[user]
	if mine == nil {
		mine = make(chan struct{}, callsPerUser)
		l.users[user] = mine
	}
	l.mu.Unlock()
	// The user's own turn first: whoever waits for it is in nobody's way.
	select {
	case mine <- struct{}{}:
	case <-ctx.Done():
		return nil, false
	}
	select {
	case l.all <- struct{}{}:
	case <-ctx.Done():
		<-mine
		return nil, false
	}
	return func() { <-l.all; <-mine }, true
}

// mayAsk fails when EVE refused too much from the user lately.
func (l *limits) mayAsk(user string, now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refusals[user] = slices.DeleteFunc(l.refusals[user], func(t time.Time) bool { return !t.After(now.Add(-refusalSpan)) })
	if len(l.refusals[user]) >= maxRefusals {
		return tooMany{userError("EVE refused too many of these questions just now; check the IDs and names and try again in a minute")}
	}
	return nil
}

// tooMany is for the caller, and says that nothing was sent.
type tooMany struct{ userError }

func (t tooMany) Unwrap() []error { return []error{t.userError, syncer.ErrNotSent} }

// asked notes what EVE answered.
func (l *limits) asked(user string, now time.Time, err error) {
	var se *esi.StatusError
	if errors.As(err, &se) && se.Status >= 400 && se.Status < 500 {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.refusals[user] = append(l.refusals[user], now)
	}
}

// turnedOff says whether a character is gone or lost an option since before.
func turnedOff(before, now []store.Character) bool {
	return slices.ContainsFunc(before, func(b store.Character) bool {
		i := slices.IndexFunc(now, func(c store.Character) bool { return c.ID == b.ID })
		return i < 0 || slices.ContainsFunc(b.Options, func(o string) bool { return !slices.Contains(now[i].Options, o) })
	})
}
