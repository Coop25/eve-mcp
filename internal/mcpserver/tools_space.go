package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/config"
	"github.com/Coop25/eve-mcp/internal/intel"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	mostThreats     = 200 // systems in one question
	mostRouteLooks  = 380 // whose kills decide a route: two requests
	defaultDetour   = 6
	mostDetour      = 30
	unsafeCost      = 50 // what a system below 0.5 costs a route that avoids them
	shownWormholes  = 40
	wormholeCaution = "Wormholes are reports of other pilots, not facts: one can have closed, lost mass or been watched since. Look at it in the game before relying on it."
)

// spaceTools are about danger and ways through space.
func (d *deps) spaceTools() []tool {
	return []tool{
		newTool("check_threats", "How dangerous solar systems are right now and over the last 7 days: ships lost, ganks, hunters, signs of a gate camp, unusual activity, and at which hours of the day. "+
			"For named systems, for everything within some jumps of one, or for where my characters are. Use it to compare mining spots, to judge a place, or to find the calmest hour. For a way from one system to another use compare_routes. "+
			"Never tell the user that a system is safe.",
			Public, guarded(d, "check_threats", d.checkThreats)),
		newTool("compare_routes", "Compare ways to fly between two solar systems by risk: the shortest, the one through high security, and the one with the least risk for few extra jumps, with the danger of every system and why. "+
			"Can take reported wormholes through Thera and Turnur into account. Use it for hauling, for valuable ships, and for questions about the safest way or time; plan_route only counts jumps. Never tell the user that a route is safe.",
			Public, guarded(d, "compare_routes", d.compareRoutes)),
		newTool("find_wormholes", "List the wormholes that pilots have reported from Thera and Turnur: where they lead, how big a ship fits, how long they should last, and how far they are from a system.",
			Public, guarded(d, "find_wormholes", d.findWormholes)),
		newTool("check_data_sources", "See whether the sources behind the threat, route and wormhole tools work: when each last answered, failures, gaps in the kill data, and which are not configured. Also this server's version and build, and which tools it offers me or keeps back until an option is on. Use it when an answer is missing something, or a tool seems to be.",
			Public, guarded(d, "check_data_sources", d.checkSources)),
	}
}

type threatsIn struct {
	Systems    string `json:"systems,omitempty" jsonschema:"solar systems by name or ID, separated by commas, at most 200"`
	Around     string `json:"around,omitempty" jsonschema:"instead of systems: a solar system to look around"`
	Jumps      *int   `json:"jumps,omitempty" jsonschema:"how far around it, default 3, at most 15"`
	Characters string `json:"characters,omitempty" jsonschema:"without systems and around: whose current systems to look at, a character name, an account label, or all (the default). Needs their location option"`
	Activity   string `json:"activity,omitempty" jsonschema:"what for: travel (the default), hauling, mining or combat; it decides which kills count more"`
	SortBy     string `json:"sort_by,omitempty" jsonschema:"danger (the default), calm (the least dangerous first, unknown ones last) or jumps"`
	Details    bool   `json:"details,omitempty" jsonschema:"also kinds of kill, sizes of gangs, attackers' ships and the newest kills of each system"`
	Limit      int    `json:"limit,omitempty" jsonschema:"most systems listed, default 20, at most 100"`
}

type threatKill struct {
	Ship      string `json:"ship"`
	At        string `json:"at"`
	Attackers int    `json:"attackers"`
	Category  string `json:"category"`
	Killmail  string `json:"killmail"`
}

type threatDetail struct {
	Pods       int            `json:"pods_lost_7d"`
	Kinds      map[string]int `json:"kinds_of_kill_7d" jsonschema:"hunter, pve_victim (haulers and mining ships), fleet, gank, structure, other"`
	Gangs      map[string]int `json:"kills_by_gang_size_7d" jsonschema:"solo, small 2-5, medium 6-15, large 16 and more"`
	Attackers  []string       `json:"attackers_flew,omitempty"`
	Recent     []threatKill   `json:"newest_kills"`
	LastKill   string         `json:"last_kill,omitempty"`
	HoursOfDay *hoursOut      `json:"hours_of_day,omitempty"`
}

type threatRow struct {
	riskOut
	Jumps      *int          `json:"jumps,omitempty" jsonschema:"from around"`
	Characters []string      `json:"my_characters_here,omitempty"`
	Traffic    *int          `json:"ships_entered_1h,omitempty"`
	NPCs       *int          `json:"npcs_killed_1h,omitempty"`
	Details    *threatDetail `json:"details,omitempty"`
}

