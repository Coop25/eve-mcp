package mcpserver

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/security"
)

const (
	corpFuelSoon      = 7 * 24 * time.Hour
	corpMaxFacilities = 50
	corpMaxOres       = 5
)

type corpStructuresIn struct {
	Corporation string `json:"corporation,omitempty" jsonschema:"corporation name; needed only when my characters are in several"`
	Filter      string `json:"filter,omitempty" jsonschema:"only what has a name, type or system that contains this text"`
	Limit       int    `json:"limit,omitempty" jsonschema:"most rows in each list, default 50, at most 200"`
}

type corpStructureOut struct {
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	System        string   `json:"system"`
	State         string   `json:"state"`
	StateEnds     string   `json:"state_ends,omitempty" jsonschema:"when a reinforcement or anchoring timer ends"`
	FuelExpires   string   `json:"fuel_expires,omitempty"`
	FuelDays      *float64 `json:"fuel_days_left,omitempty" jsonschema:"absent without fuel"`
	Unanchors     string   `json:"unanchors,omitempty"`
	ReinforceHour *int     `json:"reinforce_hour,omitempty" jsonschema:"EVE time, plus or minus 2 hours"`
	Online        []string `json:"services_online"`
	Offline       []string `json:"services_offline"`
	Attention     []string `json:"attention" jsonschema:"why it needs attention; empty when it does not"`

	soonest time.Time
}

type corpFuelOut struct {
	Item     string   `json:"item"`
	Quantity int64    `json:"quantity"`
	DaysLeft *float64 `json:"days_left,omitempty"`
}

type corpStarbaseOut struct {
	Type            string        `json:"type"`
	System          string        `json:"system"`
	Moon            string        `json:"moon,omitempty"`
	State           string        `json:"state"`
	ReinforcedUntil string        `json:"reinforced_until,omitempty"`
	Unanchors       string        `json:"unanchors,omitempty"`
	Fuel            []corpFuelOut `json:"fuel" jsonschema:"what is in it; empty when EVE did not tell"`
}

type corpCustomsOut struct {
	System         string   `json:"system"`
	CorporationTax *float64 `json:"corporation_tax,omitempty" jsonschema:"0 to 1"`
	AllianceTax    *float64 `json:"alliance_tax,omitempty"`
	NeutralTax     *float64 `json:"neutral_tax,omitempty"`
	ReinforceStart int      `json:"reinforce_from_hour"`
	ReinforceEnd   int      `json:"reinforce_to_hour"`
}

type corpSkyhookOut struct {
	Planet          string        `json:"planet"`
	State           string        `json:"state"`
	Active          bool          `json:"active"`
	ReinforcedUntil string        `json:"reinforced_until,omitempty"`
	TheftFrom       string        `json:"theft_window_from,omitempty"`
	TheftTo         string        `json:"theft_window_to,omitempty"`
	Reagents        []corpFuelOut `json:"reagents"`
}

type corpHubOut struct {
	System         string        `json:"system"`
	VulnerableFrom string        `json:"vulnerable_from,omitempty"`
	VulnerableTo   string        `json:"vulnerable_to,omitempty"`
	Reagents       []corpFuelOut `json:"reagents"`
}

type corpStructuresOut struct {
	corpHead
	Structures []corpStructureOut `json:"structures"`
	Starbases  []corpStarbaseOut  `json:"starbases"`
	Customs    []corpCustomsOut   `json:"customs_offices"`
	Skyhooks   []corpSkyhookOut   `json:"skyhooks"`
	Hubs       []corpHubOut       `json:"sovereignty_hubs"`
	Omitted    int                `json:"omitted" jsonschema:"rows of all lists left out because of the size limit"`
}

func corpDaysLeft(until, now time.Time) *float64 {
	d := math.Round(max(until.Sub(now), 0).Hours()/24*10) / 10
	return &d
}

