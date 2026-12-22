package syncer

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	// corpDivisions is how many wallets and hangars every corporation has.
	corpDivisions = 7
	// corpDetails is how many things one run asks EVE about one by one.
	corpDetails = 50
	// corpKillPages is less than EVE would list: its limit there is 30
	// tokens in 15 minutes, 2 a page.
	corpKillPages   = 5
	corpCursorPages = 10
	corpNamesAtOnce = 200
	officeType      = 27
)

// corpRoles are roles of which one is enough. A director can do everything.
func corpRoles(roles ...string) []string { return append(roles, "Director") }

// corporationEndpoints are the corporation.
var corporationEndpoints = []Endpoint{
	corpEndpoint(rolesDoc, "Roles", time.Hour, "esi-characters.read_corporation_roles.v1", nil, characterDoc[Roles]("/characters/%d/roles")),
	corpEndpoint("corp_info", "Corporation details", 6*time.Hour, "", nil, doc[esidata.CorpInfo]("/corporations/%d")),
	corpEndpoint("corp_divisions", "Division names", 6*time.Hour, "esi-corporations.read_divisions.v1", corpRoles(), doc[esidata.CorpDivisions]("/corporations/%d/divisions")),

	corpEndpoint("corp_wallets", "Corporation wallets", 15*time.Minute, "esi-wallet.read_corporation_wallets.v1", corpRoles("Accountant", "Junior_Accountant"),
		doc[[]esidata.CorpWallet]("/corporations/%d/wallets")),
	corpEndpoint("corp_journal", "Corporation wallet journal", time.Hour, "esi-wallet.read_corporation_wallets.v1", corpRoles("Accountant", "Junior_Accountant"),
		eachDivision(corpJournal), CorpDivisionKinds("corp_journal")...),
	corpEndpoint("corp_transactions", "Corporation market transactions", time.Hour, "esi-wallet.read_corporation_wallets.v1", corpRoles("Accountant", "Junior_Accountant"),
		eachDivision(corpTransactions), CorpDivisionKinds("corp_transactions")...),
	corpEndpoint("corp_shareholders", "Shareholders", 24*time.Hour, "esi-wallet.read_corporation_wallets.v1", corpRoles(),
		pagedDoc[esidata.CorpShareholder]("/corporations/%d/shareholders")),

	corpEndpoint("corp_assets", "Corporation assets", 6*time.Hour, "esi-assets.read_corporation_assets.v1", corpRoles(), corpAssets),
	corpEndpoint("corp_container_logs", "Container logs", 2*time.Hour, "esi-corporations.read_container_logs.v1", corpRoles(),
		history("/corporations/%d/containers/logs", "corp_container_logs", func(e esidata.CorpContainerLog) (int64, time.Time) { return corpHash(e), e.Time }), "corp_container_logs"),

	corpEndpoint("corp_orders", "Corporation market orders", 30*time.Minute, "esi-markets.read_corporation_orders.v1", corpRoles("Accountant", "Trader"),
		pagedDoc[esidata.CorpOrder]("/corporations/%d/orders")),
	corpEndpoint("corp_order_history", "Corporation order history", 6*time.Hour, "esi-markets.read_corporation_orders.v1", corpRoles("Accountant", "Trader"),
		history("/corporations/%d/orders/history", "corp_order_history", func(e esidata.CorpOrder) (int64, time.Time) { return e.ID, e.Issued }), "corp_order_history"),
	corpEndpoint("corp_contracts", "Corporation contracts", 30*time.Minute, "esi-contracts.read_corporation_contracts.v1", nil, corpContracts,
		"corp_contracts", "corp_contract_items"),

	corpEndpoint("corp_jobs", "Corporation industry jobs", 30*time.Minute, "esi-industry.read_corporation_jobs.v1", corpRoles("Factory_Manager"),
		history("/corporations/%d/industry/jobs?include_completed=true", "corp_jobs", func(e esidata.CorpJob) (int64, time.Time) { return e.ID, e.Start }), "corp_jobs"),
	corpEndpoint("corp_blueprints", "Corporation blueprints", 12*time.Hour, "esi-corporations.read_blueprints.v1", corpRoles(),
		pagedDoc[esidata.CorpBlueprint]("/corporations/%d/blueprints")),
	corpEndpoint("corp_facilities", "Industry facilities", 12*time.Hour, "esi-corporations.read_facilities.v1", corpRoles("Factory_Manager"),
		doc[[]esidata.CorpFacility]("/corporations/%d/facilities")),

	corpEndpoint("corp_structures", "Structures", time.Hour, "esi-corporations.read_structures.v1", corpRoles("Station_Manager"),
		pagedDoc[esidata.CorpStructure]("/corporations/%d/structures")),
	corpEndpoint("corp_starbases", "Starbases", 2*time.Hour, "esi-corporations.read_starbases.v1", corpRoles(), corpStarbases),
	corpEndpoint("corp_customs_offices", "Customs offices", 6*time.Hour, "esi-planets.read_customs_offices.v1", corpRoles(),
		pagedDoc[esidata.CorpCustomsOffice]("/corporations/%d/customs_offices")),
	corpEndpoint("corp_skyhooks", "Skyhooks", 2*time.Hour, "esi-structures.read_corporation.v1", corpRoles("Station_Manager"), corpSkyhooks),
	corpEndpoint("corp_sov_hubs", "Sovereignty hubs", 2*time.Hour, "esi-structures.read_corporation.v1", corpRoles("Station_Manager"), corpSovHubs),

	corpEndpoint("corp_extractions", "Moon extractions", time.Hour, "esi-industry.read_corporation_mining.v1", corpRoles("Station_Manager"), corpExtractions),
	corpEndpoint("corp_mining", "Corporation mining", 3*time.Hour, "esi-industry.read_corporation_mining.v1", corpRoles("Accountant"), corpMining, "corp_mining"),

	corpEndpoint("corp_members", "Members", 6*time.Hour, "esi-corporations.read_corporation_membership.v1", nil, doc[[]int64]("/corporations/%d/members")),
	corpEndpoint("corp_member_tracking", "Members' last logins", 2*time.Hour, "esi-corporations.track_members.v1", corpRoles(),
		doc[[]esidata.CorpMember]("/corporations/%d/membertracking")),
	corpEndpoint("corp_member_titles", "Members' titles", 12*time.Hour, "esi-corporations.read_titles.v1", corpRoles(),
		doc[[]esidata.CorpMemberTitles]("/corporations/%d/members/titles")),
	corpEndpoint("corp_titles", "Titles", 12*time.Hour, "esi-corporations.read_titles.v1", corpRoles(), doc[[]esidata.CorpTitle]("/corporations/%d/titles")),
	corpEndpoint("corp_member_roles", "Members' roles", 12*time.Hour, "esi-corporations.read_corporation_membership.v1", corpRoles("Personnel_Manager"),
		doc[[]esidata.CorpMemberRoles]("/corporations/%d/roles")),
	corpEndpoint("corp_medals", "Medals", 24*time.Hour, "esi-corporations.read_medals.v1", nil, pagedDoc[esidata.CorpMedal]("/corporations/%d/medals")),
	corpEndpoint("corp_medals_issued", "Medals given", 24*time.Hour, "esi-corporations.read_medals.v1", corpRoles(),
		pagedDoc[esidata.CorpMedalIssued]("/corporations/%d/medals/issued")),

	corpEndpoint("corp_kills", "Corporation kills and losses", 30*time.Minute, "esi-killmails.read_corporation_killmails.v1", corpRoles(), corpKills, "corp_kills"),
	corpEndpoint("corp_warfare", "Faction warfare", 24*time.Hour, "esi-corporations.read_fw_stats.v1", nil, doc[esidata.CorpWarfare]("/corporations/%d/fw/stats")),
	corpEndpoint("corp_standings", "Corporation standings", 12*time.Hour, "esi-corporations.read_standings.v1", nil,
		pagedDoc[esidata.CorpStanding]("/corporations/%d/standings")),
	corpEndpoint("corp_contacts", "Corporation contacts", 6*time.Hour, "esi-corporations.read_contacts.v1", nil,
		pagedDoc[esidata.CorpContact]("/corporations/%d/contacts")),
	corpEndpoint("corp_projects", "Projects", time.Hour, "esi-corporations.read_projects.v1", nil, corpProjects("/corporations/%d/projects")),
	corpEndpoint("corp_freelance_jobs", "Freelance jobs", time.Hour, "esi-corporations.read_freelance_jobs.v1", corpRoles("Project_Manager"),
		corpProjects("/corporations/%d/freelance-jobs")),
}

