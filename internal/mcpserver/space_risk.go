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

	"github.com/Coop25/eve-mcp/internal/intel"
	"github.com/Coop25/eve-mcp/internal/store"
)

// What somebody does in a system decides which kills matter to them.
const (
	travelling = "travel"
	hauling    = "hauling"
	mining     = "mining"
	fighting   = "combat"
)

// Risk levels. Unknown is one of its own: it is never shown as low.
const (
	riskUnknown  = "unknown"
	riskLower    = "lower"
	riskElevated = "elevated"
	riskHigh     = "high"
)

const (
	elevatedFrom = 35
	highFrom     = 60
	// threatWait bounds the questions about space in one call.
	threatWait = 20 * time.Second
	// enoughKills is how many kills in 7 days show a pattern over the day.
	enoughKills = 10
	// busyJumps in an hour make a system a busy one. There, less than one ship
	// lost per 100 jumps is no sign of a camp.
	busyJumps = 500
	noHistory = "no kill history: no EVE Threat Server is configured, so only EVE's own count of the last hour is known. The server's admin can set THREAT_SERVER_URL and THREAT_SERVER_TOKEN"
	notSafe   = "Only published kills count, and some come late: no system is ever safe, and an unknown one is not a quiet one."
	howScored = "The score (0 to 100) is this server's own weighting, not EVE's: security status, ships lost in the last hour (against the traffic in busy systems), day and week, kinds of kill that matter for the activity, and signs of a camp."
)

func isWormhole(system int64) bool { return system >= 31_000_000 && system < 32_000_000 }

// seen is all that is known about what goes on in some systems.
type seen struct {
	threats map[int64]intel.Threat
	kills   intel.Kills
	jumps   intel.Jumps
	counted bool // kills are EVE's count
	basis   []basisOut
}

// basisOut is who told about kills, and until when.
type basisOut struct {
	Provider string `json:"provider" jsonschema:"eve_threat_server, or esi_activity: EVE's own count"`
	State    string `json:"state" jsonschema:"ok; gaps when kills may be missing; failing; not_configured"`
	Covers   string `json:"covers"`
	Asked    int    `json:"systems_asked"`
	Answered int    `json:"systems_answered"`
	Until    string `json:"data_until,omitempty" jsonschema:"every system asked about that has an answer is covered until then, some until later; absent when that is not known of all"`
}

// basisOf tells what the kills in s are from. problem is of the threat server.
func (s seen) basisOf(systems []int64, problem error) []basisOut {
	t := basisOut{Provider: intel.ThreatServer, State: "ok", Covers: "ships lost in the last hour, 24 hours and 7 days", Asked: len(systems)}
	var until *time.Time
	unsure := false // until when one of them is covered
	for _, id := range systems {
		x, ok := s.threats[id]
		if !ok || !x.Known {
			continue
		}
		t.Answered++
		if !x.Complete || !x.Live {
			t.State = "gaps"
		}
		if x.CaughtUpAt == nil {
			unsure = true
		} else if until == nil || x.CaughtUpAt.Before(*until) {
			until = x.CaughtUpAt
		}
	}
	if unsure {
		until = nil
	}
	t.Until = timeText(until)
	switch {
	case errors.Is(problem, intel.ErrOff):
		t.State = "not_configured"
	case problem != nil:
		t.State = "failing"
	case t.Answered < t.Asked && t.State == "ok":
		t.State = "gaps"
	}
	e := basisOut{Provider: intel.ESIActivity, State: "failing", Covers: "ships lost in the last hour; not in wormhole space", Asked: len(systems)}
	if s.counted {
		e.State, e.Until = "ok", rfc3339(s.kills.Modified)
		if s.kills.Old {
			e.State = "gaps"
		}
		for _, id := range systems {
			if !isWormhole(id) {
				e.Answered++
			}
		}
	}
	return []basisOut{t, e}
}