// structures are the Upwell structures, the urgent ones first.
func (v *corpView) structures(ctx context.Context) ([]corpStructureOut, error) {
	list, _, err := corpDoc[[]esidata.CorpStructure](ctx, v, "corp_structures")
	if err != nil {
		return nil, err
	}
	now := v.d.now()
	types := map[int32]bool{}
	for _, s := range list {
		types[s.TypeID] = true
	}
	typeName, err := v.typeNames(ctx, types)
	if err != nil {
		return nil, err
	}
	system := v.names(corpIDs(list, func(s esidata.CorpStructure) int64 { return s.SystemID }))
	out := make([]corpStructureOut, 0, len(list))
	for _, s := range list {
		row := corpStructureOut{Name: security.Sanitize(s.Name), Type: typeName(s.TypeID), System: system(s.SystemID), State: corpRoleNames([]string{s.State}, ""),
			StateEnds: corpTime(s.StateEnds), FuelExpires: corpTime(s.FuelExpires), Unanchors: corpTime(s.Unanchors), ReinforceHour: s.ReinforceHour,
			Online: []string{}, Offline: []string{}, Attention: []string{}}
		urgent := func(why string, at *time.Time) {
			row.Attention = append(row.Attention, why)
			if at != nil && (row.soonest.IsZero() || at.Before(row.soonest)) {
				row.soonest = *at
			}
		}
		switch s.State {
		case "armor_reinforce", "hull_reinforce":
			urgent("reinforced", s.StateEnds)
		case "armor_vulnerable", "hull_vulnerable":
			urgent("under attack: "+row.State, &now)
		case "anchor_vulnerable", "deploy_vulnerable", "onlining_vulnerable", "anchoring", "unanchored":
			urgent(row.State, s.StateEnds)
		}
		if s.Unanchors != nil {
			urgent("unanchoring", s.Unanchors)
		}
		if s.FuelExpires == nil || !s.FuelExpires.After(now) {
			urgent("no fuel", nil)
		} else {
			row.FuelDays = corpDaysLeft(*s.FuelExpires, now)
			if s.FuelExpires.Before(now.Add(corpFuelSoon)) {
				urgent("fuel ends within a week", s.FuelExpires)
			}
		}
		for _, x := range s.Services {
			if x.State == "online" {
				row.Online = append(row.Online, security.Sanitize(x.Name))
			} else {
				row.Offline = append(row.Offline, security.Sanitize(x.Name))
			}
		}
		if len(row.Offline) > 0 {
			urgent("services offline", nil)
		}
		out = append(out, row)
	}
	slices.SortStableFunc(out, func(a, b corpStructureOut) int {
		return cmp.Or(corpFirst(!a.soonest.IsZero(), !b.soonest.IsZero()), a.soonest.Compare(b.soonest),
			corpFirst(len(a.Attention) > 0, len(b.Attention) > 0), cmp.Compare(a.Name, b.Name))
	})
	return out, nil
}