type threatsOut struct {
	Systems  []threatRow    `json:"systems"`
	Omitted  int            `json:"omitted"`
	Levels   map[string]int `json:"systems_by_risk" jsonschema:"of all that were looked at"`
	Hours    *hoursOut      `json:"hours_of_day,omitempty" jsonschema:"of all these systems together over 7 days; absent when there are too few kills to tell"`
	Notes    charNotes      `json:"notes"`
	KillsAt  string         `json:"last_hour_counted_at,omitempty" jsonschema:"when EVE counted; it does so once an hour"`
	Checked  int            `json:"systems_checked"`
	Basis    []basisOut     `json:"intelligence" jsonschema:"who told about kills, and how fresh that is; name it in the answer"`
	DataAsOf string         `json:"data_as_of"`
}

// systemList reads systems given by names or IDs.
func (d *deps) systemList(ctx context.Context, text string) ([]int64, error) {
	var out []int64
	for n := range strings.SplitSeq(text, ",") {
		if n = strings.TrimSpace(n); n == "" {
			continue
		}
		p, err := d.systemPlace(ctx, n)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(out, p.system) {
			out = append(out, p.system)
		}
		if len(out) > mostThreats {
			return nil, userErrorf("at most %d systems at once", mostThreats)
		}
	}
	return out, nil
}

// whereabouts is which system each character is in. It is asked for live and
// not kept (SEC-20).
func (d *deps) whereabouts(ctx context.Context, chars []store.Character, notes *charNotes) (map[int64][]string, error) {
	out := map[int64][]string{}
	for _, c := range chars {
		if !perms.On(c, perms.Location) {
			notes.add("%s", optionOff(c, perms.Location))
			continue
		}
		id, err := d.startOf(ctx, c.Name)
		if err := notes.take(err); err != nil {
			return nil, err
		}
		if err == nil && id != 0 {
			out[id] = append(out[id], security.Sanitize(c.Name))
		}
	}
	return out, nil
}

func (d *deps) checkThreats(ctx context.Context, in threatsIn) (threatsOut, error) {
	out := threatsOut{Systems: []threatRow{}, Basis: []basisOut{}, Levels: map[string]int{}, DataAsOf: rfc3339(d.now())}
	doing, err := doingWhat(in.Activity)
	if err != nil {
		return out, err
	}
	sortBy := cmp.Or(strings.ToLower(strings.TrimSpace(in.SortBy)), "danger")
	if !slices.Contains([]string{"danger", "calm", "jumps"}, sortBy) {
		return out, userError("sort_by must be danger, calm or jumps")
	}
	var ids []int64
	var jumps map[int64]int
	var here map[int64][]string
	switch {
	case strings.TrimSpace(in.Systems) != "" && strings.TrimSpace(in.Around) != "":
		return out, userError("give either systems or around")
	case strings.TrimSpace(in.Systems) != "":
		if ids, err = d.systemList(ctx, in.Systems); err != nil {
			return out, err
		}
	case strings.TrimSpace(in.Around) != "":
		n := 3
		if in.Jumps != nil {
			n = *in.Jumps
		}
		if n < 0 || n > mostJumps {
			return out, userErrorf("jumps must be from 0 to %d", mostJumps)
		}
		near, err := d.nearby(ctx, in.Around, n, false)
		if err != nil {
			return out, err
		}
		jumps = near.jumps
		for _, y := range near.sorted() {
			ids = append(ids, y.ID)
		}
		if len(ids) > mostThreats {
			out.Notes.add("only the nearest %d of %d systems were looked at", mostThreats, len(ids))
			ids = ids[:mostThreats]
		}
	default:
		chars, err := d.resolve(ctx, in.Characters)
		if err != nil {
			return out, err
		}
		if here, err = d.whereabouts(ctx, chars, &out.Notes); err != nil {
			return out, err
		}
		if ids = slices.Sorted(maps.Keys(here)); len(ids) == 0 {
			out.Notes.add("give systems or around: where my characters are is not known")
			return out, nil
		}
	}
	systems, err := d.ref.Systems(ctx, ids)
	if err != nil {
		return out, err
	}
	s := d.lookAt(ctx, ids, out.Notes.add)
	out.Basis = s.basis
	if s.counted {
		out.KillsAt = rfc3339(s.kills.Modified)
	}
	out.Checked, out.Hours = len(ids), s.hours(ids, d.now())
	for _, id := range ids {
		y, ok := systems[id]
		if !ok {
			y = store.RefSystem{ID: id, Name: fmt.Sprintf("system %d", id)}
		}
		y.Name = security.Sanitize(y.Name)
		r := threatRow{riskOut: s.assess(y, doing, d.now()), Characters: here[id]}
		if n, ok := jumps[id]; ok {
			r.Jumps = &n
		}
		if s.counted && !isWormhole(id) {
			n := s.kills.Systems[id].NPCs
			r.NPCs = &n
		}
		if s.jumps.Systems != nil && !isWormhole(id) {
			n := s.jumps.Systems[id]
			r.Traffic = &n
		}
		if t, ok := s.threats[id]; ok && in.Details && t.Known {
			r.Details = detailOf(t, s.hours([]int64{id}, d.now()))
		}
		out.Levels[r.Level]++
		out.Systems = append(out.Systems, r)
	}
	slices.SortStableFunc(out.Systems, func(a, b threatRow) int {
		unknown := func(r threatRow) int { return map[bool]int{true: 1}[r.Level == riskUnknown] }
		switch sortBy {
		case "calm":
			return cmp.Or(cmp.Compare(unknown(a), unknown(b)), cmp.Compare(a.Score, b.Score))
		case "jumps":
			return cmp.Compare(jumps[a.SystemID], jumps[b.SystemID])
		}
		return cmp.Compare(b.Score, a.Score)
	})
	out.Systems, out.Omitted = capped(out.Systems, within(in.Limit, 20, 100))
	out.Notes.add("%s", notSafe)
	out.Notes.add("%s", howScored)
	return out, nil
}

