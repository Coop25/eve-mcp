package syncer

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	killmailKind = "killmail"
	// killsListed is how long EVE lists a kill, and some more.
	killsListed = 100 * 24 * time.Hour
	// newDetails is how many things one run asks about one by one.
	newDetails = 50
	// cursorPages of cursorSize are asked for of a list with a cursor.
	cursorPages = 5
	cursorSize  = 100
	// campaignsAsked is for how many objectives the state is asked for.
	campaignsAsked = 15
)

// characterEndpoints are clones, fittings, kills and other things about the character.
// Location, ship, online and fleet are not here: they are never stored.
var characterEndpoints = []Endpoint{
	{Name: "profile", Label: "Birthday and security status", Group: GroupCharacter, Every: 6 * time.Hour,
		Fetch: doc[esidata.Profile]("/characters/%d")},
	{Name: "corporation_history", Label: "Corporation history", Group: GroupCharacter, Every: 24 * time.Hour,
		Fetch: doc[[]esidata.CorporationStay]("/characters/%d/corporationhistory")},
	{Name: "remaps", Label: "Attribute remaps", Group: GroupCharacter, Scope: "esi-skills.read_skills.v1", Every: time.Hour,
		Fetch: doc[esidata.Remaps]("/characters/%d/attributes")},
	{Name: "clones", Label: "Clones", Group: GroupCharacter, Scope: "esi-clones.read_clones.v1", Every: time.Hour,
		Fetch: doc[esidata.Clones]("/characters/%d/clones")},
	{Name: "implants", Label: "Implants", Group: GroupCharacter, Scope: "esi-clones.read_implants.v1", Every: time.Hour,
		Fetch: doc[[]int32]("/characters/%d/implants")},
	{Name: "fatigue", Label: "Jump fatigue", Group: GroupCharacter, Scope: "esi-characters.read_fatigue.v1", Every: 30 * time.Minute,
		Fetch: doc[esidata.Fatigue]("/characters/%d/fatigue")},
	{Name: "fittings", Label: "Fittings", Group: GroupCharacter, Scope: "esi-fittings.read_fittings.v1", Every: time.Hour,
		Fetch: doc[[]esidata.Fitting]("/characters/%d/fittings")},
	{Name: "loyalty", Label: "Loyalty points", Group: GroupCharacter, Scope: "esi-characters.read_loyalty.v1", Every: time.Hour,
		Fetch: doc[[]esidata.LoyaltyPoints]("/characters/%d/loyalty/points")},
	{Name: "standings", Label: "Standings", Group: GroupCharacter, Scope: "esi-characters.read_standings.v1", Every: 2 * time.Hour,
		Fetch: doc[[]esidata.Standing]("/characters/%d/standings")},
	{Name: "medals", Label: "Medals", Group: GroupCharacter, Scope: "esi-characters.read_medals.v1", Every: 12 * time.Hour,
		Fetch: doc[[]esidata.Medal]("/characters/%d/medals")},
	{Name: "titles", Label: "Titles", Group: GroupCharacter, Scope: "esi-characters.read_titles.v1", Every: 6 * time.Hour,
		Fetch: doc[[]esidata.Title]("/characters/%d/titles")},
	{Name: "research_agents", Label: "Research agents", Group: GroupCharacter, Scope: "esi-characters.read_agents_research.v1", Every: 6 * time.Hour,
		Fetch: doc[[]esidata.ResearchAgent]("/characters/%d/agents_research")},
	{Name: "faction_warfare", Label: "Faction warfare", Group: GroupCharacter, Scope: "esi-characters.read_fw_stats.v1", Every: 12 * time.Hour,
		Fetch: doc[esidata.FactionWarfare]("/characters/%d/fw/stats")},
	{Name: "kills", Label: "Kills and losses", Group: GroupCharacter, Scope: "esi-killmails.read_killmails.v1", Every: 30 * time.Minute,
		Kinds: []string{killmailKind}, Fetch: fetchKills},
	{Name: "freelance_jobs", Label: "Freelance jobs", Group: GroupCharacter, Scope: "esi-characters.read_freelance_jobs.v1", Every: 30 * time.Minute,
		Fetch: fetchFreelanceJobs},
	{Name: "campaigns", Label: "Military campaigns", Group: GroupCharacter, Scope: "esi.activity.char:read", Every: time.Hour,
		Fetch: fetchCampaigns},
	{Name: "skins", Label: "SKINs", Group: GroupCharacter, Scope: "esi.cosmetic.char:read", Every: 6 * time.Hour,
		Fetch: fetchSkins},
	{Name: "skin_sales", Label: "SKINs for sale", Group: GroupCharacter, Scope: "esi.cosmetic.char:read", Every: 2 * time.Hour,
		Fetch: fetchSkinSales},
	{Name: "mercenary_dens", Label: "Mercenary dens", Group: GroupCharacter, Scope: "esi-structures.read_character.v1", Every: 2 * time.Hour,
		Fetch: fetchDens},
	{Name: "mercenary_operations", Label: "Mercenary operations", Group: GroupCharacter, Scope: "esi-activities.read_character.v1", Every: time.Hour,
		Fetch: fetchOperations},
	{Name: "access_lists", Label: "Access lists", Group: GroupCharacter, Scope: "esi-access.read_lists.v1", Every: 6 * time.Hour,
		Fetch: fetchAccessLists},
}