// lookAt asks all sources about systems. What does not answer is a note.
func (d *deps) lookAt(ctx context.Context, systems []int64, note func(string, ...any)) (s seen) {
	if d.intel == nil {
		note("%s", noHistory)
		s.basis = s.basisOf(systems, intel.ErrOff)
		return s
	}
	ctx, cancel := context.WithTimeout(ctx, threatWait)
	defer cancel()
	var err error
	if s.kills, err = d.intel.Kills(ctx); err == nil {
		s.counted = true
	} else {
		note("EVE's count of the last hour's kills is not available right now")
	}
	s.jumps, _ = d.intel.Jumps(ctx) // says little by itself
	s.threats, err = d.intel.Threats(ctx, systems)
	switch {
	case errors.Is(err, intel.ErrOff):
		note("%s", noHistory)
	case err != nil:
		note("the EVE Threat Server did not answer for every system (%s), so their history is unknown", err)
	}
	for _, t := range s.threats {
		if !t.Complete || !t.Live {
			note("the EVE Threat Server has gaps or is behind right now: kill numbers are at least so many, and systems without kills are unknown")
			break
		}
	}
	s.basis = s.basisOf(systems, err)
	return s
}

type riskOut struct {
	System     string   `json:"system"`
	SystemID   int64    `json:"system_id"`
	Security   *float64 `json:"security,omitempty"`
	Level      string   `json:"risk" jsonschema:"lower, elevated, high, or unknown when there is too little data to say; unknown is not safe"`
	Score      float64  `json:"score" jsonschema:"0 to 100, for comparing systems; of an unknown one only a guess from its security status"`
	Confidence string   `json:"confidence" jsonschema:"good: 7 days of kills without gaps; partial: some may be missing, or only EVE's count of the last hour; none"`
	Why        []string `json:"why"`
	Hour       *int     `json:"ships_lost_1h,omitempty"`
	Day        *int     `json:"ships_lost_24h,omitempty"`
	Week       *int     `json:"ships_lost_7d,omitempty"`
}

// assess rates a system. sec is as the game shows it, nil when not known.
func (s seen) assess(y store.RefSystem, doing string, now time.Time) riskOut {
	out := riskOut{SystemID: y.ID, System: y.Name, Why: []string{}}
	why := func(format string, args ...any) { out.Why = append(out.Why, fmt.Sprintf(format, args...)) }
	switch sec := shownSecurity(y.Security); {
	case isWormhole(y.ID):
		out.Score = 35
		why("wormhole space")
	default:
		out.Security = &sec
		switch {
		case sec >= highSec:
			out.Score = 5
		case sec > 0:
			out.Score = 25
			why("low security")
		default:
			out.Score = 35
			why("null security")
		}
	}

	t, state := s.threats[y.ID], s.threats[y.ID].State()
	hour, known := 0, false
	if s.counted && !isWormhole(y.ID) {
		hour, known = s.kills.Systems[y.ID].Ships, true
	}
	if state != intel.Unknown {
		hour, known = max(hour, t.Kills.Hour.Ships), true
		out.Day, out.Week = &t.Kills.Day.Ships, &t.Kills.Week.Ships
	}
	if known {
		out.Hour = &hour
	}
	// Where thousands pass, many losses say less about one of them.
	jumps := s.jumps.Systems[y.ID]
	busy := jumps >= busyJumps && 100*hour < jumps
	if hour > 0 {
		most := 40.0
		if busy {
			most = 30
		}
		out.Score += min(most, 12*float64(hour))
		why("%d ships lost in the last hour", hour)
		if busy {
			why("few for its traffic: about %d jumps into it in an hour", jumps)
		}
	}
	if state != intel.Unknown {
		out.Score += min(15, 1.5*float64(t.Kills.Day.Ships)) + min(15, float64(t.Kills.Week.Ships)/7)
		if t.Kills.Day.Ships > hour {
			why("%d ships lost in the last 24 hours", t.Kills.Day.Ships)
		}
		c := t.Categories
		matters, most, what := c.Gank+c.Hunter, 10.0, "suicide ganks or kills by hunters"
		switch doing {
		case hauling, mining:
			matters, most, what = 2*(c.Gank+c.PvEVictim), 20, "suicide ganks or losses of haulers and mining ships"
		case fighting:
			matters, what = c.Fleet+c.Hunter, "fleet fights or kills by hunters"
		}
		if matters > 0 {
			out.Score += min(most, float64(matters))
			n := matters
			if most == 20 {
				n /= 2
			}
			why("%d %s in 7 days", n, what)
		}
		if t.Kills.Day.Ships >= 5 && float64(t.Kills.Day.Ships) > 3*float64(t.Kills.Week.Ships)/7 {
			why("unusually busy: more than three times its daily average")
		}
	}
	if camp := possibleCamp(t, hour, busy, now); camp != "" {
		out.Score += 20
		why("%s", camp)
	}

	switch {
	case (state == intel.Active || state == intel.Quiet):
		out.Confidence = "good"
	case known:
		out.Confidence = "partial"
	default:
		out.Confidence = "none"
	}
	out.Score = math.Round(min(out.Score, 100))
	switch {
	case state == intel.Unknown && hour == 0:
		out.Level = riskUnknown
		if known {
			why("no ships lost in the last hour by EVE's count; what was before is not known")
		} else {
			why("nothing is known about kills here")
		}
	case out.Score >= highFrom:
		out.Level = riskHigh
	case out.Score >= elevatedFrom:
		out.Level = riskElevated
	case state != intel.Active && state != intel.Quiet: // more may be missing
		out.Level = riskUnknown
		why("too little is known about its kills to call the risk lower")
	default:
		out.Level = riskLower
	}
	if state == intel.Quiet && hour == 0 {
		why("no kills reported in 7 days")
	}
	return out
}

