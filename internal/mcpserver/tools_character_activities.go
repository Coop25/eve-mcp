package mcpserver

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

// activitySections are what about can say, with the endpoints behind them.
var activitySections = []struct {
	name      string
	endpoints []string
}{
	{"research", []string{"research_agents"}},
	{"faction_warfare", []string{"faction_warfare"}},
	{"freelance_jobs", []string{"freelance_jobs"}},
	{"campaigns", []string{"campaigns"}},
	{"mercenary", []string{"mercenary_dens", "mercenary_operations"}},
	{"skins", []string{"skins", "skin_sales"}},
	{"medals", []string{"medals"}},
	{"access_lists", []string{"access_lists"}},
}

type activitiesIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	About      string `json:"about,omitempty" jsonschema:"only one of research, faction_warfare, freelance_jobs, campaigns, mercenary, skins, medals or access_lists, with more of it"`
}

type researchOut struct {
	Agent        string  `json:"agent"`
	Skill        string  `json:"skill"`
	Points       float64 `json:"points" jsonschema:"to spend on datacores now"`
	PointsPerDay float64 `json:"points_per_day"`
}

type warfareOut struct {
	Faction         string `json:"faction,omitempty" jsonschema:"absent when not enlisted now"`
	EnlistedOn      string `json:"enlisted_on,omitempty"`
	Rank            int    `json:"rank"`
	HighestRank     int    `json:"highest_rank"`
	Kills           int64  `json:"kills"`
	KillsLastWeek   int64  `json:"kills_last_week"`
	VictoryPoints   int64  `json:"victory_points"`
	VictoryLastWeek int64  `json:"victory_points_last_week"`
}

type freelanceOut struct {
	Name            string  `json:"name"`
	State           string  `json:"state"`
	Done            int64   `json:"done"`
	Wanted          int64   `json:"wanted"`
	Mine            *int64  `json:"my_contribution,omitempty"`
	MyState         string  `json:"my_state,omitempty"`
	RewardRemaining float64 `json:"reward_remaining,omitempty" jsonschema:"ISK"`
}

type campaignOut struct {
	Objective   string `json:"objective_id" jsonschema:"EVE's API has no name for it"`
	Campaign    string `json:"campaign_id"`
	Committed   bool   `json:"committed"`
	Contributed int64  `json:"contributed"`
	State       string `json:"state,omitempty"`
	Progress    *int64 `json:"progress,omitempty"`
	LastChange  string `json:"last_change"`
}

type denOut struct {
	Planet          string `json:"planet"`
	State           string `json:"state"`
	Development     string `json:"development"`
	Anarchy         string `json:"anarchy"`
	Infomorphs      int64  `json:"infomorphs"`
	ReinforcedUntil string `json:"reinforced_until,omitempty"`
}

type operationOut struct {
	Planet  string `json:"planet,omitempty"`
	State   string `json:"state"`
	Expires string `json:"expires"`
}

type skinOut struct {
	Name        string `json:"name"`
	Ship        string `json:"ship,omitempty"`
	Activated   bool   `json:"activated"`
	Unactivated int64  `json:"unactivated" jsonschema:"licenses not used yet"`
}

type skinSaleOut struct {
	Name     string  `json:"name"`
	Ship     string  `json:"ship,omitempty"`
	State    string  `json:"state"`
	Quantity int64   `json:"quantity"`
	ISK      float64 `json:"isk,omitempty"`
	PLEX     int64   `json:"plex,omitempty"`
	Expires  string  `json:"expires"`
}

type medalOut struct {
	Title       string `json:"title"`
	Corporation string `json:"corporation"`
	Reason      string `json:"reason,omitempty"`
	Date        string `json:"date"`
}

type accessListOut struct {
	Name     string   `json:"name"`
	Everyone bool     `json:"everyone"`
	Members  int      `json:"members"`
	Allowed  []string `json:"allowed,omitempty" jsonschema:"some of the members"`
	Blocked  []string `json:"blocked,omitempty"`
	Managers []string `json:"managers,omitempty"`
}

type characterActivities struct {
	Character      string          `json:"character"`
	Research       []researchOut   `json:"research,omitempty"`
	FactionWarfare *warfareOut     `json:"faction_warfare,omitempty"`
	FreelanceJobs  []freelanceOut  `json:"freelance_jobs,omitempty"`
	Campaigns      []campaignOut   `json:"campaigns,omitempty"`
	Dens           []denOut        `json:"mercenary_dens,omitempty"`
	Operations     []operationOut  `json:"mercenary_operations,omitempty"`
	Skins          []skinOut       `json:"skins,omitempty"`
	SkinSales      []skinSaleOut   `json:"skins_for_sale,omitempty"`
	Medals         []medalOut      `json:"medals,omitempty"`
	AccessLists    []accessListOut `json:"access_lists,omitempty" jsonschema:"those the character manages"`
	Omitted        int             `json:"omitted" jsonschema:"entries left out of all these lists; name one in about, or one character, for more"`
}

