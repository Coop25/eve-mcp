package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"golang.org/x/sync/errgroup"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
	"github.com/Coop25/eve-mcp/internal/tokens"
)

// Nothing in this file may store or log anything it learns (SEC-20). So it
// asks with Call and Public only, and never with EnsureFresh or Names.

const (
	locationScope   = "esi-location.read_location.v1"
	shipScope       = "esi-location.read_ship_type.v1"
	onlineScope     = "esi-location.read_online.v1"
	fleetScope      = "esi-fleets.read_fleet.v1"
	maxFleetMembers = 256
)

// askLive asks EVE for something that belongs to the location option.
func (d *deps) askLive(ctx context.Context, c store.Character, scope, path string, out any) error {
	if !perms.On(c, perms.Location) {
		return optionOff(c, perms.Location)
	}
	ctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	_, err := d.esi.Call(ctx, c.ID, syncer.Call{Option: perms.Location, Scope: scope, Path: path, Out: out})
	return liveError(c, err)
}

// liveError makes an answer of EVE to a live request something the caller may
// see. A 404 stays what it is.
func liveError(c store.Character, err error) error {
	name := security.Sanitize(c.Name)
	var se *esi.StatusError
	var paused *esi.PausedError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syncer.ErrNotAllowed), errors.Is(err, tokens.ErrRevoked), errors.As(err, &se) && se.Status == http.StatusForbidden:
		return userErrorf("%s has to be authorized again on the eve-mcp panel first: EVE has not given permission for this", name)
	case errors.As(err, &paused), se != nil && se.Status == http.StatusTooManyRequests:
		return userErrorf("EVE is limiting requests for %s; try again in a minute", name)
	case se != nil && se.Status == http.StatusNotFound:
		return err
	}
	return userErrorf("EVE did not answer for %s; try again", name)
}

type whereIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
}

type whereOut struct {
	Character  string   `json:"character"`
	System     string   `json:"system,omitempty"`
	Security   *float64 `json:"security,omitempty"`
	Docked     string   `json:"docked,omitempty" jsonschema:"station or structure; absent in space"`
	Ship       string   `json:"ship,omitempty"`
	ShipName   string   `json:"ship_name,omitempty"`
	Online     *bool    `json:"online,omitempty"`
	LastLogin  string   `json:"last_login,omitempty"`
	LastLogout string   `json:"last_logout,omitempty"`
}

type everyoneOut struct {
	Characters []whereOut `json:"characters"`
	Notes      charNotes  `json:"notes,omitempty" jsonschema:"who is missing and why"`
	DataAsOf   string     `json:"data_as_of"`
}

func (d *deps) whereIsEveryone(ctx context.Context, in whereIn) (everyoneOut, error) {
	out := everyoneOut{Characters: []whereOut{}, DataAsOf: rfc3339(d.now())}
	chars, err := d.resolve(ctx, in.Characters)
	if err != nil {
		return out, err
	}
	type found struct {
		at        esidata.Location
		ship      esidata.Ship
		online    esidata.Online
		structure string
		errs      [3]error
	}
	all := make([]found, len(chars))
	var g errgroup.Group
	g.SetLimit(refreshAtOnce)
	for i, c := range chars {
		if !perms.On(c, perms.Location) {
			out.Notes.add("%s", optionOff(c, perms.Location))
			continue
		}
		f := &all[i]
		ask := func(n int, scope, what string, v any) {
			g.Go(func() error {
				f.errs[n] = d.askLive(ctx, c, scope, fmt.Sprintf("/characters/%d/%s", c.ID, what), v)
				return nil
			})
		}
		ask(1, shipScope, "ship", &f.ship)
		ask(2, onlineScope, "online", &f.online)
		g.Go(func() error {
			f.errs[0] = d.askLive(ctx, c, locationScope, fmt.Sprintf("/characters/%d/location", c.ID), &f.at)
			if f.errs[0] == nil && f.at.StructureID != 0 {
				f.structure = d.liveStructure(ctx, c.ID, f.at.StructureID)
			}
			return nil
		})
	}
	_ = g.Wait()
	var systems, stations []int64
	var types []int32
	for _, f := range all {
		systems, stations, types = append(systems, f.at.SystemID), append(stations, f.at.StationID), append(types, f.ship.TypeID)
	}
	name, err := d.livePlaces(ctx, slices.DeleteFunc(systems, func(id int64) bool { return id == 0 }), stations)
	if err != nil {
		return out, err
	}
	typeName, err := typeNames(ctx, d.ref, types, func(id int32) int32 { return id })
	if err != nil {
		return out, err
	}
	for i, c := range chars {
		f := all[i]
		if !perms.On(c, perms.Location) {
			continue
		}
		for _, err := range f.errs {
			if err := out.Notes.take(err); err != nil {
				out.Notes.add("EVE did not answer everything for %s; try again", security.Sanitize(c.Name))
			}
		}
		o := whereOut{Character: security.Sanitize(c.Name)}
		if f.errs[0] == nil {
			p := name(f.at.SystemID)
			o.System, o.Security, o.Docked = p.name, p.security, cmp.Or(f.structure, name(f.at.StationID).name)
		}
		if f.errs[1] == nil {
			o.Ship, o.ShipName = typeName(f.ship.TypeID), security.Sanitize(f.ship.Name)
		}
		if f.errs[2] == nil {
			o.Online, o.LastLogin, o.LastLogout = &f.online.Online, timeText(f.online.LastLogin), timeText(f.online.LastLogout)
		}
		if f.errs[0] == nil || f.errs[1] == nil || f.errs[2] == nil {
			out.Characters = append(out.Characters, o)
		}
	}
	return out, nil
}

