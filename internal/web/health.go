package web

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

const (
	// lateAfter is how far behind data may be before it is called late. The
	// syncer looks every second, but ESI can make it pause for some minutes
	// and a few failures in a row are ordinary.
	lateAfter = 10 * time.Minute
	// stuckAfter is when a failure no longer looks like one that ends by itself.
	stuckAfter = 24 * time.Hour

	// EVE stops every day at 11:00 UTC, usually for a quarter of an hour. The
	// rest is for slow starts and for the last retry to come round.
	downtimeStart = 11 * time.Hour
	downtimeLen   = 45 * time.Minute
	downtimeEarly = 5 * time.Minute
)

// itemState is how one kind of data of a character is doing.
type itemState string

const (
	stateFresh    itemState = "fresh"
	stateRetrying itemState = "retrying" // failed, but not for long
	stateFirst    itemState = "first"    // about to be fetched for the first time
	stateDowntime itemState = "downtime"
	stateLate     itemState = "late"    // should have been fetched, and wasn't tried
	stateFailing  itemState = "failing" // tried again and again
	stateBlocked  itemState = "blocked" // EVE no longer gives it: the player has to authorize again
	stateAsk      itemState = "ask"     // never had: the player has not given permission yet
	stateNoRole   itemState = "norole"  // the corporation gave the character no role for it
)

func (s itemState) tone() string {
	switch s {
	case stateFresh:
		return "good"
	case stateLate, stateFailing, stateRetrying:
		return "warn"
	case stateBlocked:
		return "bad"
	}
	return "wait"
}

// item is one kind of data of a character.
type item struct {
	Name, Group  string
	State        itemState
	Stuck        bool      // failing for so long that it won't end by itself
	LastOK, Next time.Time // zero: never, or not known
}

// itemOf judges one kind of data. st is nil when it was never tried.
func itemOf(c store.Character, ep syncer.Endpoint, st *store.SyncState, now time.Time) item {
	if st == nil {
		st = &store.SyncState{ExpiresAt: c.AddedAt}
	}
	due := syncer.NextDue(ep, *st)
	it := item{Name: ep.Label, Group: ep.Group, State: stateFresh, LastOK: st.LastOK, Next: due}
	if !syncer.Allowed(c, ep, *st) {
		granted := ep.Scope == "" || slices.Contains(c.Scopes, ep.Scope)
		switch {
		case c.TokenStatus == store.TokenRevoked:
			it.State = stateBlocked
		case !granted && st.LastOK.IsZero():
			it.State = stateAsk
		case granted && ep.Option == perms.Corporation: // no permission at EVE changes that
			it.State = stateNoRole
		default:
			it.State = stateBlocked
		}
		return it
	}
	// since is when newer data should have been here.
	since := due
	for n := range st.Failures {
		since = since.Add(-syncer.Backoff(n + 1))
	}
	y, m, d := now.UTC().Date()
	down := time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Add(downtimeStart)
	inDowntime := !now.Before(down) && now.Before(down.Add(downtimeLen)) && !since.Before(down.Add(-downtimeEarly))
	behind := now.Sub(since) > lateAfter
	switch {
	case inDowntime && (behind || st.Failures > 0):
		it.State = stateDowntime
	case behind && now.Sub(due) > lateAfter: // also when the retries have stopped
		it.State = stateLate
	case behind:
		it.State, it.Stuck = stateFailing, now.Sub(since) > stuckAfter
	case st.LastOK.IsZero(): // also after a failure: there is nothing to see yet
		it.State = stateFirst
	case st.Failures > 0:
		it.State = stateRetrying
	}
	return it
}

// characterHealth is how a character's data is doing.
type characterHealth struct {
	ID    int64
	Name  string
	Token string // a store.Token status
	Lacks bool   // it was not given every permission its options need
	Items []item
}

// healthOf judges those of the endpoints that are for the character.
func healthOf(ctx context.Context, st *store.User, c store.Character, all []syncer.Endpoint, name string, states []store.SyncState, now time.Time) characterHealth {
	h := characterHealth{ID: c.ID, Name: name, Token: c.TokenStatus, Lacks: len(perms.Missing(c)) > 0}
	// What was never tried may be new since an update, or since an option was
	// turned on. It is late only if the syncer has done nothing since.
	for _, s := range states {
		if s.LastOK.After(c.AddedAt) {
			c.AddedAt = s.LastOK
		}
	}
	for _, ep := range syncer.Applying(ctx, st, c, all) {
		var state *store.SyncState
		if i := slices.IndexFunc(states, func(s store.SyncState) bool { return s.Endpoint == ep.Name }); i >= 0 {
			state = &states[i]
		}
		h.Items = append(h.Items, itemOf(c, ep, state, now))
	}
	return h
}

