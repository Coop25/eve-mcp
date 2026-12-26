package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/industry"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

const mostJumps = 15

// What can be done in a facility.
const (
	materialResearch = "material_efficiency_research"
	timeResearch     = "time_efficiency_research"
	copying          = "blueprint_copying"
	inventing        = "invention"
)

var laboratoryWork = []string{materialResearch, timeResearch, copying, inventing}

// surroundings are the systems around one.
type surroundings struct {
	start    store.RefSystem
	systems  map[int64]store.RefSystem
	jumps    map[int64]int
	stations map[int64][]store.RefStation
}

// sorted lists the systems, the nearest first.
func (s surroundings) sorted() []store.RefSystem {
	return slices.SortedFunc(maps.Values(s.systems), func(a, b store.RefSystem) int {
		return cmp.Or(cmp.Compare(s.jumps[a.ID], s.jumps[b.ID]), cmp.Compare(a.Name, b.Name))
	})
}

// nearby finds the systems within some jumps, and their NPC stations. safe
// keeps to high security, if the start is there.
func (d *deps) nearby(ctx context.Context, system string, jumps int, safe bool) (s surroundings, err error) {
	p, err := d.placeOf(ctx, placeAsked{system: system})
	if err != nil {
		return s, err
	}
	gates, err := d.ref.Gates(ctx)
	if err != nil {
		return s, err
	}
	s.jumps = jumpsFrom(gates, p.system, jumps, nil)
	if s.systems, err = d.ref.Systems(ctx, slices.Collect(maps.Keys(s.jumps))); err != nil {
		return s, err
	}
	high := func(id int64) bool { return shownSecurity(s.systems[id].Security) >= highSec }
	if safe && high(p.system) {
		s.jumps = jumpsFrom(gates, p.system, jumps, high)
		maps.DeleteFunc(s.systems, func(id int64, _ store.RefSystem) bool { _, ok := s.jumps[id]; return !ok })
	}
	s.start = s.systems[p.system]
	if s.start.ID == 0 {
		s.start = store.RefSystem{ID: p.system, Name: p.sysName}
	}
	list, err := d.ref.StationsIn(ctx, slices.Collect(maps.Keys(s.systems)))
	s.stations = map[int64][]store.RefStation{}
	for _, x := range list {
		s.stations[x.SystemID] = append(s.stations[x.SystemID], x)
	}
	return s, err
}

type facilitiesIn struct {
	System  string `json:"system" jsonschema:"solar system to look around, by name or ID"`
	Jumps   *int   `json:"jumps,omitempty" jsonschema:"how far, default 5, at most 15; 0 is only the system itself"`
	For     string `json:"activity,omitempty" jsonschema:"only facilities for one of: manufacturing, material_efficiency_research, time_efficiency_research, blueprint_copying, invention; research means both kinds; default all"`
	HighSec bool   `json:"high_sec_only,omitempty" jsonschema:"only systems of 0.5 and above, reached through such only"`
	Limit   int    `json:"limit,omitempty" jsonschema:"most facilities, default 30, at most 100"`
}

type indicesOut struct {
	Manufacturing float64 `json:"manufacturing"`
	Material      float64 `json:"material_efficiency_research"`
	Time          float64 `json:"time_efficiency_research"`
	Copying       float64 `json:"blueprint_copying"`
	Invention     float64 `json:"invention"`
	Reaction      float64 `json:"reactions"`
}

type facilityOut struct {
	Name       string   `json:"name"`
	ID         int64    `json:"id"`
	Kind       string   `json:"kind" jsonschema:"npc_station, own_corporation_structure or player_structure"`
	Services   string   `json:"services" jsonschema:"verified: known to be there; unconfirmed: the static data has them but EVE's list of facilities does not; unknown: EVE does not tell anybody but the owner"`
	Activities []string `json:"activities" jsonschema:"what can be done there; empty when unknown"`
	Offline    []string `json:"offline,omitempty" jsonschema:"services of my corporation's structure that are switched off"`
	Tax        *float64 `json:"facility_tax_percent,omitempty" jsonschema:"absent when it is not known; NPC stations all take the same"`
	Bonuses    string   `json:"bonuses"`
}

