package web

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

var (
	noon    = time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC)
	skills  = syncer.Endpoints[0]
	corp    = syncer.Endpoints[3]
	granted = []string{"esi-skills.read_skills.v1", "esi-skills.read_skillqueue.v1"}
	fine    = store.Character{ID: 7, Name: "Zed", TokenStatus: store.TokenOK, Scopes: granted, AddedAt: noon.Add(-1000 * time.Hour)}
)

// failed is the state after n failed tries in a row, the first at start.
func failed(n int, start time.Time) *store.SyncState {
	at := start
	for i := 1; i < n; i++ {
		at = at.Add(syncer.Backoff(i))
	}
	return &store.SyncState{LastOK: start.Add(-2 * time.Minute), Failures: n, LastError: "esi: HTTP 503", ExpiresAt: at.Add(syncer.Backoff(n))}
}

func TestItemState(t *testing.T) {
	ok := func(due time.Duration) *store.SyncState {
		return &store.SyncState{LastOK: noon.Add(due - 2*time.Minute), ExpiresAt: noon.Add(due)}
	}
	with := func(change func(*store.Character)) store.Character { c := fine; change(&c); return c }
	revoked := with(func(c *store.Character) { c.TokenStatus = store.TokenRevoked })
	downtime := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	refused := failed(8, noon.Add(-time.Hour))
	refused.LastError = "esi: HTTP 403"
	for name, c := range map[string]struct {
		c    store.Character
		ep   syncer.Endpoint
		st   *store.SyncState // nil: never tried
		now  time.Time
		want itemState
	}{
		"not due yet":                     {fine, skills, ok(time.Minute), noon, stateFresh},
		"due right now":                   {fine, skills, ok(0), noon, stateFresh},
		"due a little while":              {fine, skills, ok(-lateAfter), noon, stateFresh},
		"due for too long":                {fine, skills, ok(-lateAfter - time.Second), noon, stateLate},
		"daily data, not due":             {fine, corp, &store.SyncState{LastOK: noon.Add(-23 * time.Hour), ExpiresAt: noon.Add(time.Hour)}, noon, stateFresh},
		"just added":                      {with(func(c *store.Character) { c.AddedAt = noon.Add(-time.Minute) }), skills, nil, noon, stateFirst},
		"added long ago, never tried":     {fine, skills, nil, noon, stateLate},
		"one failure":                     {fine, skills, failed(1, noon.Add(-10*time.Second)), noon, stateRetrying},
		"never fetched, one failure":      {fine, skills, &store.SyncState{ExpiresAt: noon.Add(50 * time.Second), LastError: "esi: HTTP 502", Failures: 1}, noon, stateFirst},
		"failing a few minutes":           {fine, skills, failed(4, noon.Add(-5*time.Minute)), noon, stateRetrying},
		"failing for long":                {fine, skills, failed(6, noon.Add(-16*time.Minute)), noon, stateFailing},
		"failed, but not tried again":     {fine, skills, failed(6, noon.Add(-3*time.Hour)), noon, stateLate},
		"revoked":                         {revoked, skills, ok(time.Minute), noon, stateBlocked},
		"revoked, public data":            {revoked, corp, ok(time.Minute), noon, stateBlocked},
		"permission never given":          {with(func(c *store.Character) { c.Scopes = nil }), skills, nil, noon, stateAsk},
		"permission gone again":           {with(func(c *store.Character) { c.Scopes = nil }), skills, ok(time.Minute), noon, stateBlocked},
		"revoked, never fetched":          {with(func(c *store.Character) { c.Scopes, c.TokenStatus = nil, store.TokenRevoked }), skills, nil, noon, stateBlocked},
		"refused for want of a role":      {fine, syncer.Endpoint{Scope: granted[0], Option: perms.Corporation}, refused, noon, stateNoRole},
		"permission not needed":           {with(func(c *store.Character) { c.Scopes = nil }), corp, ok(time.Minute), noon, stateFresh},
		"refused by EVE":                  {with(func(c *store.Character) { c.TokenStatus = store.TokenMissingScopes }), skills, refused, noon, stateBlocked},
		"another permission is missing":   {with(func(c *store.Character) { c.TokenStatus = store.TokenMissingScopes }), skills, ok(time.Minute), noon, stateFresh},
		"failing in the downtime":         {fine, skills, failed(6, downtime), downtime.Add(16 * time.Minute), stateDowntime},
		"first failure in the downtime":   {fine, skills, failed(1, downtime), downtime.Add(10 * time.Second), stateDowntime},
		"failing since before it":         {fine, skills, failed(8, downtime.Add(-30*time.Minute)), downtime.Add(5 * time.Minute), stateFailing},
		"failing long after it":           {fine, skills, failed(9, downtime), downtime.Add(50 * time.Minute), stateFailing},
		"fresh in the downtime":           {fine, skills, &store.SyncState{LastOK: downtime, ExpiresAt: downtime.Add(2 * time.Minute)}, downtime.Add(time.Minute), stateFresh},
		"late since before the downtime":  {fine, skills, &store.SyncState{LastOK: downtime.Add(-3 * time.Hour), ExpiresAt: downtime.Add(-2 * time.Hour)}, downtime.Add(time.Minute), stateLate},
		"late since the downtime started": {fine, skills, &store.SyncState{LastOK: downtime, ExpiresAt: downtime.Add(time.Minute)}, downtime.Add(20 * time.Minute), stateDowntime},
	} {
		if got := itemOf(c.c, c.ep, c.st, c.now); got.State != c.want {
			t.Errorf("%s: %v, want %v", name, got.State, c.want)
		}
	}
}