func (d *deps) corpStructures(ctx context.Context, in corpStructuresIn) (corpStructuresOut, error) {
	out := corpStructuresOut{corpHead: corpHead{Notes: []string{}}, Structures: []corpStructureOut{}, Starbases: []corpStarbaseOut{}, Customs: []corpCustomsOut{}, Skyhooks: []corpSkyhookOut{}, Hubs: []corpHubOut{}}
	v, err := d.openCorp(ctx, in.Corporation, "corp_structures", "corp_starbases", "corp_customs_offices", "corp_skyhooks", "corp_sov_hubs")
	if err != nil {
		return out, err
	}
	defer v.stop()
	now, limit := d.now(), corpRows(in.Limit)

	structures, err := v.structures(ctx)
	if err != nil {
		return out, err
	}
	bases, _, err := corpDoc[[]esidata.CorpStarbase](ctx, v, "corp_starbases")
	if err != nil {
		return out, err
	}
	offices, _, err := corpDoc[[]esidata.CorpCustomsOffice](ctx, v, "corp_customs_offices")
	if err != nil {
		return out, err
	}
	hooks, _, err := corpDoc[[]esidata.CorpSkyhook](ctx, v, "corp_skyhooks")
	if err != nil {
		return out, err
	}
	hubs, _, err := corpDoc[[]esidata.CorpSovHub](ctx, v, "corp_sov_hubs")
	if err != nil {
		return out, err
	}
	types := map[int32]bool{}
	var ids []int64
	for _, b := range bases {
		types[b.TypeID] = true
		ids = append(ids, b.SystemID)
		for _, f := range b.Fuels {
			types[f.TypeID] = true
		}
	}
	for _, o := range offices {
		ids = append(ids, o.SystemID)
	}
	for _, h := range hooks {
		for _, r := range h.Reagents {
			types[r.TypeID] = true
		}
	}
	for _, h := range hubs {
		ids = append(ids, h.SystemID)
		for _, r := range h.ReagentBay.Reagents {
			types[r.TypeID] = true
		}
	}
	typeName, err := v.typeNames(ctx, types)
	if err != nil {
		return out, err
	}
	name := v.names(ids)
	var moonIDs, planetIDs []int64
	for _, b := range bases {
		moonIDs = append(moonIDs, b.MoonID)
	}
	for _, h := range hooks {
		planetIDs = append(planetIDs, h.PlanetID)
	}
	moon, err := celestial(ctx, d.ref.MoonNames, "moon", moonIDs)
	if err != nil {
		return out, err
	}
	planet, err := celestial(ctx, d.ref.PlanetNames, "planet", planetIDs)
	if err != nil {
		return out, err
	}

	for _, s := range structures {
		if corpMatches(in.Filter, s.Name, s.Type, s.System) {
			out.Structures = append(out.Structures, s)
		}
	}
	slices.SortStableFunc(bases, func(a, b esidata.CorpStarbase) int { return corpFirst(a.State != "online", b.State != "online") })
	for _, b := range bases {
		row := corpStarbaseOut{Type: typeName(b.TypeID), System: name(b.SystemID), Moon: moon(b.MoonID), State: security.Sanitize(cmp.Or(b.State, "unanchored")),
			ReinforcedUntil: corpTime(b.ReinforcedUntil), Unanchors: corpTime(b.Unanchors), Fuel: []corpFuelOut{}}
		for _, f := range b.Fuels {
			row.Fuel = append(row.Fuel, corpFuelOut{Item: typeName(f.TypeID), Quantity: f.Quantity})
		}
		if corpMatches(in.Filter, row.Type, row.System, row.Moon) {
			out.Starbases = append(out.Starbases, row)
		}
	}
	for _, o := range offices {
		row := corpCustomsOut{name(o.SystemID), o.CorporationTax, o.AllianceTax, o.NeutralTax, o.ReinforceStart, o.ReinforceEnd}
		if corpMatches(in.Filter, row.System) {
			out.Customs = append(out.Customs, row)
		}
	}
	slices.SortStableFunc(out.Customs, func(a, b corpCustomsOut) int { return cmp.Compare(a.System, b.System) })
	slices.SortStableFunc(hooks, func(a, b esidata.CorpSkyhook) int { return corpFirst(a.Reinforced != nil, b.Reinforced != nil) })
	for _, h := range hooks {
		row := corpSkyhookOut{Planet: planet(h.PlanetID), State: security.Sanitize(h.State), Active: h.Active, Reagents: []corpFuelOut{}}
		if h.Reinforced != nil {
			row.ReinforcedUntil = rfc3339(h.Reinforced.End)
		}
		if h.Theft != nil {
			row.TheftFrom, row.TheftTo = rfc3339(h.Theft.Start), rfc3339(h.Theft.End)
		}
		for _, r := range h.Reagents {
			row.Reagents = append(row.Reagents, corpFuelOut{Item: typeName(r.TypeID), Quantity: r.Secured + r.Unsecured})
		}
		if corpMatches(in.Filter, row.Planet) {
			out.Skyhooks = append(out.Skyhooks, row)
		}
	}
	for _, h := range hubs {
		row := corpHubOut{System: name(h.SystemID), Reagents: []corpFuelOut{}}
		if h.Vulnerable != nil {
			row.VulnerableFrom, row.VulnerableTo = rfc3339(h.Vulnerable.Start), rfc3339(h.Vulnerable.End)
		}
		for _, r := range h.ReagentBay.Reagents {
			f := corpFuelOut{Item: typeName(r.TypeID), Quantity: r.Amount}
			if r.PerHour > 0 {
				f.DaysLeft = corpDaysLeft(h.ReagentBay.Updated.Add(time.Duration(float64(r.Amount)/float64(r.PerHour)*float64(time.Hour))), now)
			}
			row.Reagents = append(row.Reagents, f)
		}
		if corpMatches(in.Filter, row.System) {
			out.Hubs = append(out.Hubs, row)
		}
	}
	var n [5]int
	out.Structures, n[0] = capped(out.Structures, limit)
	out.Starbases, n[1] = capped(out.Starbases, limit)
	out.Customs, n[2] = capped(out.Customs, limit)
	out.Skyhooks, n[3] = capped(out.Skyhooks, limit)
	out.Hubs, n[4] = capped(out.Hubs, limit)
	for _, x := range n {
		out.Omitted += x
	}
	out.corpHead, err = v.finish(ctx)
	return out, err
}