// detail requests one of many things. ok is false when EVE does not give this
// one; an error is about all of them.
func detail(ctx context.Context, f *Fetch, path string, out any) (ok bool, err error) {
	_, err = f.Get(ctx, path, out)
	var se *esi.StatusError
	if errors.As(err, &se) && se.Status >= 400 && se.Status < 500 && se.Status != 420 && se.Status != http.StatusTooManyRequests {
		return false, nil
	}
	return err == nil, err
}

// before is the document of the last time, empty when there is none.
func before[T any](ctx context.Context, f *Fetch) (v T, err error) {
	_, err = f.Store.Document(ctx, f.Char.ID, f.ep.Name, &v)
	if errors.Is(err, store.ErrNotFound) {
		err = nil
	}
	return v, err
}

// newest requests the newest entries of a list that has a cursor.
func newest[T any](ctx context.Context, f *Fetch, path, field string) (list []T, meta esi.Meta, err error) {
	cursor := "0"
	for range cursorPages {
		var page map[string]json.RawMessage
		m, err := f.Get(ctx, fmt.Sprintf("%s?limit=%d&before=%s", path, cursorSize, url.QueryEscape(cursor)), &page)
		if err != nil {
			return nil, m, err
		}
		if meta.Expires.IsZero() {
			meta = m
		}
		var entries []T
		var c struct {
			Before string `json:"before"`
		}
		for name, v := range map[string]any{field: &entries, "cursor": &c} {
			if raw := page[name]; raw != nil {
				if err := json.Unmarshal(raw, v); err != nil {
					return nil, meta, err
				}
			}
		}
		list = append(list, entries...)
		if len(entries) == 0 || c.Before == "" || c.Before == cursor {
			break
		}
		cursor = c.Before
	}
	meta.ETag = "" // of one page only
	return list, meta, nil
}

// fetchKills keeps every kill and loss EVE lists. Each is asked for once and
// stored at once, so that a run that is cut short was not in vain.
func fetchKills(ctx context.Context, f *Fetch) (esi.Meta, error) {
	refs, meta, err := Pages[esidata.KillRef](ctx, f, fmt.Sprintf("/characters/%d/killmails/recent", f.Char.ID))
	if err != nil {
		return meta, err
	}
	meta.ETag = ""
	have, err := f.Store.Records(ctx, f.Char.ID, killmailKind, f.Now.Add(-killsListed), 0)
	if err != nil {
		return meta, err
	}
	known := map[int64]bool{}
	for _, r := range have {
		known[r.ID] = true
	}
	slices.SortFunc(refs, func(a, b esidata.KillRef) int { return cmp.Compare(b.ID, a.ID) })
	asked := 0
	for _, r := range refs {
		if known[r.ID] {
			continue
		}
		known[r.ID] = true
		if asked++; asked > newDetails {
			break
		}
		var k esidata.Killmail
		ok, err := detail(ctx, f, fmt.Sprintf("/killmails/%d/%s", r.ID, url.PathEscape(r.Hash)), &k)
		if err != nil {
			return meta, err
		}
		if !ok {
			continue
		}
		records, err := recordsOf([]esidata.Killmail{k}, func(k esidata.Killmail) (int64, time.Time) { return r.ID, k.Time })
		if err != nil {
			return meta, err
		}
		if err := f.Record(ctx, killmailKind, records); err != nil {
			return meta, err
		}
	}
	return meta, nil
}