type facilitySystem struct {
	System     string        `json:"system"`
	SystemID   int64         `json:"system_id"`
	Security   float64       `json:"security"`
	Jumps      int           `json:"jumps"`
	Indices    *indicesOut   `json:"cost_index_percent,omitempty" jsonschema:"what a job costs there for each activity, as a share of its estimated value and before tax; absent when EVE gives none"`
	Risk       string        `json:"risk" jsonschema:"danger in space there: lower, elevated, high, or unknown, which is not safe"`
	RiskScore  float64       `json:"risk_score" jsonschema:"0 to 100, this server's own weighting"`
	RiskWhy    []string      `json:"risk_why,omitempty"`
	Facilities []facilityOut `json:"facilities"`
}

type facilitiesOut struct {
	Around   string           `json:"around"`
	Jumps    int              `json:"within_jumps"`
	Searched int              `json:"systems_searched"`
	Systems  []facilitySystem `json:"systems" jsonschema:"the nearest first; only those with a facility"`
	Omitted  int              `json:"omitted" jsonschema:"facilities further away left out because of the limit"`
	Notes    []string         `json:"notes"`
}

func (d *deps) findFacilities(ctx context.Context, in facilitiesIn) (facilitiesOut, error) {
	out := facilitiesOut{Systems: []facilitySystem{}, Jumps: 5}
	if in.Jumps != nil {
		out.Jumps = *in.Jumps
	}
	if out.Jumps < 0 || out.Jumps > mostJumps {
		return out, userErrorf("jumps must be from 0 to %d", mostJumps)
	}
	if err := d.needRef(ctx); err != nil {
		return out, err
	}
	if strings.TrimSpace(in.System) == "" {
		return out, userError("system is empty; give a solar system")
	}
	wanted := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(in.For)), " ", "_")
	if wanted != "" && wanted != "research" && wanted != manufacturing && !slices.Contains(laboratoryWork, wanted) {
		return out, userErrorf("activity must be research, %s, %s", manufacturing, strings.Join(laboratoryWork, ", "))
	}
	fits := func(can []string) bool {
		if wanted == "research" {
			return slices.Contains(can, materialResearch) || slices.Contains(can, timeResearch)
		}
		return wanted == "" || slices.Contains(can, wanted)
	}
	near, err := d.nearby(ctx, in.System, out.Jumps, in.HighSec)
	if err != nil {
		return out, err
	}
	if in.HighSec && shownSecurity(near.start.Security) < highSec {
		return out, userErrorf("%s is not in high security itself, so high_sec_only finds nothing", security.Sanitize(near.start.Name))
	}
	out.Around, out.Searched = security.Sanitize(near.start.Name), len(near.systems)
	var a answered
	listed, err := d.market.Facilities(ctx)
	if err != nil {
		a.note("EVE's list of facilities is not available now, so the services of NPC stations are only from the static data")
	}
	indices, err := d.market.CostIndices(ctx)
	if err != nil {
		a.note("EVE's cost indices are not available now")
	}
	structures, err := d.structuresNear(ctx, near, &a)
	if err != nil {
		return out, err
	}
	limit, hidden := within(in.Limit, 30, 100), 0
	for _, y := range near.sorted() {
		s := facilitySystem{System: security.Sanitize(y.Name), SystemID: y.ID, Security: shownSecurity(y.Security), Jumps: near.jumps[y.ID]}
		if x, ok := indices[y.ID]; ok {
			s.Indices = indicesOf(x)
		}
		for _, x := range near.stations[y.ID] {
			f := facilityOut{Name: security.Sanitize(x.Name), ID: x.ID, Kind: "npc_station", Services: "verified", Bonuses: "none: NPC stations have no bonuses", Activities: []string{}}
			if x.Factory {
				f.Activities = append(f.Activities, manufacturing)
			}
			if x.Laboratory {
				f.Activities = append(f.Activities, laboratoryWork...)
			}
			tax := defaultTax
			if at, ok := listed[x.ID]; !ok {
				f.Services = "unconfirmed"
			} else if at.Tax != nil {
				tax = isk(*at.Tax * 100)
			}
			f.Tax = &tax
			if len(f.Activities) > 0 && fits(f.Activities) {
				s.Facilities = append(s.Facilities, f)
			}
		}
		for _, f := range structures[y.ID] {
			if f.Services == "unknown" && wanted != "" { // it may or may not
				s.Facilities = append(s.Facilities, f)
			} else if fits(f.Activities) {
				s.Facilities = append(s.Facilities, f)
			}
		}
		n := len(s.Facilities)
		if n == 0 {
			continue
		}
		if s.Facilities = s.Facilities[:min(n, limit)]; len(s.Facilities) > 0 {
			out.Systems = append(out.Systems, s)
		}
		limit -= len(s.Facilities)
		hidden += n - len(s.Facilities)
	}
	out.Omitted = hidden
	var shown []int64
	for _, s := range out.Systems {
		shown = append(shown, s.SystemID)
	}
	if len(shown) > 0 {
		danger := d.lookAt(ctx, shown, a.note)
		for i := range out.Systems {
			s := &out.Systems[i]
			r := danger.assess(near.systems[s.SystemID], hauling, d.now())
			s.Risk, s.RiskScore, s.RiskWhy = r.Level, r.Score, r.Why
		}
		a.note("the danger is that of hauling in the system itself; compare_routes has the way there. %s", notSafe)
	}
	a.note("player structures are not in EVE's public data: only those of my own corporation or that my characters had to do with are here, and others may be near. The game's Industry window shows those a character may use, with their services, tax and bonuses")
	out.Notes = a.Notes
	return out, nil
}

