package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	maxAvoid = 50
	highSec  = 0.5
)

type routeIn struct {
	From      string `json:"from,omitempty" jsonschema:"solar system to start in; may be left out to start where the character is now"`
	To        string `json:"to" jsonschema:"solar system to go to"`
	Prefer    string `json:"prefer,omitempty" jsonschema:"shorter (the default), safer (high security where possible) or less_secure"`
	Avoid     string `json:"avoid,omitempty" jsonschema:"solar systems not to pass through, separated by commas"`
	Character string `json:"character,omitempty" jsonschema:"whose place to start from when from is left out"`
}

type hopOut struct {
	System   string   `json:"system"`
	Security *float64 `json:"security,omitempty"`
}

type routeOut struct {
	From     string     `json:"from"`
	To       string     `json:"to"`
	Prefer   string     `json:"prefer"`
	Jumps    int        `json:"jumps"`
	HighSec  int        `json:"high_sec_systems" jsonschema:"0.5 and above"`
	LowSec   int        `json:"low_sec_systems" jsonschema:"0.1 to 0.4"`
	NullSec  int        `json:"null_sec_systems" jsonschema:"0.0 and below"`
	Route    []hopOut   `json:"route" jsonschema:"every system from start to end"`
	ChosenBy string     `json:"chosen_by" jsonschema:"what decided the way; never kills"`
	Danger   []string   `json:"dangerous_systems" jsonschema:"on this way, of elevated or high risk by recent kills, the worst first"`
	Unknown  int        `json:"systems_with_unknown_danger" jsonschema:"about whose kills too little is known; unknown is not safe"`
	Basis    []basisOut `json:"intelligence" jsonschema:"who told about kills, and how fresh that is; name it in the answer"`
	Notes    charNotes  `json:"notes,omitempty"`
	DataAsOf string     `json:"data_as_of"`
}

var preferences = map[string]string{"shorter": "Shorter", "safer": "Safer", "less_secure": "LessSecure"}

var chosenBy = map[string]string{"shorter": "number of jumps", "safer": "security status: high security where possible", "less_secure": "security status: low and null security where possible"}

func (d *deps) planRoute(ctx context.Context, in routeIn) (routeOut, error) {
	out := routeOut{Route: []hopOut{}, Danger: []string{}, Basis: []basisOut{}, DataAsOf: rfc3339(d.now())}
	out.Prefer = cmp.Or(strings.ToLower(strings.TrimSpace(in.Prefer)), "shorter")
	prefer, ok := preferences[out.Prefer]
	if !ok {
		return out, userError("prefer has to be shorter, safer or less_secure")
	}
	names := []string{strings.TrimSpace(in.To)}
	if names[0] == "" {
		return out, userError("to is empty; give the solar system to go to")
	}
	from := strings.TrimSpace(in.From)
	if from != "" {
		names = append(names, from)
	}
	fixed := len(names)
	for a := range strings.SplitSeq(in.Avoid, ",") {
		if a = strings.TrimSpace(a); a != "" {
			names = append(names, a)
		}
	}
	if len(names)-fixed > maxAvoid {
		return out, userErrorf("avoid at most %d systems", maxAvoid)
	}
	ids, err := d.systemIDs(ctx, names)
	if err != nil {
		return out, err
	}
	var start int64
	if from != "" {
		start = ids[1]
	} else if start, err = d.startOf(ctx, in.Character); err != nil {
		return out, err
	}

	body := map[string]any{"preference": prefer}
	if avoid := ids[fixed:]; len(avoid) > 0 {
		body["avoid_systems"] = avoid
	}
	var answer struct {
		Route []int64 `json:"route"`
	}
	rctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	_, err = d.esi.Public(rctx, http.MethodPost, fmt.Sprintf("/route/%d/%d", start, ids[0]), body, &answer)
	var se *esi.StatusError
	if errors.As(err, &se) && se.Status == http.StatusNotFound || err == nil && len(answer.Route) == 0 {
		return out, userError("there is no way through stargates between these systems")
	}
	if err != nil {
		return out, noAnswer(err)
	}
	place, err := d.livePlaces(ctx, answer.Route, nil)
	if err != nil {
		return out, err
	}
	for _, id := range answer.Route {
		p := place(id)
		out.Route = append(out.Route, hopOut{System: p.name, Security: p.security})
		switch {
		case p.security == nil:
			out.Notes.add("the security status of some systems is not known yet; try again in a few minutes")
		case *p.security >= highSec:
			out.HighSec++
		case *p.security > 0:
			out.LowSec++
		default:
			out.NullSec++
		}
	}
	out.From, out.To = out.Route[0].System, out.Route[len(out.Route)-1].System
	out.Jumps = len(answer.Route) - 1
	out.ChosenBy = chosenBy[out.Prefer]
	d.routeDanger(ctx, answer.Route, place, &out)
	return out, nil
}