func fetchFreelanceJobs(ctx context.Context, f *Fetch) (esi.Meta, error) {
	path := fmt.Sprintf("/characters/%d/freelance-jobs", f.Char.ID)
	var l struct {
		Jobs []esidata.FreelanceJob `json:"freelance_jobs"`
	}
	meta, err := f.Get(ctx, path, &l)
	if err != nil {
		return meta, err
	}
	meta.ETag = ""
	for i := range l.Jobs[:min(len(l.Jobs), newDetails)] {
		var p esidata.FreelancePart
		ok, err := detail(ctx, f, path+"/"+url.PathEscape(l.Jobs[i].ID)+"/participation", &p)
		if err != nil {
			return meta, err
		}
		if ok {
			l.Jobs[i].Part = &p
		}
	}
	return meta, f.Put(ctx, l.Jobs)
}

func fetchCampaigns(ctx context.Context, f *Fetch) (esi.Meta, error) {
	list, meta, err := newest[esidata.CampaignObjective](ctx, f, fmt.Sprintf("/characters/%d/military-campaigns/objectives", f.Char.ID), "objectives")
	if err != nil {
		return meta, err
	}
	slices.SortFunc(list, func(a, b esidata.CampaignObjective) int { return b.LastModified.Compare(a.LastModified) })
	for i := range list[:min(len(list), campaignsAsked)] {
		o := &list[i]
		var s esidata.CampaignStatus
		ok, err := detail(ctx, f, "/military-campaigns/"+url.PathEscape(o.CampaignID)+"/objectives/"+url.PathEscape(o.ID), &s)
		if err != nil {
			return meta, err
		}
		if ok {
			o.Status = &s
		}
	}
	return meta, f.Put(ctx, list)
}

// designs asks for the designs of ids that are not in known yet.
func designs(ctx context.Context, f *Fetch, ids []string, known map[string]esidata.SkinDesign) error {
	asked := 0
	for _, id := range ids {
		if known[id].Name != "" {
			continue
		}
		if asked++; asked > newDetails {
			return nil // the others next time
		}
		var s esidata.SkinDesign
		if _, err := detail(ctx, f, "/cosmetics/skinr/"+url.PathEscape(id), &s); err != nil {
			return err
		}
		known[id] = s
	}
	return nil
}

func fetchSkins(ctx context.Context, f *Fetch) (esi.Meta, error) {
	var l struct {
		Skins []esidata.Skin `json:"licenses"`
	}
	meta, err := f.Get(ctx, fmt.Sprintf("/characters/%d/cosmetics/skinr", f.Char.ID), &l)
	if err != nil {
		return meta, err
	}
	meta.ETag = ""
	old, err := before[[]esidata.Skin](ctx, f)
	if err != nil {
		return meta, err
	}
	known := map[string]esidata.SkinDesign{}
	for _, s := range old {
		known[s.ID] = esidata.SkinDesign{Name: s.Name, ShipTypeID: s.ShipTypeID}
	}
	var ids []string
	for _, s := range l.Skins {
		ids = append(ids, s.ID)
	}
	if err := designs(ctx, f, ids, known); err != nil {
		return meta, err
	}
	for i, s := range l.Skins {
		l.Skins[i].Name, l.Skins[i].ShipTypeID = known[s.ID].Name, known[s.ID].ShipTypeID
	}
	return meta, f.Put(ctx, l.Skins)
}