type activitiesOut struct {
	Characters []characterActivities `json:"characters"`
	Notes      charNotes             `json:"notes,omitempty" jsonschema:"what is missing and why"`
	DataAsOf   string                `json:"data_as_of"`
}

func (d *deps) getActivities(ctx context.Context, in activitiesIn) (activitiesOut, error) {
	out := activitiesOut{Characters: []characterActivities{}}
	about := strings.ToLower(strings.TrimSpace(in.About))
	var endpoints, known []string
	sections := 0
	for _, s := range activitySections {
		known = append(known, s.name)
		if about == "" || about == s.name {
			endpoints = append(endpoints, s.endpoints...)
			sections++
		}
	}
	if sections == 0 {
		return out, userErrorf("about has to be one of %s, or left out", strings.Join(known, ", "))
	}
	chars, err := d.resolve(ctx, in.Characters)
	if err != nil {
		return out, err
	}
	d.charFresh(ctx, chars, endpoints...)
	if out.DataAsOf, err = d.charAsOf(ctx, chars, endpoints...); err != nil {
		return out, err
	}
	limit := min(50, max(2, 200/(sections*max(1, len(chars)))))
	for _, c := range chars {
		a, err := d.activitiesOf(ctx, c, endpoints, limit, &out.Notes)
		if err != nil {
			return out, err
		}
		out.Characters = append(out.Characters, a)
	}
	return out, nil
}

// activityDoc is charDoc for an endpoint that was asked for, with a note when
// there is none.
func activityDoc[T any](ctx context.Context, d *deps, c store.Character, asked []string, endpoint string, notes *charNotes, errs *error) (v T) {
	if !slices.Contains(asked, endpoint) || *errs != nil {
		return v
	}
	v, err := charDoc[T](ctx, d, c, endpoint)
	*errs = notes.take(err)
	return v
}