// routeDanger tells about the kills on a way that was chosen without them.
func (d *deps) routeDanger(ctx context.Context, route []int64, place func(int64) livePlace, out *routeOut) {
	ids := route
	if len(ids) > mostThreats {
		ids = ids[:mostThreats]
		out.Notes.add("only the first %d systems were looked at for kills", mostThreats)
	}
	s := d.lookAt(ctx, ids, out.Notes.add)
	out.Basis, out.Unknown = s.basis, len(route)-len(ids)
	var bad []riskOut
	for _, id := range ids {
		p := place(id)
		if p.security == nil { // its security is not known, so nothing can be said
			out.Unknown++
			continue
		}
		switch r := s.assess(store.RefSystem{ID: id, Name: p.name, Security: *p.security}, travelling, d.now()); r.Level {
		case riskUnknown:
			out.Unknown++
		case riskElevated, riskHigh:
			bad = append(bad, r)
		}
	}
	slices.SortStableFunc(bad, func(a, b riskOut) int { return cmp.Compare(b.Score, a.Score) })
	for _, r := range bad {
		out.Danger = append(out.Danger, fmt.Sprintf("%s (%s, %g): %s", r.System, r.Level, r.Score, strings.Join(r.Why, "; ")))
	}
	out.Notes.add("this way was chosen by %s, not by kills; compare_routes finds the one with the least risk", out.ChosenBy)
	out.Notes.add("%s", notSafe)
}

// noAnswer hides why a public request failed. Its error has no IDs in it.
func noAnswer(err error) error {
	var paused *esi.PausedError
	if errors.As(err, &paused) {
		return userError("EVE is limiting requests; try again in a minute")
	}
	return userError("EVE did not answer; try again")
}

// systemIDs finds solar systems by their whole names. EVE is asked about those
// that the reference data does not have.
func (d *deps) systemIDs(ctx context.Context, names []string) ([]int64, error) {
	ids := map[string]int64{}
	var ask []string
	for _, n := range names {
		key := strings.ToLower(n)
		if _, ok := ids[key]; ok {
			continue
		}
		y, ok, err := d.ref.SystemByName(ctx, n)
		if err != nil {
			return nil, err
		}
		if ids[key] = y.ID; !ok {
			ask = append(ask, n)
		}
	}
	if len(ask) > 0 {
		var found struct {
			Systems []struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
			} `json:"systems"`
		}
		ctx, cancel := context.WithTimeout(ctx, refreshBudget)
		defer cancel()
		if _, err := d.esi.Public(ctx, http.MethodPost, "/universe/ids", ask, &found); err != nil {
			return nil, noAnswer(err)
		}
		for _, s := range found.Systems {
			ids[strings.ToLower(s.Name)] = s.ID
		}
	}
	out := make([]int64, len(names))
	for i, n := range names {
		if out[i] = ids[strings.ToLower(n)]; out[i] == 0 {
			return nil, userErrorf("there is no solar system called %q", security.Sanitize(n))
		}
	}
	return out, nil
}

// startOf is the system a character is in right now, if it has the location
// option on.
func (d *deps) startOf(ctx context.Context, character string) (int64, error) {
	c, err := d.resolveOne(ctx, character)
	if err != nil {
		return 0, err
	}
	if !perms.On(c, perms.Location) {
		return 0, userErrorf("give from: %s does not have the location option on, so where it is may not be asked", security.Sanitize(c.Name))
	}
	var at esidata.Location
	if err := d.askLive(ctx, c, locationScope, fmt.Sprintf("/characters/%d/location", c.ID), &at); err != nil {
		var ue userError
		if !errors.As(err, &ue) {
			err = userErrorf("EVE does not say where %s is; give from", security.Sanitize(c.Name))
		}
		return 0, err
	}
	return at.SystemID, nil
}