func fetchSkinSales(ctx context.Context, f *Fetch) (esi.Meta, error) {
	list, meta, err := newest[esidata.SkinListing](ctx, f, fmt.Sprintf("/characters/%d/paragon-hub/skinr", f.Char.ID), "listings")
	if err != nil {
		return meta, err
	}
	old, err := before[[]esidata.SkinListing](ctx, f)
	if err != nil {
		return meta, err
	}
	known := map[string]esidata.SkinDesign{}
	for _, s := range old {
		known[s.SkinID] = esidata.SkinDesign{Name: s.Name, ShipTypeID: s.ShipTypeID}
	}
	var ids []string
	for _, s := range list {
		ids = append(ids, s.SkinID)
	}
	if err := designs(ctx, f, ids, known); err != nil {
		return meta, err
	}
	for i, s := range list {
		list[i].Name, list[i].ShipTypeID = known[s.SkinID].Name, known[s.SkinID].ShipTypeID
	}
	return meta, f.Put(ctx, list)
}

// fetchDens asks for few dens: EVE allows a character 15 such requests in 15
// minutes, and to have a handful of dens.
func fetchDens(ctx context.Context, f *Fetch) (esi.Meta, error) {
	path := fmt.Sprintf("/characters/%d/structures/mercenary-dens", f.Char.ID)
	var l struct {
		Dens []struct {
			ID       int64 `json:"id"`
			PlanetID int64 `json:"planet_id"`
		} `json:"mercenary_dens"`
	}
	meta, err := f.Get(ctx, path, &l)
	if err != nil {
		return meta, err
	}
	meta.ETag = ""
	old, err := before[[]esidata.MercenaryDen](ctx, f)
	if err != nil {
		return meta, err
	}
	planets := map[int64]string{}
	for _, d := range old {
		planets[d.PlanetID] = d.Planet
	}
	out := []esidata.MercenaryDen{}
	for _, d := range l.Dens[:min(len(l.Dens), 10)] {
		den := esidata.MercenaryDen{ID: d.ID, State: "Unspecified"}
		if _, err := detail(ctx, f, fmt.Sprintf("%s/%d", path, d.ID), &den); err != nil {
			return meta, err
		}
		den.PlanetID, den.Planet = d.PlanetID, planets[d.PlanetID]
		if den.Planet == "" {
			var p struct {
				Name string `json:"name"`
			}
			if _, err := detail(ctx, f, fmt.Sprintf("/universe/planets/%d", d.PlanetID), &p); err != nil {
				return meta, err
			}
			den.Planet = p.Name
		}
		out = append(out, den)
	}
	return meta, f.Put(ctx, out)
}

func fetchOperations(ctx context.Context, f *Fetch) (esi.Meta, error) {
	path := fmt.Sprintf("/characters/%d/mercenary-tactical-operations", f.Char.ID)
	var l struct {
		Operations []struct {
			ID string `json:"id"`
		} `json:"operations"`
	}
	meta, err := f.Get(ctx, path, &l)
	if err != nil {
		return meta, err
	}
	meta.ETag = ""
	out := []esidata.MercenaryOperation{}
	for _, o := range l.Operations[:min(len(l.Operations), 20)] {
		var op esidata.MercenaryOperation
		ok, err := detail(ctx, f, path+"/"+url.PathEscape(o.ID), &op)
		if err != nil {
			return meta, err
		}
		if ok {
			out = append(out, op)
		}
	}
	return meta, f.Put(ctx, out)
}

func fetchAccessLists(ctx context.Context, f *Fetch) (esi.Meta, error) {
	path := fmt.Sprintf("/characters/%d/access-lists", f.Char.ID)
	var l struct {
		Lists []struct {
			ID int64 `json:"id"`
		} `json:"access_lists"`
	}
	meta, err := f.Get(ctx, path, &l)
	if err != nil {
		return meta, err
	}
	meta.ETag = ""
	out := []esidata.AccessList{}
	for _, a := range l.Lists[:min(len(l.Lists), newDetails)] {
		var list esidata.AccessList
		ok, err := detail(ctx, f, fmt.Sprintf("%s/%d", path, a.ID), &list)
		if err != nil {
			return meta, err
		}
		if ok {
			out = append(out, list)
		}
	}
	return meta, f.Put(ctx, out)
}
