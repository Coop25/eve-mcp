package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/intel"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
)

// spaceToolNames are the tools of tools_space.go that TestPublic_ToolSet expects.
var spaceToolNames = []string{"check_threats", "compare_routes", "find_wormholes", "check_data_sources"}

// spaceCalls are calls that work, for TestIsolation_Tools.
var spaceCalls = map[string]map[string]any{
	"check_threats": {"systems": "Jita"}, "compare_routes": {"from": "Jita", "to": "Amarr"}, "find_wormholes": {}, "check_data_sources": {},
}

// fakeIntel is what the sources say. Without threats the threat server is off.
type fakeIntel struct {
	threats map[int64]intel.Threat
	err     error // of the threat server
	kills   map[int64]intel.SystemKills
	noKills bool
	old     bool // the kills
	jumps   map[int64]int
	holes   []intel.Hole
	asked   [][]int64
	mu      sync.Mutex
}

func (f *fakeIntel) Threats(_ context.Context, ids []int64) (map[int64]intel.Threat, error) {
	f.mu.Lock()
	f.asked = append(f.asked, ids)
	f.mu.Unlock()
	if f.threats == nil && f.err == nil {
		return nil, intel.ErrOff
	}
	return f.threats, f.err
}

func (f *fakeIntel) Kills(context.Context) (intel.Kills, error) {
	if f.noKills {
		return intel.Kills{}, errors.New("down")
	}
	return intel.Kills{Systems: f.kills, Modified: t0.Add(-10 * time.Minute), Old: f.old}, nil
}

func (f *fakeIntel) Jumps(context.Context) (intel.Jumps, error) {
	if f.jumps != nil {
		return intel.Jumps{Systems: f.jumps}, nil
	}
	return intel.Jumps{Systems: map[int64]int{jita: 900}}, nil
}

func (f *fakeIntel) Holes(context.Context) (intel.Holes, error) {
	if f.holes == nil {
		return intel.Holes{}, intel.ErrOff
	}
	return intel.Holes{List: f.holes, Read: t0}, nil
}

func (f *fakeIntel) Health() []intel.Health {
	return []intel.Health{{Source: intel.ThreatServer, Configured: true, Requests: 3, CacheHits: 1, LastOK: t0, Coverage: &intel.Coverage{Live: true, CaughtUpAt: new(t0.Add(-90 * time.Second))}},
		{Source: intel.ESIActivity, Configured: true}, {Source: intel.EVEScout}}
}

// threat is a covered system that lost ships in the last hour, day and week.
func threat(hour, day, week int) (t intel.Threat) {
	t.Known, t.Complete, t.Live = true, true, true
	t.Kills.Hour.Ships, t.Kills.Day.Ships, t.Kills.Week.Ships = hour, day, week
	t.ByHour = make([]int, 24)
	t.ByHour[20] = week
	return t
}

// Alpha - Bravo - Delta is short through low security, Alpha - Carol - Echo -
// Delta and Alpha - Foxtrot - Golf - Delta are longer and high.
const (
	alpha = 30001001 + iota
	bravo
	delta
	carol
	echo
	foxtrot
	golf
	thera = 31000005
)

func skies(t *testing.T) *caller {
	c := characterSetup(t)
	d := store.RefData{Types: []store.RefType{{ID: rifter, Name: "Rifter", CategoryID: 6, Published: true}}, Regions: []store.RefRegion{{ID: 10000001, Name: "Here"}}}
	for _, y := range []struct {
		id   int64
		name string
		sec  float64
	}{{alpha, "Alpha", .9}, {bravo, "Bravo", .3}, {delta, "Delta", .8}, {carol, "Carol", .7}, {echo, "Echo", .6}, {foxtrot, "Foxtrot", .7}, {golf, "Golf", .5}, {thera, "Thera", -1}} {
		d.Systems = append(d.Systems, store.RefSystem{ID: y.id, Name: y.name, Security: y.sec, RegionID: 10000001})
	}
	for _, g := range [][2]int64{{alpha, bravo}, {bravo, delta}, {alpha, carol}, {carol, echo}, {echo, delta}, {alpha, foxtrot}, {foxtrot, golf}, {golf, delta}} {
		d.Gates = append(d.Gates, store.RefGate{From: g[0], To: g[1]}, store.RefGate{From: g[1], To: g[0]})
	}
	must(t, c.ref.ReplaceRef(ctx, "sky", d))
	c.i.threats = map[int64]intel.Threat{}
	for _, id := range []int64{alpha, bravo, delta, carol, echo, foxtrot, golf, thera} {
		c.i.threats[id] = threat(0, 0, 0)
	}
	return c
}