func detailOf(t intel.Threat, hours *hoursOut) *threatDetail {
	c, g := t.Categories, t.GangSizes
	d := &threatDetail{Pods: t.Kills.Week.Pods, Recent: []threatKill{}, HoursOfDay: hours,
		Kinds: map[string]int{"hunter": c.Hunter, "pve_victim": c.PvEVictim, "fleet": c.Fleet, "gank": c.Gank, "structure": c.Structure, "other": c.Other + c.Unclassified},
		Gangs: map[string]int{"solo": g.Solo, "small": g.Small, "medium": g.Medium, "large": g.Large}}
	for _, m := range []map[string]int{d.Kinds, d.Gangs} {
		maps.DeleteFunc(m, func(_ string, n int) bool { return n == 0 })
	}
	d.LastKill = timeText(t.LastKillAt)
	for _, a := range t.TopAttackerShips {
		d.Attackers = append(d.Attackers, fmt.Sprintf("%s (%d kills)", security.Sanitize(a.Name), a.Count))
	}
	for _, k := range t.RecentKills {
		d.Recent = append(d.Recent, threatKill{cmp.Or(security.Sanitize(k.ShipName), "unknown ship"), rfc3339(k.At), k.Attackers, security.Sanitize(k.Category), fmt.Sprintf("https://zkillboard.com/kill/%d/", k.ID)})
	}
	return d
}

type compareRoutesIn struct {
	From      string `json:"from,omitempty" jsonschema:"solar system to start in; may be left out to start where the character is now"`
	To        string `json:"to" jsonschema:"solar system to go to"`
	Character string `json:"character,omitempty" jsonschema:"whose place to start from when from is left out"`
	Activity  string `json:"activity,omitempty" jsonschema:"travel (the default), hauling, mining or combat; hauling counts ganks and lost haulers more"`
	Tolerance string `json:"risk_tolerance,omitempty" jsonschema:"low, medium (the default) or high: how much of a detour less risk is worth"`
	Detour    *int   `json:"max_extra_jumps,omitempty" jsonschema:"how many jumps longer than the shortest the least risky route may be, default 6, at most 30"`
	Avoid     string `json:"avoid,omitempty" jsonschema:"solar systems not to pass through, separated by commas"`
	Wormholes bool   `json:"use_wormholes,omitempty" jsonschema:"also ways through wormholes reported from Thera and Turnur"`
	ShipSize  string `json:"ship_size,omitempty" jsonschema:"for wormholes: small (frigates and destroyers), medium (up to battlecruisers), large (battleships and industrials), xlarge (freighters) or capital"`
}

type holeUsed struct {
	Way       string  `json:"way"`
	Signature string  `json:"signature" jsonschema:"to look for in the system it is entered from"`
	Type      string  `json:"type"`
	Size      string  `json:"biggest_ship"`
	HoursLeft float64 `json:"hours_left_estimated"`
	Seen      string  `json:"last_checked"`
}