type corpIndustryIn struct {
	Corporation string `json:"corporation,omitempty" jsonschema:"corporation name; needed only when my characters are in several"`
	Jobs        string `json:"jobs,omitempty" jsonschema:"active (the default: running, paused or ready), finished, or all"`
	Days        int    `json:"days,omitempty" jsonschema:"how many days back finished jobs were started, default 30, at most 365"`
	Filter      string `json:"filter,omitempty" jsonschema:"only jobs and blueprints whose item name contains this text"`
	Limit       int    `json:"limit,omitempty" jsonschema:"most rows in each list, default 50, at most 200"`
}

type corpJobOut struct {
	Activity  string  `json:"activity"`
	Blueprint string  `json:"blueprint"`
	Product   string  `json:"product,omitempty"`
	Runs      int64   `json:"runs"`
	Status    string  `json:"status" jsonschema:"ready means that it only has to be delivered"`
	Started   string  `json:"started"`
	Ends      string  `json:"ends"`
	Installer string  `json:"installer"`
	Facility  string  `json:"facility"`
	Cost      float64 `json:"cost"`
}

type corpBlueprintOut struct {
	Name     string `json:"name"`
	Copy     bool   `json:"copy"`
	ME       int    `json:"material_efficiency"`
	TE       int    `json:"time_efficiency"`
	Runs     int64  `json:"runs,omitempty" jsonschema:"left on each copy"`
	Quantity int64  `json:"quantity"`
}

type corpFacilityOut struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	System string `json:"system"`
}

type corpIndustryOut struct {
	corpHead
	ByStatus          map[string]int     `json:"jobs_by_status"`
	ByActivity        map[string]int     `json:"jobs_by_activity"`
	Jobs              []corpJobOut       `json:"jobs" jsonschema:"what ends first comes first; finished ones newest first"`
	OmittedJobs       int                `json:"jobs_omitted"`
	Blueprints        []corpBlueprintOut `json:"blueprints" jsonschema:"where they are, search_corp_assets tells"`
	OmittedBlueprints int                `json:"blueprints_omitted"`
	Facilities        []corpFacilityOut  `json:"facilities"`
}

var corpActivities = map[int]string{1: "manufacturing", 3: "time efficiency research", 4: "material efficiency research", 5: "copying", 7: "reverse engineering", 8: "invention", 9: "reaction", 11: "reaction"}