func system(l []map[string]any, name string) map[string]any {
	i := slices.IndexFunc(l, func(m map[string]any) bool { return m["system"] == name })
	if i < 0 {
		return nil
	}
	return l[i]
}

func TestCheckThreats(t *testing.T) {
	c := skies(t)
	camp := threat(2, 7, 14)
	camp.Categories.Gank = 3
	for i := range 2 {
		camp.RecentKills = append(camp.RecentKills, intel.RecentKill{ID: int64(i), At: t0.Add(-20 * time.Minute), Attackers: 4, AttackerCorp: 98, ShipName: "Bad\u202eger", Category: "gank"})
	}
	c.i.threats[bravo] = camp
	delete(c.i.threats, carol)
	gap := threat(0, 0, 0)
	gap.Complete = false
	c.i.threats[echo] = gap
	out := c.ok("check_threats", map[string]any{"around": "Alpha", "jumps": 2, "details": true})
	l := list(out["systems"])
	b := l[0]
	if b["system"] != "Bravo" || b["risk"] != "high" || b["confidence"] != "good" || b["ships_lost_24h"] != 7.0 || !strings.Contains(fmt.Sprint(b["why"]), "possible gate camp") || !strings.Contains(fmt.Sprint(b["why"]), "unusually busy") || b["jumps"] != 1.0 {
		t.Errorf("bravo %v", b)
	}
	if k := list(b["details"].(map[string]any)["newest_kills"]); len(k) != 2 || k[0]["ship"] != "Badger" || dig(b, "details", "kinds_of_kill_7d", "gank") != 3.0 {
		t.Errorf("details %v", b["details"])
	}
	if a := system(l, "Alpha"); a["risk"] != "lower" || !strings.Contains(fmt.Sprint(a["why"]), "no kills reported in 7 days") {
		t.Errorf("alpha %v", a)
	}
	// No answer, and an answer with gaps: both unknown, and never quiet.
	for _, name := range []string{"Carol", "Echo"} {
		if x := system(l, name); x["risk"] != "unknown" || x["ships_lost_7d"] != nil || strings.Contains(fmt.Sprint(x["why"]), "no kills reported") {
			t.Errorf("%s %v", name, x)
		}
	}
	if n := notes(out); !strings.Contains(n, "no system is ever safe") || !strings.Contains(n, "gaps") || out["systems_checked"] != 7.0 {
		t.Errorf("notes %v", out)
	}
	// Calm ones first, unknown ones last.
	l = list(c.ok("check_threats", map[string]any{"around": "Alpha", "jumps": 2, "sort_by": "calm"})["systems"])
	if l[len(l)-1]["risk"] != "unknown" || l[0]["risk"] != "lower" {
		t.Errorf("calm %v", l)
	}
	if h := out["hours_of_day"].(map[string]any); fmt.Sprint(h["busiest_utc"]) != "[18:00 21:00]" || h["kills_in_quietest"] != 0.0 {
		t.Errorf("hours %v", h)
	}
	for want, args := range map[string]map[string]any{"either": {"systems": "Alpha", "around": "Alpha"}, "no solar system": {"systems": "Nowhere"}, "activity must": {"systems": "Alpha", "activity": "x"}, "sort_by": {"systems": "Alpha", "sort_by": "x"}, "from 0": {"around": "Alpha", "jumps": 16}} {
		if _, e := c.call("check_threats", args); !strings.Contains(e, want) {
			t.Errorf("%v: %q", args, e)
		}
	}
}