type wayOut struct {
	Kinds     []string   `json:"kind" jsonschema:"shortest, high_security (keeps to 0.5 and above where it can) and lowest_risk; more than one when they are the same"`
	Jumps     int        `json:"jumps"`
	HighSec   int        `json:"high_sec_systems"`
	LowSec    int        `json:"low_sec_systems"`
	NullSec   int        `json:"null_sec_and_wormhole_systems"`
	Exposure  float64    `json:"risk_of_all_systems" jsonschema:"the scores of all systems added up, without the start; for comparing these routes only"`
	Worst     []string   `json:"most_dangerous" jsonschema:"systems of elevated or high risk, the worst first"`
	Unknown   int        `json:"systems_unknown" jsonschema:"about whose kills too little is known"`
	Route     []string   `json:"route" jsonschema:"every system from start to end; risk_by_system has their danger"`
	Wormholes []holeUsed `json:"wormholes,omitempty"`
	links     []link
}

type compareRoutesOut struct {
	From     string             `json:"from"`
	To       string             `json:"to"`
	Routes   []wayOut           `json:"routes"`
	Compared string             `json:"comparison" jsonschema:"the least risky against the shortest, and the high security one where that has fewer systems below 0.5"`
	Risks    map[string]riskOut `json:"risk_by_system" jsonschema:"of the systems on these routes"`
	Basis    []basisOut         `json:"intelligence" jsonschema:"who told about kills, for all systems looked at around the way, and how fresh that is; name it in the answer"`
	Hours    *hoursOut          `json:"hours_of_day,omitempty" jsonschema:"when ships are lost on the least risky route, over 7 days; absent when there are too few kills to tell"`
	Notes    charNotes          `json:"notes"`
	DataAsOf string             `json:"data_as_of"`
}

// perRisk is how many jumps a system of score 100 counts for on top.
var perRisk = map[string]float64{"low": 16, "medium": 7, "high": 2}