func corpEndpoint(name, label string, every time.Duration, scope string, roles []string, fetch func(context.Context, *Fetch) (esi.Meta, error), kinds ...string) Endpoint {
	return Endpoint{Name: name, Label: label, Group: GroupCorporation, Option: perms.Corporation, Scope: scope, Roles: roles, Every: every, Kinds: kinds, Fetch: fetch}
}

// CorpDivisionKinds are the kinds of records an endpoint about wallets has:
// one for each division, 1 to 7, since both sides of a transfer between two of
// them have the same ID.
func CorpDivisionKinds(endpoint string) []string {
	out := make([]string, corpDivisions)
	for i := range out {
		out[i] = fmt.Sprintf("%s_%d", endpoint, i+1)
	}
	return out
}

// corpSkips reports whether an error is about one thing only, so that the
// others can still be asked for.
func corpSkips(err error) bool {
	var se *esi.StatusError
	return errors.As(err, &se) && (se.Status == http.StatusForbidden || se.Status == http.StatusNotFound)
}

// corpHash is an ID for what EVE gives none.
func corpHash(v any) int64 {
	b, _ := json.Marshal(v) // plain structs
	h := sha256.Sum256(b)
	return int64(binary.BigEndian.Uint64(h[:8]) >> 1)
}

// corpUnknown returns the first n of ids that have no record yet.
func corpUnknown(ctx context.Context, f *Fetch, kind string, ids []int64, n int) (out []int64, err error) {
	for _, id := range ids {
		if len(out) == n {
			break
		}
		if _, err := f.Store.Record(ctx, f.Char.ID, kind, id); errors.Is(err, store.ErrNotFound) {
			out = append(out, id)
		} else if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// eachDivision runs fetch for one wallet after the other. It fails when none
// could be read.
func eachDivision(fetch func(ctx context.Context, f *Fetch, division int) (esi.Meta, error)) func(context.Context, *Fetch) (esi.Meta, error) {
	return func(ctx context.Context, f *Fetch) (meta esi.Meta, err error) {
		var refused error
		done := false
		for i := range corpDivisions {
			m, err := fetch(ctx, f, i+1)
			if corpSkips(err) {
				refused = err
				continue
			}
			if err != nil {
				return m, err
			}
			meta, done = m, true
		}
		if !done {
			return meta, refused
		}
		meta.ETag = ""
		return meta, nil
	}
}

func corpJournal(ctx context.Context, f *Fetch, division int) (esi.Meta, error) {
	list, meta, err := Pages[esidata.CorpJournalEntry](ctx, f, fmt.Sprintf("/corporations/%d/wallets/%d/journal", f.Owner(), division))
	if err != nil {
		return meta, err
	}
	records, err := recordsOf(list, func(e esidata.CorpJournalEntry) (int64, time.Time) { return e.ID, e.Date })
	if err != nil {
		return meta, err
	}
	return meta, f.Record(ctx, f.ep.Kinds[division-1], records)
}

// corpTransactions goes back until it meets what is stored. It stores all at
// the end, so that a failure leaves no gap.
func corpTransactions(ctx context.Context, f *Fetch, division int) (meta esi.Meta, err error) {
	kind := f.ep.Kinds[division-1]
	path := fmt.Sprintf("/corporations/%d/wallets/%d/transactions", f.Owner(), division)
	var all []store.Record
	for i := range corpCursorPages {
		var list []esidata.CorpTransaction
		m, err := f.Get(ctx, path, &list)
		if err != nil {
			return m, err
		}
		if i == 0 {
			meta = m
		}
		if len(list) == 0 {
			break
		}
		records, err := recordsOf(list, func(e esidata.CorpTransaction) (int64, time.Time) { return e.ID, e.Date })
		if err != nil {
			return meta, err
		}
		all = append(all, records...)
		ids := make([]int64, len(list))
		for i, e := range list {
			ids[i] = e.ID
		}
		fresh, err := corpUnknown(ctx, f, kind, ids, len(ids))
		if err != nil {
			return meta, err
		}
		if len(fresh) < len(ids) {
			break
		}
		path = fmt.Sprintf("/corporations/%d/wallets/%d/transactions?from_id=%d", f.Owner(), division, slices.Min(ids))
	}
	return meta, f.Record(ctx, kind, all)
}

func corpAssets(ctx context.Context, f *Fetch) (esi.Meta, error) {
	items, meta, err := Pages[esidata.CorpAsset](ctx, f, fmt.Sprintf("/corporations/%d/assets", f.Owner()))
	if err != nil {
		return meta, err
	}
	meta.ETag = ""
	out := esidata.CorpAssets{Items: items, Names: map[int64]string{}}
	holds := map[int64]bool{}
	for _, a := range items {
		holds[a.LocationID] = true
	}
	var named []int64 // ships and containers with something in them
	for _, a := range items {
		if a.Singleton && a.TypeID != officeType && holds[a.ItemID] {
			named = append(named, a.ItemID)
		}
	}
	slices.Sort(named)
	for ids := range slices.Chunk(slices.Compact(named), corpNamesAtOnce) {
		var names []esidata.CorpItemName
		_, err := f.Post(ctx, fmt.Sprintf("/corporations/%d/assets/names", f.Owner()), ids, &names)
		var se *esi.StatusError
		if errors.As(err, &se) && se.Status < 500 {
			continue // the assets are worth more than names
		}
		if err != nil {
			return meta, err
		}
		for _, n := range names {
			if n.Name != "" && n.Name != "None" {
				out.Names[n.ItemID] = n.Name
			}
		}
	}
	return meta, f.Put(ctx, out)
}

// corpContracts keeps every contract, and what is in it, which is asked for
// once.
func corpContracts(ctx context.Context, f *Fetch) (esi.Meta, error) {
	list, meta, err := Pages[esidata.CorpContract](ctx, f, fmt.Sprintf("/corporations/%d/contracts", f.Owner()))
	if err != nil {
		return meta, err
	}
	meta.ETag = ""
	records, err := recordsOf(list, func(c esidata.CorpContract) (int64, time.Time) { return c.ID, c.Issued })
	if err != nil {
		return meta, err
	}
	if err := f.Record(ctx, "corp_contracts", records); err != nil {
		return meta, err
	}
	issued := map[int64]time.Time{}
	var ids []int64
	for _, c := range list {
		if (c.Type == "item_exchange" || c.Type == "auction") && c.Status != "deleted" {
			issued[c.ID] = c.Issued
			ids = append(ids, c.ID)
		}
	}
	slices.SortFunc(ids, func(a, b int64) int { return issued[b].Compare(issued[a]) })
	if ids, err = corpUnknown(ctx, f, "corp_contract_items", slices.Compact(ids), corpDetails); err != nil {
		return meta, err
	}
	for _, id := range ids {
		items := []esidata.CorpContractItem{}
		_, err := f.Get(ctx, fmt.Sprintf("/corporations/%d/contracts/%d/items", f.Owner(), id), &items)
		var se *esi.StatusError
		if gone := errors.As(err, &se) && se.Status == http.StatusNotFound; corpSkips(err) && !gone {
			continue
		} else if err != nil && !gone {
			return meta, err
		}
		b, err := json.Marshal(items)
		if err != nil {
			return meta, err
		}
		if err := f.Record(ctx, "corp_contract_items", []store.Record{{ID: id, At: issued[id], Body: b}}); err != nil {
			return meta, err
		}
	}
	return meta, nil
}

// corpCelestials are the names of moons or planets. EVE's list of names does
// not have them, so each is asked for once.
func corpCelestials(ctx context.Context, f *Fetch, kind string, ids []int64) (map[int64]string, error) {
	slices.Sort(ids)
	ids = slices.DeleteFunc(slices.Compact(ids), func(id int64) bool { return id == 0 })
	have, err := f.Store.Names(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := map[int64]string{}
	asked := 0
	for _, id := range ids {
		if out[id] = have[id].Name; out[id] != "" || asked == corpDetails {
			continue
		}
		asked++
		var v struct {
			Name     string `json:"name"`
			SystemID int64  `json:"system_id"`
		}
		if _, err := f.w.Public(ctx, "", fmt.Sprintf("/universe/%ss/%d", kind, id), nil, &v); corpSkips(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		if err := f.Store.PutNames(ctx, []store.Name{{ID: id, Name: v.Name, Category: kind, SystemID: v.SystemID, UpdatedAt: f.Now}}); err != nil {
			return nil, err
		}
		out[id] = v.Name
	}
	return out, nil
}

func corpExtractions(ctx context.Context, f *Fetch) (esi.Meta, error) {
	list, meta, err := Pages[esidata.CorpExtraction](ctx, f, fmt.Sprintf("/corporation/%d/mining/extractions", f.Owner()))
	if err != nil {
		return meta, err
	}
	meta.ETag = ""
	var ids []int64
	for _, e := range list {
		ids = append(ids, e.MoonID)
	}
	moons, err := corpCelestials(ctx, f, "moon", ids)
	if err != nil {
		return meta, err
	}
	for i := range list {
		list[i].Moon = moons[list[i].MoonID]
	}
	return meta, f.Put(ctx, list)
}

func corpStarbases(ctx context.Context, f *Fetch) (esi.Meta, error) {
	list, meta, err := Pages[esidata.CorpStarbase](ctx, f, fmt.Sprintf("/corporations/%d/starbases", f.Owner()))
	if err != nil {
		return meta, err
	}
	meta.ETag = ""
	var ids []int64
	for _, s := range list {
		ids = append(ids, s.MoonID)
	}
	moons, err := corpCelestials(ctx, f, "moon", ids)
	if err != nil {
		return meta, err
	}
	for i := range list {
		s := &list[i]
		s.Moon = moons[s.MoonID]
		if i >= corpDetails {
			continue
		}
		var d struct {
			Fuels []esidata.CorpQuantity `json:"fuels"`
		}
		if _, err := f.Get(ctx, fmt.Sprintf("/corporations/%d/starbases/%d?system_id=%d", f.Owner(), s.ID, s.SystemID), &d); err != nil && !corpSkips(err) {
			return meta, err
		}
		s.Fuels = d.Fuels
	}
	return meta, f.Put(ctx, list)
}

func corpSkyhooks(ctx context.Context, f *Fetch) (esi.Meta, error) {
	var l struct {
		Skyhooks []esidata.CorpSkyhook `json:"skyhooks"`
	}
	path := fmt.Sprintf("/corporations/%d/structures/skyhooks", f.Owner())
	meta, err := f.Get(ctx, path, &l)
	if err != nil {
		return meta, err
	}
	meta.ETag = ""
	var ids []int64
	for _, s := range l.Skyhooks {
		ids = append(ids, s.PlanetID)
	}
	planets, err := corpCelestials(ctx, f, "planet", ids)
	if err != nil {
		return meta, err
	}
	for i := range l.Skyhooks {
		s := &l.Skyhooks[i]
		if i < corpDetails {
			if _, err := f.Get(ctx, fmt.Sprintf("%s/%d", path, s.ID), s); err != nil && !corpSkips(err) {
				return meta, err
			}
		}
		s.Planet = planets[s.PlanetID]
	}
	return meta, f.Put(ctx, l.Skyhooks)
}

func corpSovHubs(ctx context.Context, f *Fetch) (esi.Meta, error) {
	var l struct {
		Hubs []esidata.CorpSovHub `json:"sovereignty_hubs"`
	}
	path := fmt.Sprintf("/corporations/%d/structures/sovereignty-hubs", f.Owner())
	meta, err := f.Get(ctx, path, &l)
	if err != nil {
		return meta, err
	}
	meta.ETag = ""
	for i := range l.Hubs {
		if i >= corpDetails {
			break
		}
		if _, err := f.Get(ctx, fmt.Sprintf("%s/%d", path, l.Hubs[i].ID), &l.Hubs[i]); err != nil && !corpSkips(err) {
			return meta, err
		}
	}
	return meta, f.Put(ctx, l.Hubs)
}

// corpMining keeps what each observer saw. The amount of a day still grows, so
// it is not part of the ID.
func corpMining(ctx context.Context, f *Fetch) (esi.Meta, error) {
	observers, meta, err := Pages[esidata.CorpObserver](ctx, f, fmt.Sprintf("/corporation/%d/mining/observers", f.Owner()))
	if err != nil {
		return meta, err
	}
	meta.ETag = ""
	slices.SortFunc(observers, func(a, b esidata.CorpObserver) int { // newest first
		switch {
		case a.Updated > b.Updated:
			return -1
		case a.Updated < b.Updated:
			return 1
		}
		return 0
	})
	for _, o := range observers[:min(len(observers), corpDetails)] {
		list, _, err := Pages[esidata.CorpMined](ctx, f, fmt.Sprintf("/corporation/%d/mining/observers/%d", f.Owner(), o.ID))
		if corpSkips(err) {
			continue
		}
		if err != nil {
			return meta, err
		}
		for i := range list {
			list[i].ObserverID = o.ID
		}
		records, err := recordsOf(list, func(m esidata.CorpMined) (int64, time.Time) {
			day, _ := time.Parse(time.DateOnly, m.Day)
			m.Quantity = 0
			return corpHash(m), day
		})
		if err != nil {
			return meta, err
		}
		if err := f.Record(ctx, "corp_mining", records); err != nil {
			return meta, err
		}
	}
	return meta, nil
}

// corpKills asks for the details of kills that are not stored, newest first.
func corpKills(ctx context.Context, f *Fetch) (meta esi.Meta, err error) {
	hashes := map[int64]string{}
	var ids []int64
	for page := 1; page <= corpKillPages; page++ {
		var refs []esidata.CorpKillRef
		m, err := f.Get(ctx, fmt.Sprintf("/corporations/%d/killmails/recent?page=%d", f.Owner(), page), &refs)
		if page > 1 && corpSkips(err) {
			break
		}
		if err != nil {
			return m, err
		}
		if page == 1 {
			meta = m
		}
		for _, r := range refs {
			if hashes[r.ID] == "" {
				ids = append(ids, r.ID)
			}
			hashes[r.ID] = r.Hash
		}
		if page >= m.Pages {
			break
		}
	}
	meta.ETag = ""
	slices.Sort(ids)
	slices.Reverse(ids)
	if ids, err = corpUnknown(ctx, f, "corp_kills", ids, corpDetails); err != nil {
		return meta, err
	}
	for _, id := range ids {
		var k esidata.CorpKill
		if _, err := f.w.Public(ctx, "", fmt.Sprintf("/killmails/%d/%s", id, hashes[id]), nil, &k); corpSkips(err) {
			continue
		} else if err != nil {
			return meta, err
		}
		k.AttackerCount = len(k.Attackers)
		k.Attackers = slices.DeleteFunc(k.Attackers, func(a esidata.CorpAttacker) bool { return !a.FinalBlow && a.CorporationID != f.Owner() })
		records, err := recordsOf([]esidata.CorpKill{k}, func(k esidata.CorpKill) (int64, time.Time) { return id, k.Time })
		if err != nil {
			return meta, err
		}
		if err := f.Record(ctx, "corp_kills", records); err != nil {
			return meta, err
		}
	}
	return meta, nil
}

// corpProjects stores a list that EVE gives by cursor, newest first.
func corpProjects(path string) func(context.Context, *Fetch) (esi.Meta, error) {
	return func(ctx context.Context, f *Fetch) (meta esi.Meta, err error) {
		all := []esidata.CorpProject{}
		seen := map[string]bool{}
		before := "0"
		for i := range corpCursorPages {
			var l struct {
				Cursor struct {
					Before string `json:"before"`
				} `json:"cursor"`
				Projects  []esidata.CorpProject `json:"projects"`
				Freelance []esidata.CorpProject `json:"freelance_jobs"`
			}
			m, err := f.Get(ctx, fmt.Sprintf(path, f.Owner())+"?limit=100&before="+url.QueryEscape(before), &l)
			if err != nil {
				return m, err
			}
			if i == 0 {
				meta = m
			}
			list := append(l.Projects, l.Freelance...)
			for _, p := range list {
				if !seen[p.ID] && p.State != "Deleted" {
					all = append(all, p)
				}
				seen[p.ID] = true
			}
			if len(list) == 0 || l.Cursor.Before == "" || l.Cursor.Before == before {
				break
			}
			before = l.Cursor.Before
		}
		meta.ETag = ""
		return meta, f.Put(ctx, all)
	}
}