// Without the threat server EVE's count shows danger, but never calm.
func TestCheckThreats_WithoutThreatServer(t *testing.T) {
	c := skies(t)
	c.i.threats, c.i.kills = nil, map[int64]intel.SystemKills{bravo: {Ships: 3}}
	out := c.ok("check_threats", map[string]any{"systems": "Bravo, Delta, Thera"})
	l := list(out["systems"])
	if b := system(l, "Bravo"); b["risk"] != "high" || b["confidence"] != "partial" || b["ships_lost_1h"] != 3.0 {
		t.Errorf("bravo %v", b)
	}
	if x := system(l, "Delta"); x["risk"] != "unknown" || x["ships_lost_1h"] != 0.0 {
		t.Errorf("delta %v", x)
	}
	// EVE's count has no wormhole systems, so 0 there would be wrong.
	if x := system(l, "Thera"); x["risk"] != "unknown" || x["ships_lost_1h"] != nil || x["confidence"] != "none" || x["security"] != nil {
		t.Errorf("thera %v", x)
	}
	if !strings.Contains(notes(out), "THREAT_SERVER_URL") {
		t.Errorf("notes %v", out["notes"])
	}
	c.i.err, c.i.noKills = errors.New("status 503"), true
	out = c.ok("check_threats", map[string]any{"systems": "Bravo"})
	if b := list(out["systems"])[0]; b["risk"] != "unknown" || b["confidence"] != "none" || !strings.Contains(notes(out), "status 503") {
		t.Errorf("all down %v", out)
	}
}

func TestCheckThreats_Characters(t *testing.T) {
	c := skies(t)
	seedChar(t, c.st, 2, "Abe")
	must(t, c.st.SetOptions(ctx, 1, []string{perms.Location}, store.Synced{}))
	c.f.answer = func(_, path string, _ any) (string, error) { return fmt.Sprintf(`{"solar_system_id":%d}`, bravo), nil }
	out := c.ok("check_threats", nil)
	if l := list(out["systems"]); len(l) != 1 || fmt.Sprint(l[0]["my_characters_here"]) != "[Zed]" || !strings.Contains(notes(out), "Abe") {
		t.Errorf("%v", out)
	}
	if fmt.Sprint(c.i.asked) != fmt.Sprintf("[[%d]]", bravo) {
		t.Errorf("sent %v", c.i.asked)
	}
}

func routes(out map[string]any) (got string) {
	for _, r := range list(out["routes"]) {
		got += fmt.Sprintf("%v %v; ", r["kind"], r["route"])
	}
	return got
}

func TestCompareRoutes(t *testing.T) {
	c := skies(t)
	c.i.threats[carol] = threat(3, 9, 30)
	out := c.ok("compare_routes", map[string]any{"from": "Alpha", "to": "Delta", "activity": "hauling"})
	if got := routes(out); !strings.HasPrefix(got, "[shortest] [Alpha Bravo Delta]; [high_security] [Alpha ") || !strings.Contains(got, "lowest_risk] [Alpha Foxtrot Golf Delta]") {
		t.Errorf("%s", got)
	}
	if !strings.Contains(out["comparison"].(string), "1 more jumps") || dig(out, "risk_by_system", "Bravo", "risk") == nil {
		t.Errorf("%v", out)
	}
	// Who tolerates risk doesn't make the detour.
	if got := routes(c.ok("compare_routes", map[string]any{"from": "Alpha", "to": "Delta", "risk_tolerance": "high"})); !strings.HasPrefix(got, "[shortest lowest_risk]") {
		t.Errorf("high tolerance: %s", got)
	}
	if got := routes(c.ok("compare_routes", map[string]any{"from": "Alpha", "to": "Delta", "avoid": "Bravo, Carol"})); !strings.HasPrefix(got, "[shortest high_security lowest_risk] [Alpha Foxtrot") {
		t.Errorf("avoid: %s", got)
	}
	for want, args := range map[string]map[string]any{"same solar": {"from": "Alpha", "to": "Alpha"}, "no way": {"from": "Alpha", "to": "Thera"}, "risk_tolerance": {"from": "Alpha", "to": "Delta", "risk_tolerance": "x"},
		"to is empty": {"from": "Alpha", "to": " "}, "ship_size": {"from": "Alpha", "to": "Delta", "ship_size": "x"}, "give from": {"to": "Delta"}, "from 0 to": {"from": "Alpha", "to": "Delta", "max_extra_jumps": 31}} {
		if _, e := c.call("compare_routes", args); !strings.Contains(e, want) {
			t.Errorf("%v: %q", args, e)
		}
	}
}