func (d *deps) compareRoutes(ctx context.Context, in compareRoutesIn) (compareRoutesOut, error) {
	out := compareRoutesOut{Routes: []wayOut{}, Risks: map[string]riskOut{}, DataAsOf: rfc3339(d.now())}
	if err := d.needRef(ctx); err != nil {
		return out, err
	}
	doing, err := doingWhat(in.Activity)
	if err != nil {
		return out, err
	}
	per, ok := perRisk[cmp.Or(strings.ToLower(strings.TrimSpace(in.Tolerance)), "medium")]
	if !ok {
		return out, userError("risk_tolerance must be low, medium or high")
	}
	size, err := shipSize(in.ShipSize)
	if err != nil {
		return out, err
	}
	detour := defaultDetour
	if in.Detour != nil {
		detour = *in.Detour
	}
	if detour < 0 || detour > mostDetour {
		return out, userErrorf("max_extra_jumps must be from 0 to %d", mostDetour)
	}
	if strings.TrimSpace(in.To) == "" {
		return out, userError("to is empty; give the solar system to go to")
	}
	goal, err := d.systemPlace(ctx, in.To)
	if err != nil {
		return out, err
	}
	var start int64
	if strings.TrimSpace(in.From) != "" {
		p, err := d.systemPlace(ctx, in.From)
		if err != nil {
			return out, err
		}
		start = p.system
	} else if start, err = d.startOf(ctx, in.Character); err != nil {
		return out, err
	}
	if start == goal.system {
		return out, userError("from and to are the same solar system")
	}
	avoid, err := d.systemList(ctx, in.Avoid)
	if err != nil {
		return out, err
	}
	gates, err := d.ref.Gates(ctx)
	if err != nil {
		return out, err
	}
	links := func(id int64) (l []link) {
		for _, to := range gates[id] {
			l = append(l, link{to: to})
		}
		return l
	}
	if in.Wormholes {
		more, err := d.holeLinks(ctx, size, &out.Notes)
		if err != nil {
			return out, err
		}
		plain := links
		links = func(id int64) []link { return append(plain(id), more[id]...) }
		if size == "" {
			out.Notes.add("ship_size was not given, so a wormhole on the way may be too small for the ship")
		}
		out.Notes.add("%s", wormholeCaution)
	}
	mayPass := func(id int64) bool { return id == goal.system || !slices.Contains(avoid, id) }
	one := func(id int64) float64 {
		if !mayPass(id) {
			return -1
		}
		return 1
	}
	shortest, ok := way(start, goal.system, links, one)
	if !ok {
		return out, userError("there is no way between these systems through stargates (or the wormholes asked for)")
	}

	// Every system that a route of the allowed length could pass.
	there, back := reach(start, links, mayPass), reach(goal.system, links, mayPass)
	looked := map[int64]bool{}
	for ; ; detour-- {
		clear(looked)
		for id, n := range there {
			if m, ok := back[id]; ok && n+m <= len(shortest)+detour {
				looked[id] = true
			}
		}
		if len(looked) <= mostRouteLooks || detour == 0 {
			break
		}
	}
	all, err := d.ref.Systems(ctx, slices.Collect(maps.Keys(there)))
	if err != nil {
		return out, err
	}
	keepHigh, _ := way(start, goal.system, links, func(id int64) float64 {
		if one(id) < 0 {
			return -1
		}
		if isWormhole(id) || shownSecurity(all[id].Security) < highSec {
			return unsafeCost
		}
		return 1
	})
	looked[start] = true
	for _, l := range slices.Concat(shortest, keepHigh) {
		looked[l.to] = true
	}
	ids := sortedIDs(looked)
	if len(ids) > 2*mostThreats { // a very long way: what matters most first
		out.Notes.add("the way is too long to look at the kills of all systems around it")
		ids = ids[:0]
		for _, l := range slices.Concat(shortest, keepHigh) {
			ids = append(ids, l.to)
		}
	}
	s := d.lookAt(ctx, ids, out.Notes.add)
	out.Basis = s.basis
	risks := map[int64]riskOut{}
	for id := range looked {
		y, ok := all[id]
		if !ok {
			y = store.RefSystem{ID: id, Name: fmt.Sprintf("system %d", id)}
		}
		y.Name = security.Sanitize(y.Name)
		risks[id] = s.assess(y, doing, d.now())
	}
	calm, ok := wayWithin(start, goal.system, len(shortest)+detour, links, func(id int64) float64 {
		if !looked[id] || one(id) < 0 {
			return -1
		}
		return risks[id].weight(per)
	})
	if !ok {
		calm = shortest
	}

	name := func(id int64) string { return risks[id].System }
	for _, r := range []struct {
		kind  string
		links []link
	}{{"shortest", shortest}, {"high_security", keepHigh}, {"lowest_risk", calm}} {
		if i := slices.IndexFunc(out.Routes, func(w wayOut) bool { return slices.Equal(w.links, r.links) }); i >= 0 {
			out.Routes[i].Kinds = append(out.Routes[i].Kinds, r.kind)
			continue
		}
		out.Routes = append(out.Routes, d.wayOf(r.kind, start, r.links, risks, name))
	}
	for _, w := range out.Routes {
		out.Risks[name(start)] = risks[start]
		for _, l := range w.links {
			out.Risks[name(l.to)] = risks[l.to]
		}
	}
	out.From, out.To = name(start), name(goal.system)
	quick, least := out.Routes[0], out.Routes[slices.IndexFunc(out.Routes, func(w wayOut) bool { return slices.Contains(w.Kinds, "lowest_risk") })]
	switch extra := least.Jumps - quick.Jumps; {
	case slices.Contains(quick.Kinds, "lowest_risk"):
		out.Compared = "no other route is worth its extra jumps when they are weighed against the risk at this risk_tolerance"
	case least.Exposure >= quick.Exposure: // an unknown system weighs more than its score
		out.Compared = fmt.Sprintf("the lowest_risk route has %d more jumps and %d systems about which too little is known instead of %d; what is known of its risk adds up to %g instead of %g", extra, least.Unknown, quick.Unknown, least.Exposure, quick.Exposure)
	default:
		out.Compared = fmt.Sprintf("%d more jumps lower the added-up risk from %g to %g (%.0f%% less)", extra, quick.Exposure, least.Exposure, 100*(1-least.Exposure/quick.Exposure))
	}
	// A longer way through high security may be too long to win at this tolerance.
	if i := slices.IndexFunc(out.Routes, func(w wayOut) bool { return slices.Contains(w.Kinds, "high_security") }); least.LowSec+least.NullSec > out.Routes[i].LowSec+out.Routes[i].NullSec {
		high := out.Routes[i]
		out.Compared += fmt.Sprintf("; the high_security route has %d systems below 0.5 instead of %d, for %d more jumps than the shortest", high.LowSec+high.NullSec, least.LowSec+least.NullSec, high.Jumps-quick.Jumps)
	}
	var on []int64
	for _, l := range least.links {
		on = append(on, l.to)
	}
	out.Hours = s.hours(on, d.now())
	out.Notes.add("%s", notSafe)
	out.Notes.add("%s", howScored)
	return out, nil
}