// possibleCamp says what looks like people waiting for others. A killmail does
// not tell whether it was at a gate, so it is never more than possible.
func possibleCamp(t intel.Threat, hour int, busy bool, now time.Time) string {
	by := map[int64]int{}
	for _, k := range t.RecentKills {
		if k.Attackers >= 2 && k.AttackerCorp != 0 && now.Sub(k.At) <= time.Hour {
			by[k.AttackerCorp]++
		}
	}
	for _, n := range by {
		if n >= 2 {
			return "possible gate camp: the same corporation made several kills within the hour"
		}
	}
	if hour >= 4 && !busy {
		return "possible gate camp or fight: several ships lost within the hour"
	}
	return ""
}

// weight is what a system adds to the length of a way through it.
func (r riskOut) weight(perRisk float64) float64 {
	score := r.Score
	if r.Level == riskUnknown {
		score += 10
	}
	return 1 + perRisk*score/100
}

// hoursOut is when in the day kills happen.
type hoursOut struct {
	Quietest []string `json:"quietest_utc" jsonschema:"the 3 hours in a row with the fewest kills"`
	Busiest  []string `json:"busiest_utc" jsonschema:"the 3 hours in a row with the most"`
	QuietN   int      `json:"kills_in_quietest"`
	BusyN    int      `json:"kills_in_busiest"`
	Now      int      `json:"kills_in_this_hour_of_day"`
	Kills    int      `json:"kills_in_all" jsonschema:"of the 7 days it is based on"`
}

// hours adds up when kills happened in these systems. It is nil when that is
// too little to show a pattern.
func (s seen) hours(systems []int64, now time.Time) *hoursOut {
	var sum [24]int
	all := 0
	for _, id := range systems {
		for h, n := range s.threats[id].ByHour {
			sum[h] += n
			all += n
		}
	}
	if all < enoughKills {
		return nil
	}
	window := func(h int) int { return sum[h] + sum[(h+1)%24] + sum[(h+2)%24] }
	quiet, busy := 0, 0
	for h := range 24 {
		if window(h) < window(quiet) {
			quiet = h
		}
		if window(h) > window(busy) {
			busy = h
		}
	}
	span := func(h int) []string {
		return []string{fmt.Sprintf("%02d:00", h), fmt.Sprintf("%02d:00", (h+3)%24)}
	}
	return &hoursOut{span(quiet), span(busy), window(quiet), window(busy), sum[now.UTC().Hour()], all}
}