func (d *deps) activitiesOf(ctx context.Context, c store.Character, asked []string, limit int, notes *charNotes) (characterActivities, error) {
	out := characterActivities{Character: security.Sanitize(c.Name)}
	var err error
	agents := first(activityDoc[[]esidata.ResearchAgent](ctx, d, c, asked, "research_agents", notes, &err), limit, &out.Omitted)
	warfare := activityDoc[esidata.FactionWarfare](ctx, d, c, asked, "faction_warfare", notes, &err)
	jobs := first(activityDoc[[]esidata.FreelanceJob](ctx, d, c, asked, "freelance_jobs", notes, &err), limit, &out.Omitted)
	campaigns := first(activityDoc[[]esidata.CampaignObjective](ctx, d, c, asked, "campaigns", notes, &err), limit, &out.Omitted)
	dens := activityDoc[[]esidata.MercenaryDen](ctx, d, c, asked, "mercenary_dens", notes, &err)
	operations := first(activityDoc[[]esidata.MercenaryOperation](ctx, d, c, asked, "mercenary_operations", notes, &err), limit, &out.Omitted)
	skins := activityDoc[[]esidata.Skin](ctx, d, c, asked, "skins", notes, &err)
	sales := activityDoc[[]esidata.SkinListing](ctx, d, c, asked, "skin_sales", notes, &err)
	medals := activityDoc[[]esidata.Medal](ctx, d, c, asked, "medals", notes, &err)
	lists := first(activityDoc[[]esidata.AccessList](ctx, d, c, asked, "access_lists", notes, &err), limit, &out.Omitted)
	if err != nil {
		return out, err
	}
	slices.SortStableFunc(skins, func(a, b esidata.Skin) int { return cmp.Compare(b.Unactivated, a.Unactivated) })
	slices.SortFunc(medals, func(a, b esidata.Medal) int { return b.Date.Compare(a.Date) })
	slices.SortStableFunc(sales, func(a, b esidata.SkinListing) int { // what is still for sale, then the newest
		return cmp.Or(corpFirst(a.State == "listed", b.State == "listed"), b.Created.Compare(a.Created))
	})
	sales = first(sales, limit, &out.Omitted)
	skins, medals = first(skins, limit, &out.Omitted), first(medals, limit, &out.Omitted)

	var types []int32
	ids := []int64{warfare.FactionID}
	for _, a := range agents {
		types, ids = append(types, a.SkillTypeID), append(ids, a.AgentID)
	}
	for _, s := range skins {
		types = append(types, s.ShipTypeID)
	}
	for _, s := range sales {
		types = append(types, s.ShipTypeID)
	}
	for _, m := range medals {
		ids = append(ids, m.CorporationID)
	}
	members := make([]accessMembers, len(lists))
	for i, l := range lists {
		members[i] = membersOf(l, limit)
		ids = slices.Concat(ids, members[i].allowed, members[i].blocked, members[i].managers)
	}
	typeName, err := typeNames(ctx, d.ref, types, func(id int32) int32 { return id })
	if err != nil {
		return out, err
	}
	ship := func(id int32) string {
		if id == 0 {
			return ""
		}
		return typeName(id)
	}
	name := d.charNames(ctx, c.ID, slices.DeleteFunc(ids, func(id int64) bool { return id == 0 }))
	names := func(ids []int64) (l []string) {
		for _, id := range ids {
			l = append(l, name(id))
		}
		return l
	}

	var planetIDs []int64
	for _, m := range dens {
		planetIDs = append(planetIDs, m.PlanetID)
	}
	planetName, err := celestial(ctx, d.ref.PlanetNames, "planet", planetIDs)
	if err != nil {
		return out, err
	}

	for _, a := range agents {
		days := max(0, d.now().Sub(a.Started).Hours()/24)
		out.Research = append(out.Research, researchOut{Agent: name(a.AgentID), Skill: typeName(a.SkillTypeID), Points: float64(int64(a.Remainder + a.PointsPerDay*days)), PointsPerDay: a.PointsPerDay})
	}
	if w := warfare; w.FactionID != 0 || w.Kills.Total > 0 || w.VictoryPoints.Total > 0 {
		out.FactionWarfare = &warfareOut{Faction: name(w.FactionID), EnlistedOn: timeText(w.EnlistedOn), Rank: w.CurrentRank, HighestRank: w.HighestRank,
			Kills: w.Kills.Total, KillsLastWeek: w.Kills.LastWeek, VictoryPoints: w.VictoryPoints.Total, VictoryLastWeek: w.VictoryPoints.LastWeek}
	}
	for _, j := range jobs {
		o := freelanceOut{Name: security.Sanitize(j.Name), State: security.Sanitize(j.State), Done: j.Progress.Current, Wanted: j.Progress.Desired}
		if j.Part != nil {
			o.Mine, o.MyState = &j.Part.Contributed, security.Sanitize(j.Part.State)
		}
		if j.Reward != nil {
			o.RewardRemaining = j.Reward.Remaining
		}
		out.FreelanceJobs = append(out.FreelanceJobs, o)
	}
	for _, o := range campaigns {
		co := campaignOut{Objective: security.Sanitize(o.ID), Campaign: security.Sanitize(o.CampaignID), Committed: o.Committed, Contributed: o.Contributed, LastChange: rfc3339(o.LastModified)}
		if o.Status != nil {
			co.State, co.Progress = security.Sanitize(o.Status.State), &o.Status.Progress
		}
		out.Campaigns = append(out.Campaigns, co)
	}
	planets := map[int64]string{} // by den
	for _, m := range dens {
		planets[m.ID] = planetName(m.PlanetID)
		o := denOut{Planet: planets[m.ID], State: security.Sanitize(m.State), Development: security.Sanitize(m.Evolution.Development.Level),
			Anarchy: security.Sanitize(m.Evolution.Anarchy.Level), Infomorphs: m.Infomorphs.Amount}
		if m.Reinforced != nil && m.Reinforced.End.After(d.now()) {
			o.ReinforcedUntil = rfc3339(m.Reinforced.End)
		}
		out.Dens = append(out.Dens, o)
	}
	for _, o := range operations {
		out.Operations = append(out.Operations, operationOut{Planet: planets[o.DenID], State: security.Sanitize(o.State), Expires: rfc3339(o.Expires)})
	}
	for _, s := range skins {
		out.Skins = append(out.Skins, skinOut{Name: cmp.Or(security.Sanitize(s.Name), "name not known yet"), Ship: ship(s.ShipTypeID), Activated: s.Activated, Unactivated: s.Unactivated})
	}
	for _, s := range sales {
		out.SkinSales = append(out.SkinSales, skinSaleOut{Name: cmp.Or(security.Sanitize(s.Name), "name not known yet"), Ship: ship(s.ShipTypeID), State: security.Sanitize(s.State),
			Quantity: s.Quantity, ISK: s.Price.ISK, PLEX: s.Price.PLEX, Expires: rfc3339(s.Expires)})
	}
	for _, m := range medals {
		out.Medals = append(out.Medals, medalOut{Title: security.Sanitize(m.Title), Corporation: name(m.CorporationID), Reason: security.Sanitize(m.Reason), Date: m.Date.UTC().Format(time.DateOnly)})
	}
	for i, l := range lists {
		m := members[i]
		out.AccessLists = append(out.AccessLists, accessListOut{Name: security.Sanitize(l.Name), Everyone: l.Membership.Everyone, Members: m.count,
			Allowed: names(m.allowed), Blocked: names(m.blocked), Managers: names(m.managers)})
	}
	return out, nil
}

type accessMembers struct {
	count                      int
	allowed, blocked, managers []int64
}

// membersOf sorts an access list's members, at most limit of each kind.
func membersOf(l esidata.AccessList, limit int) (m accessMembers) {
	put := func(id int64, access string) {
		m.count++
		to := &m.allowed
		switch access {
		case "Blocked":
			to = &m.blocked
		case "Manager", "Admin":
			to = &m.managers
		}
		if len(*to) < limit {
			*to = append(*to, id)
		}
	}
	for _, a := range l.Membership.Alliances {
		put(a.ID, a.Access)
	}
	for _, c := range l.Membership.Corporations {
		put(c.ID, c.Access)
	}
	for _, c := range l.Membership.Characters {
		put(c.ID, c.Access)
	}
	return m
}