func indicesOf(x market.CostIndex) *indicesOut {
	p := func(v float64) float64 { return isk(v * 100) }
	return &indicesOut{p(x.Manufacturing), p(x.Material), p(x.Time), p(x.Copying), p(x.Invention), p(x.Reaction)}
}

// structureWork are the activities in the names EVE gives to services.
var structureWork = []struct{ text, activity string }{
	{"manufacturing", manufacturing}, {"material efficiency", materialResearch}, {"time efficiency", timeResearch}, {"copying", copying}, {"invention", inventing}, {"reactions", reactions},
}

func workOf(service string) string {
	for _, w := range structureWork {
		if contains(service, w.text) {
			return w.activity
		}
	}
	return ""
}

// structuresNear are the player structures this user knows of. Services are
// only known of their own corporation's.
func (d *deps) structuresNear(ctx context.Context, near surroundings, a *answered) (map[int64][]facilityOut, error) {
	out := map[int64][]facilityOut{}
	seen := map[int64]bool{}
	chars, err := d.st.ListCharacters(ctx)
	if err != nil {
		return nil, err
	}
	asked := map[string]bool{}
	for _, c := range chars {
		if !perms.On(c, perms.Corporation) || c.CorporationName == "" || asked[c.CorporationName] {
			continue
		}
		asked[c.CorporationName] = true
		v, err := d.openCorp(ctx, c.CorporationName, "corp_structures")
		var ue userError
		if errors.As(err, &ue) {
			a.note("%v", ue)
			continue
		}
		if err != nil {
			return nil, err
		}
		list, _, err := corpDoc[[]esidata.CorpStructure](ctx, v, "corp_structures")
		v.stop()
		if err != nil {
			return nil, err
		}
		a.Notes = append(a.Notes, v.notes...)
		var ids []int32
		for _, s := range list {
			ids = append(ids, s.TypeID)
		}
		types, err := d.ref.TypeNames(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, s := range list {
			if seen[s.ID] {
				continue
			}
			seen[s.ID] = true
			f := facilityOut{Name: cmp.Or(security.Sanitize(s.Name), structureName(s.ID)), ID: s.ID, Kind: "own_corporation_structure", Services: "verified", Activities: []string{}, Bonuses: "of its rigs: unknown, EVE does not tell which are in it"}
			if t, ok := types[s.TypeID]; ok {
				if x := industry.Facilities(false)[strings.ToLower(t)]; x.Material < 1 {
					f.Bonuses = fmt.Sprintf("manufacturing as a %s: %.0f%% less material, %.0f%% less time, %.0f%% off the cost index; of its rigs: unknown, EVE does not tell which are in it", t, (1-x.Material)*100, (1-x.Time)*100, (1-x.Cost)*100)
				}
			}
			for _, x := range s.Services {
				switch w := workOf(x.Name); {
				case w == "":
				case x.State != "online":
					f.Offline = append(f.Offline, security.Sanitize(x.Name))
				case !slices.Contains(f.Activities, w):
					f.Activities = append(f.Activities, w)
				}
			}
			if len(f.Activities)+len(f.Offline) > 0 {
				out[s.SystemID] = append(out[s.SystemID], f)
			}
		}
	}
	known, err := d.st.StructuresIn(ctx, slices.Collect(maps.Keys(near.systems)))
	if err != nil {
		return nil, err
	}
	for _, n := range known {
		if !seen[n.ID] {
			out[n.SystemID] = append(out[n.SystemID], facilityOut{Name: security.Sanitize(n.Name), ID: n.ID, Kind: "player_structure", Services: "unknown", Activities: []string{}, Bonuses: "unknown"})
		}
	}
	return out, nil
}