func (d *deps) corpIndustry(ctx context.Context, in corpIndustryIn) (corpIndustryOut, error) {
	out := corpIndustryOut{corpHead: corpHead{Notes: []string{}}, ByStatus: map[string]int{}, ByActivity: map[string]int{}, Jobs: []corpJobOut{}, Blueprints: []corpBlueprintOut{}, Facilities: []corpFacilityOut{}}
	which := strings.ToLower(strings.TrimSpace(in.Jobs))
	if which == "" {
		which = "active"
	}
	if !slices.Contains([]string{"active", "finished", "all"}, which) {
		return out, userError("jobs is active, finished or all")
	}
	v, err := d.openCorp(ctx, in.Corporation, "corp_jobs", "corp_blueprints", "corp_facilities")
	if err != nil {
		return out, err
	}
	defer v.stop()
	now := d.now()
	since, _ := v.corpDays(in.Days)
	jobs, _, err := corpRecords[esidata.CorpJob](ctx, v, "corp_jobs", "corp_jobs", time.Time{})
	if err != nil {
		return out, err
	}
	blueprints, _, err := corpDoc[[]esidata.CorpBlueprint](ctx, v, "corp_blueprints")
	if err != nil {
		return out, err
	}
	facilities, _, err := corpDoc[[]esidata.CorpFacility](ctx, v, "corp_facilities")
	if err != nil {
		return out, err
	}
	types := map[int32]bool{}
	for _, j := range jobs {
		types[j.BlueprintTypeID], types[j.ProductTypeID] = true, true
	}
	for _, b := range blueprints {
		types[b.TypeID] = true
	}
	for _, f := range facilities {
		types[f.TypeID] = true
	}
	typeName, err := v.typeNames(ctx, types)
	if err != nil {
		return out, err
	}

	active := func(j esidata.CorpJob) bool {
		return j.Status == "active" || j.Status == "paused" || j.Status == "ready"
	}
	jobs = slices.DeleteFunc(jobs, func(j esidata.CorpJob) bool {
		if active(j) && which == "finished" || !active(j) && (which == "active" || j.Start.Before(since)) {
			return true
		}
		return !corpMatches(in.Filter, typeName(j.BlueprintTypeID), typeName(j.ProductTypeID))
	})
	for i, j := range jobs {
		if j.Status == "active" && !j.End.After(now) {
			jobs[i].Status = "ready"
		}
		out.ByStatus[security.Sanitize(jobs[i].Status)]++
		out.ByActivity[cmp.Or(corpActivities[j.Activity], "other")]++
	}
	slices.SortStableFunc(jobs, func(a, b esidata.CorpJob) int {
		if active(a) && active(b) {
			return a.End.Compare(b.End)
		}
		return cmp.Or(corpFirst(active(a), active(b)), b.End.Compare(a.End))
	})
	jobs, out.OmittedJobs = capped(jobs, corpRows(in.Limit))
	facilities, more := capped(facilities, corpMaxFacilities)
	if more > 0 {
		v.note("%d more facilities are left out", more)
	}
	var ids []int64
	for _, j := range jobs {
		ids = append(ids, j.InstallerID, j.FacilityID)
	}
	for _, f := range facilities {
		ids = append(ids, f.ID, f.SystemID)
	}
	name := v.names(ids)
	for _, j := range jobs {
		row := corpJobOut{Activity: cmp.Or(corpActivities[j.Activity], "other"), Blueprint: typeName(j.BlueprintTypeID), Runs: j.Runs, Status: security.Sanitize(j.Status),
			Started: rfc3339(j.Start), Ends: rfc3339(j.End), Installer: name(j.InstallerID), Facility: name(j.FacilityID), Cost: j.Cost}
		if j.ProductTypeID != 0 {
			row.Product = typeName(j.ProductTypeID)
		}
		out.Jobs = append(out.Jobs, row)
	}
	for _, f := range facilities {
		out.Facilities = append(out.Facilities, corpFacilityOut{name(f.ID), typeName(f.TypeID), name(f.SystemID)})
	}

	same := map[corpBlueprintOut]int64{}
	for _, b := range blueprints {
		row := corpBlueprintOut{Name: typeName(b.TypeID), Copy: b.Quantity == -2, ME: b.ME, TE: b.TE, Runs: max(b.Runs, 0)}
		if corpMatches(in.Filter, row.Name) {
			same[row] += max(b.Quantity, 1) // negative for a single one
		}
	}
	for row, n := range same {
		row.Quantity = n
		out.Blueprints = append(out.Blueprints, row)
	}
	slices.SortFunc(out.Blueprints, func(a, b corpBlueprintOut) int {
		return cmp.Or(corpFirst(!a.Copy, !b.Copy), cmp.Compare(a.Name, b.Name), cmp.Compare(b.ME, a.ME), cmp.Compare(b.TE, a.TE), cmp.Compare(b.Runs, a.Runs))
	})
	out.Blueprints, out.OmittedBlueprints = capped(out.Blueprints, corpRows(in.Limit))
	out.corpHead, err = v.finish(ctx)
	return out, err
}