func hole(system int64, name, size string, left time.Duration) intel.Hole {
	return intel.Hole{HubID: thera, HubName: "Thera", HubSig: "HUB-1", SystemID: system, System: name, SystemSig: "SYS-1", Region: "Here", Class: "hs", Size: size, Type: "U210", Expires: t0.Add(left), Checked: t0, Reported: t0, Finished: true}
}

// Kills that may be missing never make a system look calm.
func TestAssess_PartialIsNotLower(t *testing.T) {
	y := store.RefSystem{ID: alpha, Name: "Alpha", Security: .9}
	gaps, old := threat(0, 0, 1), t0.Add(-6*24*time.Hour)
	gaps.LastKillAt, gaps.Complete = &old, false
	full := gaps
	full.Complete = true
	for name, tc := range map[string]struct {
		s    seen
		want string
	}{
		"one loss by EVE's count": {seen{counted: true, kills: intel.Kills{Systems: map[int64]intel.SystemKills{alpha: {Ships: 1}}}}, riskUnknown},
		"gaps":                    {seen{threats: map[int64]intel.Threat{alpha: gaps}}, riskUnknown},
		"no gaps":                 {seen{threats: map[int64]intel.Threat{alpha: full}}, riskLower},
		"many by EVE's count":     {seen{counted: true, kills: intel.Kills{Systems: map[int64]intel.SystemKills{alpha: {Ships: 9}}}}, riskHigh},
	} {
		if r := tc.s.assess(y, travelling, t0); r.Level != tc.want {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

// Many losses among thousands of ships are not a camp; among few they are.
func TestCheckThreats_Traffic(t *testing.T) {
	c := skies(t)
	c.i.threats = nil
	c.i.kills = map[int64]intel.SystemKills{alpha: {Ships: 20}, carol: {Ships: 20}}
	c.i.jumps = map[int64]int{alpha: 2800, carol: 600}
	out := c.ok("check_threats", map[string]any{"systems": "Alpha, Carol"})
	a, b := system(list(out["systems"]), "Alpha"), system(list(out["systems"]), "Carol")
	if a["risk"] != "elevated" || strings.Contains(fmt.Sprint(a["why"]), "camp") || !strings.Contains(fmt.Sprint(a["why"]), "2800 jumps") {
		t.Error(a)
	}
	if b["risk"] != "high" || !strings.Contains(fmt.Sprint(b["why"]), "camp") {
		t.Error(b)
	}
}

// The shortest way is not called the best without naming the safer space.
func TestCompareRoutes_NamesHighSecurity(t *testing.T) {
	c := skies(t)
	out := c.ok("compare_routes", map[string]any{"from": "Alpha", "to": "Delta", "risk_tolerance": "high"})
	if s := out["comparison"].(string); !strings.Contains(s, "0 systems below 0.5 instead of 1, for 1 more jumps") {
		t.Error(s)
	}
}

// The least risky route is no longer than asked for, even though the high
// security one that is shown beside it is.
func TestCompareRoutes_KeepsToTheDetour(t *testing.T) {
	c := skies(t)
	c.i.threats[bravo] = threat(3, 9, 30)
	args := map[string]any{"from": "Alpha", "to": "Delta", "max_extra_jumps": 0}
	if got := routes(c.ok("compare_routes", args)); !strings.HasPrefix(got, "[shortest lowest_risk] [Alpha Bravo Delta]; [high_security]") {
		t.Error(got)
	}
	args["max_extra_jumps"] = 1
	if got := routes(c.ok("compare_routes", args)); !strings.HasPrefix(got, "[shortest] [Alpha Bravo Delta]; [high_security lowest_risk]") {
		t.Error(got)
	}
}

// A way around the unknown is not said to have less risk when it has more.
func TestCompareRoutes_AroundTheUnknown(t *testing.T) {
	c := skies(t)
	delete(c.i.threats, carol)
	delete(c.i.threats, echo)
	c.i.threats[foxtrot] = threat(0, 2, 7)
	args := map[string]any{"from": "Alpha", "to": "Delta", "avoid": "Bravo"}
	s := fmt.Sprint(c.ok("compare_routes", args)["comparison"])
	if strings.Contains(s, "-") || strings.Contains(s, "lower the added-up") || !strings.Contains(s, "0 systems about which too little is known instead of 2") {
		t.Error(s)
	}
}

func TestCompareRoutes_Wormholes(t *testing.T) {
	c := skies(t)
	args := map[string]any{"from": "Alpha", "to": "Golf", "use_wormholes": true, "avoid": "Foxtrot"}
	c.i.holes = []intel.Hole{hole(alpha, "Alpha", "large", 5*time.Hour), hole(golf, "Golf", "medium", 2*time.Hour)}
	out := c.ok("compare_routes", args)
	r := list(out["routes"])[0]
	if fmt.Sprint(r["route"]) != "[Alpha Thera Golf]" {
		t.Fatalf("%s", routes(out))
	}
	if w := list(r["wormholes"]); len(w) != 2 || w[0]["signature"] != "SYS-1" || w[1]["signature"] != "HUB-1" || w[1]["hours_left_estimated"] != 2.0 || !strings.Contains(notes(out), "reports of other pilots") {
		t.Errorf("%v", r["wormholes"])
	}
	args["ship_size"] = "large"
	if got := routes(c.ok("compare_routes", args)); strings.Contains(got, "Thera") {
		t.Errorf("too small a hole: %s", got)
	}
	delete(args, "ship_size")
	c.i.holes[1].Expires = t0.Add(30 * time.Minute)
	if got := routes(c.ok("compare_routes", args)); strings.Contains(got, "Thera") {
		t.Errorf("about to close: %s", got)
	}
	c.i.holes = nil
	if out := c.ok("compare_routes", args); strings.Contains(routes(out), "Thera") || !strings.Contains(notes(out), "switched off") {
		t.Errorf("off: %v", out)
	}
}

func TestFindWormholes(t *testing.T) {
	c := skies(t)
	c.i.holes = []intel.Hole{hole(delta, "Delta", "large", 5*time.Hour), hole(bravo, "Bravo", "capital", 2*time.Hour), hole(31000100, "J1\u202e", "small", time.Hour)}
	c.i.holes[0].Finished = false
	l := list(c.ok("find_wormholes", map[string]any{"near": "Alpha"})["wormholes"])
	if len(l) != 3 || l[0]["system"] != "Bravo" || l[0]["jumps"] != 1.0 || l[1]["certainty"] != "partly_scanned" || l[2]["system"] != "J1" || l[2]["jumps"] != nil {
		t.Errorf("%v", l)
	}
	for want, args := range map[int]map[string]any{1: {"near": "Alpha", "jumps": 1}, 2: {"ship_size": "large"}, 0: {"hub": "Turnur"}, 3: {"filter": "HS"}} {
		if l := list(c.ok("find_wormholes", args)["wormholes"]); len(l) != want {
			t.Errorf("%v: %v", args, l)
		}
	}
	c.i.holes = nil
	if _, e := c.call("find_wormholes", nil); !strings.Contains(e, "switched off") {
		t.Errorf("%q", e)
	}
}

func TestCheckSources(t *testing.T) {
	l := list(setup(t).ok("check_data_sources", nil)["sources"])
	if len(l) != 3 || l[0]["state"] != "ok" || l[0]["cache_hit_percent"] != 25.0 || l[0]["kill_data_complete"] != false || l[0]["kill_data_minutes_behind"] != 1.5 || l[1]["state"] != "not_asked_yet" || l[2]["state"] != "not_configured" {
		t.Errorf("%v", l)
	}
}