func (d *deps) wayOf(kind string, start int64, links []link, risks map[int64]riskOut, name func(int64) string) wayOut {
	w := wayOut{Kinds: []string{kind}, Jumps: len(links), Route: []string{name(start)}, Worst: []string{}, links: links}
	count := func(id int64) {
		switch sec := risks[id].Security; {
		case sec == nil || *sec <= 0:
			w.NullSec++
		case *sec >= highSec:
			w.HighSec++
		default:
			w.LowSec++
		}
	}
	count(start)
	at := start
	var bad []riskOut
	for _, l := range links {
		r := risks[l.to]
		count(l.to)
		w.Route = append(w.Route, name(l.to))
		w.Exposure += r.Score
		switch r.Level {
		case riskUnknown:
			w.Unknown++
		case riskElevated, riskHigh:
			bad = append(bad, r)
		}
		if h := l.hole; h != nil {
			sig := h.SystemSig
			if at == h.HubID {
				sig = h.HubSig
			}
			w.Wormholes = append(w.Wormholes, holeUsed{Way: name(at) + " to " + name(l.to), Signature: security.Sanitize(sig), Type: security.Sanitize(h.Type),
				Size: security.Sanitize(h.Size), HoursLeft: hoursLeft(*h, d.now()), Seen: rfc3339(h.Checked)})
		}
		at = l.to
	}
	slices.SortStableFunc(bad, func(a, b riskOut) int { return cmp.Compare(b.Score, a.Score) })
	for _, r := range bad[:min(len(bad), 8)] {
		w.Worst = append(w.Worst, fmt.Sprintf("%s (%s, %g)", r.System, r.Level, r.Score))
	}
	return w
}

func hoursLeft(h intel.Hole, now time.Time) float64 {
	return math.Round(h.Expires.Sub(now).Hours()*10) / 10
}

// reach counts the jumps from one system to all others.
func reach(from int64, links func(int64) []link, through func(int64) bool) map[int64]int {
	out := map[int64]int{from: 0}
	for next := []int64{from}; len(next) > 0; {
		var after []int64
		for _, id := range next {
			if id == zarzakh && id != from {
				continue
			}
			for _, l := range links(id) {
				if _, ok := out[l.to]; !ok && through(l.to) {
					out[l.to] = out[id] + 1
					after = append(after, l.to)
				}
			}
		}
		next = after
	}
	return out
}

// holeLinks are the reported wormholes a ship of this size fits through, in
// both directions. Those about to close are left out.
func (d *deps) holeLinks(ctx context.Context, size string, notes *charNotes) (map[int64][]link, error) {
	out := map[int64][]link{}
	h, err := d.holes(ctx)
	if err != nil {
		return out, notes.take(err)
	}
	for _, x := range h.List {
		if !goesThrough(x.Size, size) || x.Expires.Sub(d.now()) < time.Hour {
			continue
		}
		out[x.HubID] = append(out[x.HubID], link{x.SystemID, &x})
		out[x.SystemID] = append(out[x.SystemID], link{x.HubID, &x})
	}
	return out, nil
}

func (d *deps) holes(ctx context.Context) (intel.Holes, error) {
	if d.intel == nil {
		return intel.Holes{}, userError("wormhole reports are switched off on this server")
	}
	ctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	h, err := d.intel.Holes(ctx)
	if errors.Is(err, intel.ErrOff) {
		return h, userError("wormhole reports are switched off on this server")
	}
	if err != nil {
		return h, userError("EVE-Scout did not answer, so the wormholes are not known right now; try again in a minute")
	}
	return h, nil
}

type wormholesIn struct {
	Near     string `json:"near,omitempty" jsonschema:"solar system to measure the distance from through stargates; the nearest come first"`
	Jumps    int    `json:"jumps,omitempty" jsonschema:"only those within so many jumps of near"`
	Hub      string `json:"hub,omitempty" jsonschema:"only those of Thera or of Turnur; default both"`
	ShipSize string `json:"ship_size,omitempty" jsonschema:"only those a ship of this size fits through: small (frigates and destroyers), medium (up to battlecruisers), large (battleships and industrials), xlarge (freighters) or capital"`
	Filter   string `json:"filter,omitempty" jsonschema:"only systems, regions or classes (hs, ls, ns, c1 to c6) that contain this text"`
}