// in names the items in one of the states.
func (h characterHealth) in(states ...itemState) (names []string) {
	for _, it := range h.Items {
		if slices.Contains(states, it.State) {
			names = append(names, it.Name)
		}
	}
	return names
}

// verdict is a short judgement with a tone: good, wait, warn or bad.
type verdict struct{ Tone, Text string }

// tally counts items by what matters to people. Those a character has no
// permission or role for are in neither bad nor all.
type tally struct{ bad, all, first, down, ask int }

func (t *tally) add(items []item) {
	for _, it := range items {
		switch it.State {
		case stateAsk:
			t.ask++
			continue
		case stateNoRole:
			continue
		case stateLate, stateFailing, stateBlocked:
			t.bad++
		case stateFirst:
			t.first++
		case stateDowntime:
			t.down++
		}
		t.all++
	}
}

// group is the items under one heading.
type group struct {
	verdict
	Name  string
	Items []item
	Open  bool
}

// Groups are the character's items by heading, what is wrong first. Those that
// only lack permission are left out: Asked has them.
func (h characterHealth) Groups() (out []group) {
	for _, it := range h.Items {
		if it.State == stateAsk {
			continue
		}
		i := slices.IndexFunc(out, func(g group) bool { return g.Name == it.Group })
		if i < 0 {
			i = len(out)
			out = append(out, group{Name: it.Group})
		}
		out[i].Items = append(out[i].Items, it)
	}
	for i := range out {
		g := &out[i]
		bad := func(it item) int {
			if tone := it.State.tone(); tone == "bad" || tone == "warn" {
				return 0
			}
			return 1
		}
		slices.SortStableFunc(g.Items, func(a, b item) int { return bad(a) - bad(b) })
		var t tally
		t.add(g.Items)
		switch {
		case h.Token == store.TokenRevoked: // said once above; a list of everything adds nothing
			g.verdict = verdict{"bad", "Stopped"}
			continue
		case t.all == 0:
			g.verdict = verdict{"wait", "Needs a role in the corporation"}
		case t.bad == t.all:
			g.verdict = verdict{"bad", "Out of date"}
		case t.bad > 0:
			g.verdict = verdict{"warn", fmt.Sprintf("%d of %d out of date", t.bad, t.all)}
		case t.first > 0:
			g.verdict = verdict{"wait", "Being fetched for the first time"}
		case t.down > 0:
			g.verdict = verdict{"wait", "Waiting for EVE's daily downtime to end"}
		default:
			g.verdict = verdict{"good", "Up to date"}
		}
		g.Open = t.bad > 0
	}
	return out
}

// Asked names the kinds of data that wait for the player's permission.
func (h characterHealth) Asked() []string { return h.in(stateAsk) }

// Summary says in a few words how all of the character's data is.
func (h characterHealth) Summary() verdict {
	var t tally
	t.add(h.Items)
	switch {
	case h.Token == store.TokenRevoked:
		return verdict{"bad", "Updates have stopped"}
	case t.bad > 0 && t.bad == t.all:
		return verdict{"bad", "All data is out of date"}
	case t.bad > 0:
		return verdict{"warn", fmt.Sprintf("%d of %d kinds of data out of date", t.bad, t.all)}
	case t.first > 0:
		return verdict{"wait", "Being fetched for the first time"}
	case t.down > 0:
		return verdict{"wait", "Waiting for EVE's daily downtime to end"}
	case t.ask > 0:
		return verdict{"wait", "Up to date; more data needs your permission"}
	}
	return verdict{"good", "All data is up to date"}
}

// Open reports whether there is something to see in the details.
func (h characterHealth) Open() bool { return h.Summary().Tone != "good" }

// verdictOf answers whether a user's data is up to date.
func verdictOf(chars []characterHealth) verdict {
	var t tally
	for _, h := range chars {
		t.add(h.Items)
	}
	switch {
	case len(chars) == 0:
		return verdict{"wait", "No characters yet"}
	case t.bad > 0 && t.bad == t.all:
		return verdict{"bad", "Your data is out of date"}
	case t.bad > 0:
		return verdict{"warn", "Some of your data is out of date"}
	case t.first > 0:
		return verdict{"wait", "Your data is being fetched for the first time"}
	case t.down > 0:
		return verdict{"wait", "Waiting for EVE's daily downtime to end"}
	case t.ask > 0:
		return verdict{"wait", "Your data is up to date, and more can be added"}
	}
	return verdict{"good", "Your data is up to date"}
}