func TestItem_StuckAfterADay(t *testing.T) {
	at := noon
	st := &store.SyncState{Failures: 200, LastError: "tokens: x"}
	st.ExpiresAt = at.Add(5 * time.Minute)
	if !itemOf(fine, skills, st, at).Stuck {
		t.Error("200 failures are not called stuck")
	}
	if itemOf(fine, skills, failed(6, noon.Add(-16*time.Minute)), noon).Stuck {
		t.Error("a quarter of an hour is called stuck")
	}
}

// Whatever is synced has a name people understand, and a place.
func TestEndpoints_Labelled(t *testing.T) {
	seen := map[string]bool{}
	for _, ep := range syncer.Endpoints {
		if ep.Label == "" || ep.Group == "" || seen[ep.Name] {
			t.Errorf("%s has no label or group, or is there twice", ep.Name)
		}
		seen[ep.Name] = true
	}
}

func character(name string, states ...itemState) characterHealth {
	h := characterHealth{ID: 7, Name: name, Token: store.TokenOK}
	for i, s := range states {
		h.Items = append(h.Items, item{Name: []string{"Skills", "Skill queue", "Attributes"}[i], State: s, Next: noon.Add(time.Duration(i+3) * time.Minute)})
	}
	return h
}

func TestVerdict(t *testing.T) {
	for name, c := range map[string]struct {
		chars []characterHealth
		tone  string
		text  string
	}{
		"nobody":      {nil, "wait", "No characters yet"},
		"all fresh":   {[]characterHealth{character("A", stateFresh, stateFresh)}, "good", "Your data is up to date"},
		"a retry":     {[]characterHealth{character("A", stateFresh, stateRetrying)}, "good", "Your data is up to date"},
		"one late":    {[]characterHealth{character("A", stateFresh), character("B", stateLate)}, "warn", "Some of your data is out of date"},
		"one blocked": {[]characterHealth{character("A", stateFresh), character("B", stateBlocked)}, "warn", "Some of your data is out of date"},
		"all bad":     {[]characterHealth{character("A", stateFailing), character("B", stateBlocked)}, "bad", "Your data is out of date"},
		"first load":  {[]characterHealth{character("A", stateFresh), character("B", stateFirst)}, "wait", "Your data is being fetched for the first time"},
		"downtime":    {[]characterHealth{character("A", stateDowntime)}, "wait", "Waiting for EVE's daily downtime to end"},
		"to allow":    {[]characterHealth{character("A", stateFresh, stateAsk)}, "wait", "Your data is up to date, and more can be added"},
		"no role":     {[]characterHealth{character("A", stateFresh, stateNoRole)}, "good", "Your data is up to date"},
		"rest bad":    {[]characterHealth{character("A", stateLate, stateAsk, stateNoRole)}, "bad", "Your data is out of date"},
		"late in it":  {[]characterHealth{character("A", stateDowntime), character("B", stateLate)}, "warn", "Some of your data is out of date"},
	} {
		if v := verdictOf(c.chars); v.Tone != c.tone || v.Text != c.text {
			t.Errorf("%s: %+v", name, v)
		}
	}
}