type corpMiningIn struct {
	Corporation string `json:"corporation,omitempty" jsonschema:"corporation name; needed only when my characters are in several"`
	Days        int    `json:"days,omitempty" jsonschema:"how many days back, default 30, at most 365"`
	Miner       string `json:"miner,omitempty" jsonschema:"only miners whose name contains this text"`
	Limit       int    `json:"limit,omitempty" jsonschema:"most miners to list, default 50, at most 200"`
}

type corpExtractionOut struct {
	Structure string `json:"structure"`
	Moon      string `json:"moon"`
	Started   string `json:"started"`
	Arrives   string `json:"chunk_arrives"`
	Decays    string `json:"breaks_by_itself"`
	Ready     bool   `json:"ready" jsonschema:"the chunk has arrived"`
}

type corpOreOut struct {
	Ore      string  `json:"ore"`
	Quantity int64   `json:"quantity"`
	Value    float64 `json:"value"`
}

type corpMinerOut struct {
	Miner       string       `json:"miner"`
	Corporation string       `json:"corporation,omitempty" jsonschema:"only when it is another one"`
	Quantity    int64        `json:"quantity"`
	Value       float64      `json:"value"`
	LastDay     string       `json:"last_day"`
	Ores        []corpOreOut `json:"ores"`
}

type corpPlaceMinedOut struct {
	Structure string  `json:"structure"`
	Quantity  int64   `json:"quantity"`
	Value     float64 `json:"value"`
}

type corpMiningOut struct {
	corpHead
	Extractions []corpExtractionOut `json:"extractions" jsonschema:"the next chunk first"`
	Days        int                 `json:"days"`
	Quantity    int64               `json:"quantity"`
	Value       float64             `json:"value" jsonschema:"by EVE's average prices"`
	ByOre       []corpOreOut        `json:"by_ore"`
	ByStructure []corpPlaceMinedOut `json:"by_structure"`
	Miners      []corpMinerOut      `json:"miners" jsonschema:"most value first"`
	Omitted     int                 `json:"omitted"`
}