func doingWhat(text string) (string, error) {
	doing := cmp.Or(strings.ToLower(strings.TrimSpace(text)), travelling)
	if !slices.Contains([]string{travelling, hauling, mining, fighting}, doing) {
		return "", userError("activity must be travel, hauling, mining or combat")
	}
	return doing, nil
}

// link is a way from one system to another; hole is nil for a stargate.
type link struct {
	to   int64
	hole *intel.Hole
}

// way finds the cheapest path. cost is of entering a system; a negative one
// can't be entered. It returns the links taken.
func way(from, to int64, links func(int64) []link, cost func(int64) float64) ([]link, bool) {
	type step struct {
		at   int64
		via  link
		cost float64
		done bool
	}
	best := map[int64]*step{from: {at: from}}
	open := []int64{from}
	for len(open) > 0 {
		i := 0
		for j := range open {
			if best[open[j]].cost < best[open[i]].cost {
				i = j
			}
		}
		id := open[i]
		open[i] = open[len(open)-1]
		open = open[:len(open)-1]
		s := best[id]
		if s.done {
			continue
		}
		s.done = true
		if id == to {
			var out []link
			for id != from {
				out = append(out, best[id].via)
				id = best[id].at
			}
			slices.Reverse(out)
			return out, true
		}
		if id == zarzakh && id != from {
			continue // its gates only lead back
		}
		for _, l := range links(id) {
			c := cost(l.to)
			if c < 0 {
				continue
			}
			if old := best[l.to]; old == nil || !old.done && s.cost+c < old.cost {
				best[l.to] = &step{at: id, via: l, cost: s.cost + c}
				open = append(open, l.to)
			}
		}
	}
	return nil, false
}

// wayWithin is way with at most so many jumps. The cheapest path to a system may
// be too long to go on from, so the best is kept for each number of jumps.
func wayWithin(from, to int64, most int, links func(int64) []link, cost func(int64) float64) ([]link, bool) {
	type step struct {
		from int64
		via  link
		cost float64
	}
	steps := []map[int64]step{{from: {}}}
	best := 0
	for n := 1; n <= most; n++ {
		next := map[int64]step{}
		for _, id := range slices.Sorted(maps.Keys(steps[n-1])) {
			if id == to || id == zarzakh && id != from {
				continue
			}
			for _, l := range links(id) {
				c := cost(l.to)
				if c < 0 {
					continue
				}
				c += steps[n-1][id].cost
				if old, ok := next[l.to]; !ok || c < old.cost {
					next[l.to] = step{id, l, c}
				}
			}
		}
		steps = append(steps, next)
		if s, ok := next[to]; ok && (best == 0 || s.cost < steps[best][to].cost) {
			best = n
		}
	}
	if best == 0 {
		return nil, false
	}
	out := make([]link, best)
	for n, id := best, to; n > 0; n-- {
		s := steps[n][id]
		out[n-1], id = s.via, s.from
	}
	return out, true
}

// shipSizes are the classes of what fits through a wormhole, as EVE-Scout has
// them.
var shipSizes = []string{"small", "medium", "large", "xlarge", "capital"}

func goesThrough(hole, ship string) bool {
	return ship == "" || slices.Index(shipSizes, hole) >= slices.Index(shipSizes, ship)
}

func shipSize(text string) (string, error) {
	size := strings.ToLower(strings.TrimSpace(text))
	if size != "" && !slices.Contains(shipSizes, size) {
		return "", userErrorf("ship_size must be one of %s", strings.Join(shipSizes, ", "))
	}
	return size, nil
}

func sortedIDs(m map[int64]bool) []int64 { return slices.Sorted(maps.Keys(m)) }