// todo is something that needs attention. Action is the button that fixes it:
// authorize, sync or connect, or "" when there is nothing to do.
type todo struct {
	Tone, Text, Detail string
	Action             string
	ID                 int64     // the character to authorize or sync
	Next               time.Time // when it is tried again by itself
}

// todosOf lists what needs attention, what the user has to do first.
func todosOf(chars []characterHealth, connected bool) []todo {
	var authorize, sync, wait []todo
	var failing []string
	var next time.Time
	stuck := false
	for _, h := range chars {
		blocked, late := h.in(stateBlocked), h.in(stateLate)
		again := "Choose this character on EVE's page."
		switch {
		case h.Token == store.TokenRevoked:
			authorize = append(authorize, todo{Tone: "bad", Action: "authorize", ID: h.ID, Text: h.Name + " has to be authorized again",
				Detail: "EVE no longer accepts the permission it had, so its data stays as it is. " + again})
		case len(blocked) > 0:
			authorize = append(authorize, todo{Tone: "bad", Action: "authorize", ID: h.ID, Text: h.Name + " has to be authorized again",
				Detail: "EVE does not give permission for: " + listed(blocked) + ". " + again})
		case h.Lacks:
			detail := "Something you turned on for it only works with your permission. "
			if ask := h.Asked(); len(ask) > 0 {
				detail = "This server can keep more for you now, once you allow it: " + listed(ask) + ". "
			}
			authorize = append(authorize, todo{Tone: "wait", Action: "authorize", ID: h.ID, Text: h.Name + " needs your permission for more",
				Detail: detail + "Everything it already may do goes on. " + again})
		case h.Token != store.TokenOK:
			authorize = append(authorize, todo{Tone: "warn", Action: "authorize", ID: h.ID, Text: h.Name + " is missing some permissions",
				Detail: "What is shown here is not affected. Authorize it again to give them. " + again})
		}
		if len(late) > 0 {
			sync = append(sync, todo{Tone: "warn", Action: "sync", ID: h.ID, Text: h.Name + " is late",
				Detail: "No update yet for " + strings.ToLower(listed(late)) + ", though one is due."})
		}
		for _, it := range h.Items {
			if it.State != stateFailing {
				continue
			}
			if !slices.Contains(failing, h.Name) {
				failing = append(failing, h.Name)
			}
			stuck = stuck || it.Stuck
			if next.IsZero() || it.Next.Before(next) {
				next = it.Next
			}
		}
	}
	if len(failing) > 0 {
		t := todo{Tone: "warn", Text: "Updates are failing for " + listed(failing), Next: next,
			Detail: "Usually EVE's servers are having trouble. Nothing to do: it is tried again by itself."}
		if stuck {
			t.Tone, t.Detail = "bad", "This has gone on for more than a day, so it may not end by itself. Tell the admin; the reason is in the server's log."
		}
		wait = append(wait, t)
	}
	if len(chars) > 0 && !connected {
		wait = append(wait, todo{Tone: "wait", Action: "connect", Text: "No program is connected",
			Detail: "Connect Claude, ChatGPT or Codex so that it can read your data."})
	}
	return slices.Concat(authorize, sync, wait)
}

// listed joins names, only counting the last ones of a long list.
func listed(names []string) string {
	n := len(names)
	switch {
	case n == 0:
		return ""
	case n == 1:
		return names[0]
	case n > 3:
		return fmt.Sprintf("%s and %d more", strings.Join(names[:2], ", "), n-2)
	}
	return strings.Join(names[:n-1], ", ") + " and " + names[n-1]
}

// duration is d in its largest unit, "" for less than a minute.
func duration(d time.Duration) string {
	for _, u := range []struct {
		name string
		of   time.Duration
	}{{"day", 24 * time.Hour}, {"hour", time.Hour}, {"minute", time.Minute}} {
		if n := int(d / u.of); n == 1 {
			return "1 " + u.name
		} else if n > 1 {
			return fmt.Sprintf("%d %ss", n, u.name)
		}
	}
	return ""
}