type fleetPlaceOut struct {
	Character string `json:"character"`
	Role      string `json:"role"`
	Boss      string `json:"boss"`
}

type memberOut struct {
	Name      string `json:"name"`
	Ship      string `json:"ship"`
	System    string `json:"system"`
	Docked    string `json:"docked,omitempty"`
	Role      string `json:"role"`
	Wing      string `json:"wing,omitempty"`
	Squad     string `json:"squad,omitempty"`
	FleetWarp bool   `json:"takes_fleet_warp"`
	Joined    string `json:"joined"`
}

type countOut struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type fleetOut struct {
	Mine     []fleetPlaceOut `json:"mine" jsonschema:"my characters that are in a fleet"`
	Size     int             `json:"size,omitempty" jsonschema:"only known to the fleet's boss, as is all below"`
	Ships    []countOut      `json:"ships,omitempty"`
	Systems  []countOut      `json:"systems,omitempty"`
	Members  []memberOut     `json:"members,omitempty"`
	Omitted  int             `json:"omitted"`
	Notes    charNotes       `json:"notes,omitempty" jsonschema:"what is missing and why"`
	DataAsOf string          `json:"data_as_of"`
}

func (d *deps) getFleet(ctx context.Context, in whereIn) (fleetOut, error) {
	out := fleetOut{Mine: []fleetPlaceOut{}, DataAsOf: rfc3339(d.now())}
	chars, err := d.resolve(ctx, in.Characters)
	if err != nil {
		return out, err
	}
	places, errs := make([]esidata.FleetPlace, len(chars)), make([]error, len(chars))
	var g errgroup.Group
	g.SetLimit(refreshAtOnce)
	for i, c := range chars {
		g.Go(func() error {
			errs[i] = d.askLive(ctx, c, fleetScope, fmt.Sprintf("/characters/%d/fleet", c.ID), &places[i])
			return nil
		})
	}
	_ = g.Wait()
	var ids, systems []int64
	boss := -1
	for i, c := range chars {
		if errs[i] != nil {
			if out.Notes.take(errs[i]) != nil { // a 404
				out.Notes.add("%s is in no fleet", security.Sanitize(c.Name))
			}
			continue
		}
		ids = append(ids, places[i].BossID)
		if places[i].BossID != c.ID {
			continue
		}
		if boss < 0 {
			boss = i
		} else {
			out.Notes.add("%s is the boss of another fleet; ask for that character alone to see it", security.Sanitize(c.Name))
		}
	}
	var members []esidata.FleetMember
	var wings []esidata.FleetWing
	if boss >= 0 {
		c, path := chars[boss], fmt.Sprintf("/fleets/%d/", places[boss].FleetID)
		if err := d.askLive(ctx, c, fleetScope, path+"members", &members); err != nil {
			out.Notes.add("EVE did not give the members of %s's fleet; try again", security.Sanitize(c.Name))
		} else if err := d.askLive(ctx, c, fleetScope, path+"wings", &wings); err != nil {
			out.Notes.add("EVE did not give the names of wings and squads")
		}
	}
	var types []int32
	for _, m := range members {
		ids, systems, types = append(ids, m.CharacterID, m.StationID), append(systems, m.SystemID), append(types, m.ShipTypeID)
	}
	name, err := d.livePlaces(ctx, systems, ids)
	if err != nil {
		return out, err
	}
	typeName, err := typeNames(ctx, d.ref, types, func(id int32) int32 { return id })
	if err != nil {
		return out, err
	}
	for i, c := range chars {
		if errs[i] == nil {
			out.Mine = append(out.Mine, fleetPlaceOut{Character: security.Sanitize(c.Name), Role: security.Sanitize(places[i].Role), Boss: name(places[i].BossID).name})
		}
	}
	if len(out.Mine) > 0 && boss < 0 {
		out.Notes.add("EVE shows the members of a fleet only to its boss")
	}
	parts := map[int64]string{}
	for _, w := range wings {
		parts[w.ID] = security.Sanitize(w.Name)
		for _, s := range w.Squads {
			parts[s.ID] = security.Sanitize(s.Name)
		}
	}
	ships, where := map[string]int{}, map[string]int{}
	for _, m := range members {
		o := memberOut{Name: name(m.CharacterID).name, Ship: typeName(m.ShipTypeID), System: name(m.SystemID).name, Docked: name(m.StationID).name,
			Role: security.Sanitize(m.Role), Wing: parts[m.WingID], Squad: parts[m.SquadID], FleetWarp: m.Warps, Joined: rfc3339(m.JoinTime)}
		ships[o.Ship]++
		where[o.System]++
		out.Members = append(out.Members, o)
	}
	slices.SortFunc(out.Members, func(a, b memberOut) int { return cmp.Or(cmp.Compare(a.Ship, b.Ship), cmp.Compare(a.Name, b.Name)) })
	out.Size, out.Ships, out.Systems = len(members), counted(ships), counted(where)
	out.Members = first(out.Members, maxFleetMembers, &out.Omitted)
	return out, nil
}

// counted is a count of names, the most frequent first.
func counted(m map[string]int) (out []countOut) {
	for _, n := range slices.Sorted(maps.Keys(m)) {
		out = append(out, countOut{n, m[n]})
	}
	slices.SortStableFunc(out, func(a, b countOut) int { return cmp.Compare(b.Count, a.Count) })
	return out
}