type wormholeRow struct {
	Hub       string  `json:"hub"`
	System    string  `json:"system"`
	Region    string  `json:"region"`
	Class     string  `json:"class" jsonschema:"hs, ls or ns for high, low and null security, c1 to c6 and others for wormhole space"`
	Jumps     *int    `json:"jumps,omitempty" jsonschema:"from near"`
	HubSig    string  `json:"signature_in_hub"`
	SystemSig string  `json:"signature_in_system"`
	Type      string  `json:"type"`
	Size      string  `json:"biggest_ship"`
	HoursLeft float64 `json:"hours_left_estimated"`
	Reported  string  `json:"reported"`
	Checked   string  `json:"last_checked"`
	Certainty string  `json:"certainty" jsonschema:"reported: both sides were scanned; partly_scanned; never confirmed to be open now"`
}

type wormholesOut struct {
	Wormholes []wormholeRow `json:"wormholes"`
	Omitted   int           `json:"omitted"`
	Source    string        `json:"source"`
	Notes     charNotes     `json:"notes"`
	DataAsOf  string        `json:"data_as_of"`
}

func (d *deps) findWormholes(ctx context.Context, in wormholesIn) (wormholesOut, error) {
	out := wormholesOut{Wormholes: []wormholeRow{}, Source: "EVE-Scout (Signal Cartel)", DataAsOf: never}
	size, err := shipSize(in.ShipSize)
	if err != nil {
		return out, err
	}
	var jumps map[int64]int
	if strings.TrimSpace(in.Near) != "" {
		p, err := d.systemPlace(ctx, in.Near)
		if err != nil {
			return out, err
		}
		gates, err := d.ref.Gates(ctx)
		if err != nil {
			return out, err
		}
		jumps = jumpsFrom(gates, p.system, 200, nil)
	} else if in.Jumps > 0 {
		return out, userError("jumps needs near: the system to count from")
	}
	h, err := d.holes(ctx)
	if err != nil {
		return out, err
	}
	out.DataAsOf = rfc3339(h.Read)
	for _, x := range h.List {
		n, near := jumps[x.SystemID]
		if !goesThrough(x.Size, size) || !contains(x.HubName, in.Hub) || in.Jumps > 0 && (!near || n > in.Jumps) ||
			!contains(x.System, in.Filter) && !contains(x.Region, in.Filter) && !strings.EqualFold(x.Class, strings.TrimSpace(in.Filter)) {
			continue
		}
		r := wormholeRow{Hub: security.Sanitize(x.HubName), System: security.Sanitize(x.System), Region: security.Sanitize(x.Region), Class: security.Sanitize(x.Class),
			HubSig: security.Sanitize(x.HubSig), SystemSig: security.Sanitize(x.SystemSig), Type: security.Sanitize(x.Type), Size: security.Sanitize(x.Size),
			HoursLeft: hoursLeft(x, d.now()), Reported: rfc3339(x.Reported), Checked: rfc3339(x.Checked), Certainty: "partly_scanned"}
		if x.Finished {
			r.Certainty = "reported"
		}
		if near {
			r.Jumps = &n
		}
		out.Wormholes = append(out.Wormholes, r)
	}
	slices.SortStableFunc(out.Wormholes, func(a, b wormholeRow) int {
		far := func(r wormholeRow) int {
			if r.Jumps == nil {
				return math.MaxInt
			}
			return *r.Jumps
		}
		return cmp.Or(cmp.Compare(far(a), far(b)), cmp.Compare(b.HoursLeft, a.HoursLeft), cmp.Compare(a.System, b.System))
	})
	out.Wormholes, out.Omitted = capped(out.Wormholes, shownWormholes)
	out.Notes.add("%s", wormholeCaution)
	out.Notes.add("only wormholes from Thera and Turnur are shared publicly; others are not known here")
	return out, nil
}

type sourceOut struct {
	Source       string   `json:"source"`
	State        string   `json:"state" jsonschema:"ok, failing, not_asked_yet or not_configured"`
	UsedFor      string   `json:"used_for"`
	LastOK       string   `json:"last_answer,omitempty"`
	LastFailure  string   `json:"last_failure,omitempty"`
	Problem      string   `json:"problem,omitempty"`
	PausedUntil  string   `json:"not_asked_until,omitempty"`
	Requests     int      `json:"requests"`
	Failures     int      `json:"failures"`
	CacheHits    int      `json:"answered_from_cache"`
	CacheRate    *float64 `json:"cache_hit_percent,omitempty"`
	LatencyMS    int64    `json:"last_latency_ms,omitempty"`
	Complete     *bool    `json:"kill_data_complete,omitempty" jsonschema:"no gaps in the 7 days"`
	Live         *bool    `json:"kill_data_live,omitempty"`
	CaughtUpAt   string   `json:"kill_data_caught_up_at,omitempty"`
	BehindMinute *float64 `json:"kill_data_minutes_behind,omitempty" jsonschema:"when it last answered; it is asked again for every question about newer kills"`
}