func TestTodos(t *testing.T) {
	revoked := character("Rev", stateBlocked, stateBlocked)
	revoked.Token = store.TokenRevoked
	missing := character("Mis", stateBlocked, stateFresh)
	missing.Token = store.TokenMissingScopes
	unused := character("Unused", stateFresh)
	unused.Token = store.TokenMissingScopes
	more, acts, both := character("More", stateFresh, stateAsk), character("Acts", stateFresh), character("Both", stateBlocked, stateAsk)
	more.Lacks, acts.Lacks, both.Lacks = true, true, true
	stuck := character("Stuck", stateFailing)
	stuck.Items[0].Stuck = true
	for name, c := range map[string]struct {
		chars     []characterHealth
		connected bool
		want      []string // action and words of each
	}{
		"nothing":           {[]characterHealth{character("A", stateFresh)}, true, nil},
		"a retry":           {[]characterHealth{character("A", stateRetrying)}, true, nil},
		"downtime":          {[]characterHealth{character("A", stateDowntime)}, true, nil},
		"no characters":     {nil, false, nil}, // the page starts with adding one
		"nothing connected": {[]characterHealth{character("A", stateFresh)}, false, []string{"connect: "}},
		"revoked":           {[]characterHealth{revoked}, true, []string{"authorize: Rev"}},
		"a refused kind":    {[]characterHealth{missing}, true, []string{"authorize: Skills"}},
		"a permission":      {[]characterHealth{unused}, true, []string{"authorize: Unused"}},
		"new kinds":         {[]characterHealth{more}, true, []string{"authorize: allow it: Skill queue."}},
		"a new option":      {[]characterHealth{acts}, true, []string{"authorize: turned on"}},
		"new and refused":   {[]characterHealth{both}, true, []string{"authorize: EVE does not give permission for: Skills."}}, // once is enough
		"late":              {[]characterHealth{character("A", stateLate, stateFresh, stateLate)}, true, []string{"sync: skills and attributes"}},
		"failing, as one":   {[]characterHealth{character("A", stateFailing), character("B", stateFailing)}, true, []string{"none: A and B"}},
		"failing for a day": {[]characterHealth{stuck}, true, []string{"none: admin"}},
		"what to do first":  {[]characterHealth{character("F", stateFailing), character("L", stateLate), revoked}, false, []string{"authorize: Rev", "sync: L", "none: F", "connect: "}},
		"blocked and late":  {[]characterHealth{character("A", stateBlocked, stateLate)}, true, []string{"authorize: A", "sync: skill queue"}},
	} {
		got := todosOf(c.chars, c.connected)
		ok := len(got) == len(c.want)
		for i := range min(len(got), len(c.want)) {
			action, words, _ := strings.Cut(c.want[i], ": ")
			a := got[i].Action
			if a == "" {
				a = "none"
			}
			ok = ok && a == action && strings.Contains(got[i].Text+" "+got[i].Detail, words)
		}
		if !ok {
			t.Errorf("%s: %+v, want %v", name, got, c.want)
		}
	}
}

func TestGroups(t *testing.T) {
	h := characterHealth{Token: store.TokenOK}
	for _, s := range []struct {
		group string
		state itemState
	}{{"Fine", stateFresh}, {"Some", stateFresh}, {"All", stateLate}, {"Some", stateFailing}, {"Fine", stateRetrying}, {"Some", stateAsk}, {"New", stateFirst}, {"Role", stateNoRole}, {"Asked", stateAsk}} {
		h.Items = append(h.Items, item{Group: s.group, State: s.state})
	}
	var got []string
	for _, g := range h.Groups() {
		got = append(got, fmt.Sprint(g.Name, " ", g.Tone, " ", g.Open, ": ", g.Text))
	}
	if want := []string{"Fine good false: Up to date", "Some warn true: 1 of 2 out of date", "All bad true: Out of date",
		"New wait false: Being fetched for the first time", "Role wait false: Needs a role in the corporation"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	if first := h.Groups()[1].Items[0].State; first != stateFailing {
		t.Errorf("%s comes before what is wrong", first)
	}
	h.Token = store.TokenRevoked
	for _, g := range h.Groups() {
		if g.Open || g.Text != "Stopped" {
			t.Errorf("revoked: %+v", g)
		}
	}
}

// What an update or an option adds is not late the moment it appears.
func TestHealth_NewKindsAreNotLate(t *testing.T) {
	f := setup(t)
	f.Character(f.A, 7, "Zed")
	c, err := f.Of(f.A).Store.GetCharacter(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	c.Scopes = perms.Core
	for lastSync, want := range map[time.Duration]itemState{time.Minute: stateFirst, time.Hour: stateLate} {
		states := []store.SyncState{{Endpoint: "attributes", LastOK: noon.Add(-lastSync), ExpiresAt: noon}}
		h := healthOf(ctx, f.Of(f.A).Store, c, []syncer.Endpoint{skills}, "Zed", states, noon)
		if len(h.Items) != 1 || h.Items[0].State != want {
			t.Errorf("last sync %v ago: %+v, want %s", lastSync, h.Items, want)
		}
	}
}

func TestDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0: "", 59 * time.Second: "", 60 * time.Second: "1 minute", 119 * time.Minute: "1 hour",
		47 * time.Hour: "1 day", 48 * time.Hour: "2 days", 90 * 24 * time.Hour: "90 days", -5 * time.Minute: "",
	} {
		if got := duration(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}

func TestListed(t *testing.T) {
	for want, l := range map[string][]string{"": nil, "A": {"A"}, "A and B": {"A", "B"}, "A, B and C": {"A", "B", "C"}, "A, B and 3 more": {"A", "B", "C", "D", "E"}} {
		if got := listed(l); got != want {
			t.Errorf("%v: %q, want %q", l, got, want)
		}
	}
	if !slices.Equal([]string{listed([]string{"A", "B", "C", "D"})}, []string{"A, B and 2 more"}) {
		t.Error("four")
	}
}