func (d *deps) corpMining(ctx context.Context, in corpMiningIn) (corpMiningOut, error) {
	out := corpMiningOut{corpHead: corpHead{Notes: []string{}}, Extractions: []corpExtractionOut{}, ByOre: []corpOreOut{}, ByStructure: []corpPlaceMinedOut{}, Miners: []corpMinerOut{}}
	v, err := d.openCorp(ctx, in.Corporation, "corp_extractions", "corp_mining")
	if err != nil {
		return out, err
	}
	defer v.stop()
	now := d.now()
	var since time.Time
	since, out.Days = v.corpDays(in.Days)
	extractions, _, err := corpDoc[[]esidata.CorpExtraction](ctx, v, "corp_extractions")
	if err != nil {
		return out, err
	}
	extractions = slices.DeleteFunc(extractions, func(e esidata.CorpExtraction) bool { return !e.Decays.After(now) })
	slices.SortStableFunc(extractions, func(a, b esidata.CorpExtraction) int { return a.Arrives.Compare(b.Arrives) })
	mined, _, err := corpRecords[esidata.CorpMined](ctx, v, "corp_mining", "corp_mining", since)
	if err != nil {
		return out, err
	}
	types := map[int32]bool{}
	var ids []int64
	for _, e := range extractions {
		ids = append(ids, e.StructureID)
	}
	for _, m := range mined {
		types[m.TypeID] = true
		ids = append(ids, m.CharacterID, m.CorporationID, m.ObserverID)
	}
	typeName, err := v.typeNames(ctx, types)
	if err != nil {
		return out, err
	}
	name := v.names(ids)
	var moonIDs []int64
	for _, e := range extractions {
		moonIDs = append(moonIDs, e.MoonID)
	}
	moon, err := celestial(ctx, d.ref.MoonNames, "moon", moonIDs)
	if err != nil {
		return out, err
	}
	extractions, more := capped(extractions, corpDefaultRows)
	if more > 0 {
		v.note("%d more extractions are left out", more)
	}
	for _, e := range extractions {
		out.Extractions = append(out.Extractions, corpExtractionOut{name(e.StructureID), moon(e.MoonID), rfc3339(e.Started), rfc3339(e.Arrives), rfc3339(e.Decays), !e.Arrives.After(now)})
	}

	prices := v.prices()
	type miner struct {
		corpMinerOut
		ores map[int32]*corpOreOut
	}
	miners := map[int64]*miner{}
	ores, places := map[int32]*corpOreOut{}, map[int64]*corpPlaceMinedOut{}
	add := func(to map[int32]*corpOreOut, m esidata.CorpMined, value float64) {
		if to[m.TypeID] == nil {
			to[m.TypeID] = &corpOreOut{Ore: typeName(m.TypeID)}
		}
		to[m.TypeID].Quantity += m.Quantity
		to[m.TypeID].Value += value
	}
	for _, m := range mined { // newest first
		if !corpMatches(in.Miner, name(m.CharacterID)) {
			continue
		}
		value := prices[m.TypeID] * float64(m.Quantity)
		who := miners[m.CharacterID]
		if who == nil {
			who = &miner{corpMinerOut{Miner: name(m.CharacterID), LastDay: security.Sanitize(m.Day)}, map[int32]*corpOreOut{}}
			if m.CorporationID != v.id {
				who.Corporation = name(m.CorporationID)
			}
			miners[m.CharacterID] = who
		}
		who.Quantity, who.Value = who.Quantity+m.Quantity, who.Value+value
		add(who.ores, m, value)
		add(ores, m, value)
		if places[m.ObserverID] == nil {
			places[m.ObserverID] = &corpPlaceMinedOut{Structure: name(m.ObserverID)}
		}
		places[m.ObserverID].Quantity += m.Quantity
		places[m.ObserverID].Value += value
		out.Quantity, out.Value = out.Quantity+m.Quantity, out.Value+value
	}
	for _, m := range miners {
		m.Value = isk(m.Value)
		m.Ores, _ = capped(corpOres(m.ores), corpMaxOres)
		out.Miners = append(out.Miners, m.corpMinerOut)
	}
	slices.SortFunc(out.Miners, func(a, b corpMinerOut) int {
		return cmp.Or(cmp.Compare(b.Value, a.Value), cmp.Compare(b.Quantity, a.Quantity), cmp.Compare(a.Miner, b.Miner))
	})
	out.Miners, out.Omitted = capped(out.Miners, corpRows(in.Limit))
	out.ByOre, _ = capped(corpOres(ores), corpDefaultRows)
	for _, p := range places {
		p.Value = isk(p.Value)
		out.ByStructure = append(out.ByStructure, *p)
	}
	slices.SortFunc(out.ByStructure, func(a, b corpPlaceMinedOut) int {
		return cmp.Or(cmp.Compare(b.Value, a.Value), cmp.Compare(a.Structure, b.Structure))
	})
	out.ByStructure, _ = capped(out.ByStructure, corpDefaultRows)
	out.Value = isk(out.Value)
	out.corpHead, err = v.finish(ctx)
	return out, err
}

func corpOres(m map[int32]*corpOreOut) []corpOreOut {
	out := make([]corpOreOut, 0, len(m))
	for _, o := range m {
		o.Value = isk(o.Value)
		out = append(out, *o)
	}
	slices.SortFunc(out, func(a, b corpOreOut) int {
		return cmp.Or(cmp.Compare(b.Value, a.Value), cmp.Compare(b.Quantity, a.Quantity), cmp.Compare(a.Ore, b.Ore))
	})
	return out
}