// serverOut is what runs here. It has no addresses, settings or names of users.
type serverOut struct {
	Version   string              `json:"version"`
	Commit    string              `json:"commit,omitempty"`
	BuiltAt   string              `json:"built_at,omitempty"`
	StartedAt string              `json:"started_at"`
	Offered   int                 `json:"tools_offered"`
	Tools     []string            `json:"tools" jsonschema:"all that are offered to me; a client that has fewer keeps an old list"`
	Off       map[string][]string `json:"tools_of_options_that_are_off" jsonschema:"by option; I can switch it on for a character on the server's web panel"`
	RefBuild  string              `json:"eve_reference_data" jsonschema:"its build, or not loaded"`
	ShipData  string              `json:"ship_data_for_fits" jsonschema:"its build, or not loaded"`
	Hint      string              `json:"hint"`
}

type sourcesOut struct {
	Server   serverOut   `json:"server"`
	Sources  []sourceOut `json:"sources"`
	Notes    []string    `json:"notes"`
	DataAsOf string      `json:"data_as_of"`
}

var usedFor = map[string]string{
	intel.ThreatServer: "kills of the last 7 days by system, for check_threats, compare_routes and plan_route",
	intel.ESIActivity:  "EVE's own count of the last hour's kills and jumps; stands in when the threat server is missing",
	intel.EVEScout:     "wormholes from Thera and Turnur, for find_wormholes and compare_routes",
}

func (d *deps) thisServer(ctx context.Context) (serverOut, error) {
	out := serverOut{Version: config.Version, Commit: config.Commit, BuiltAt: config.BuiltAt, StartedAt: rfc3339(started), Tools: []string{}, Off: map[string][]string{}, ShipData: "not loaded", Hint: offerHint}
	if o := offerOf(ctx); o != nil {
		out.Offered, out.Tools, out.Off = o.Tools, o.names, o.off
	}
	build, err := d.ref.RefBuild(ctx)
	out.RefBuild = cmp.Or(security.Sanitize(build), "not loaded")
	if d.fits != nil && d.fits.Build() != 0 {
		out.ShipData = fmt.Sprint(d.fits.Build())
	}
	return out, err
}

// healthState is how a source does, in a word.
func healthState(h intel.Health) string {
	switch {
	case !h.Configured:
		return "not_configured"
	case h.Requests == 0:
		return "not_asked_yet"
	case h.Problem != "":
		return "failing"
	}
	return "ok"
}

func (d *deps) checkSources(ctx context.Context, _ noIn) (sourcesOut, error) {
	out := sourcesOut{Sources: []sourceOut{}, Notes: []string{"numbers are since this server started, for all its users together"}, DataAsOf: rfc3339(d.now())}
	var err error
	if out.Server, err = d.thisServer(ctx); err != nil {
		return out, err
	}
	if d.intel == nil {
		return out, nil
	}
	for _, h := range d.intel.Health() {
		s := sourceOut{Source: h.Source, UsedFor: usedFor[h.Source], LastOK: optionalTime(h.LastOK), LastFailure: optionalTime(h.LastFailure), Problem: h.Problem,
			PausedUntil: optionalTime(h.PausedUntil), Requests: h.Requests, Failures: h.Failures, CacheHits: h.CacheHits, LatencyMS: h.Latency.Milliseconds()}
		s.State = healthState(h)
		if n := h.Requests + h.CacheHits; n > 0 {
			s.CacheRate = percent(float64(h.CacheHits) / float64(n))
		}
		if c := h.Coverage; c != nil {
			s.Complete, s.Live, s.CaughtUpAt = &c.Complete, &c.Live, timeText(c.CaughtUpAt)
			if c.CaughtUpAt != nil {
				// When it last answered: its age since says nothing about the server.
				m := math.Round(h.LastOK.Sub(*c.CaughtUpAt).Minutes()*10) / 10
				s.BehindMinute = &m
			}
		}
		out.Sources = append(out.Sources, s)
	}
	return out, nil
}
