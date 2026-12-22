package mcpserver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

const (
	corpDefaultRows = 50
	corpMaxRows     = 200
	corpDefaultDays = 30
	corpMaxDays     = 365
	// corpSlowPace is from which pace on an endpoint is too big to be fetched
	// for a question before its time.
	corpSlowPace = 2 * time.Hour
)

// corporationTools are about the corporation.
func (d *deps) corporationTools() []tool {
	tools := []tool{
		newTool("get_corp_overview", "Get my corporation at a glance: members, tax, wallet total, structures that need attention, my characters' roles, and which corporation data is available or which role is missing for it. "+
			"With include also contacts, standings, medals, warfare, projects, freelance_jobs or shareholders. Start here for questions about the corporation.",
			Public, guarded(d, "get_corp_overview", d.corpOverview)),
		newTool("get_corp_wallets", "Get my corporation's wallet balances by division, its income and spending by type over some days, and recent journal entries, optionally filtered.",
			Public, guarded(d, "get_corp_wallets", d.corpWallets)),
		newTool("search_corp_assets", "Search what my corporation owns by item, location or hangar division, with quantities and estimated value; says in which container or ship things are. With container_log also who last moved what in audit log containers.",
			Public, guarded(d, "search_corp_assets", d.corpSearchAssets)),
		newTool("get_corp_structures", "Get my corporation's structures with fuel left, reinforcement timers and services, and its starbases, customs offices, skyhooks and sovereignty hubs. What is urgent comes first.",
			Public, guarded(d, "get_corp_structures", d.corpStructures)),
		newTool("get_corp_industry", "Get my corporation's industry jobs, running or finished, its blueprints with research levels, and its facilities.",
			Public, guarded(d, "get_corp_industry", d.corpIndustry)),
		newTool("get_corp_market_and_contracts", "Get my corporation's open market orders, what it bought and sold over some days, and its contracts with what is in them.",
			Public, guarded(d, "get_corp_market_and_contracts", d.corpMarket)),
		newTool("get_corp_members", "List my corporation's members with titles, roles and last login; can show only those who have been away for some days, or have a certain title or role.",
			Public, guarded(d, "get_corp_members", d.corpMembers)),
		newTool("get_corp_mining", "Get the moon extractions coming up at my corporation's refineries, and who mined what there over some days, with estimated value.",
			Public, guarded(d, "get_corp_mining", d.corpMining)),
		newTool("get_corp_kills", "Get my corporation's kills and losses over some days, with ships, pilots and estimated value.",
			Public, guarded(d, "get_corp_kills", d.corpKills)),
	}
	for i := range tools {
		tools[i] = tools[i].needs(perms.Corporation)
	}
	return tools
}

// corpHead begins every answer.
type corpHead struct {
	Corporation string   `json:"corporation"`
	DataAsOf    string   `json:"data_as_of" jsonschema:"age of the oldest data used, or never"`
	Notes       []string `json:"notes" jsonschema:"what is missing and why"`
}

// corpView is one corporation as the user's characters in it see it. All its
// data is that corporation's: finish makes sure.
type corpView struct {
	d     *deps
	id    int64
	name  string
	chars []store.Character
	notes []string
	asOf  time.Time

	fresh context.Context // for requests to EVE: ends with the budget
	stop  context.CancelFunc
}

// openCorp finds the corporation an argument means and brings these endpoints
// of it up to date. The caller calls stop.
func (d *deps) openCorp(ctx context.Context, arg string, endpoints ...string) (*corpView, error) {
	v := &corpView{d: d, notes: []string{}}
	v.fresh, v.stop = context.WithTimeout(ctx, refreshBudget)
	err := v.open(ctx, arg)
	if err == nil {
		err = v.refresh(ctx, endpoints)
	}
	if err != nil {
		v.stop()
		return nil, err
	}
	return v, nil
}

func (v *corpView) open(ctx context.Context, arg string) error {
	with := func() (out []store.Character, err error) {
		all, err := v.d.st.ListCharacters(ctx)
		return slices.DeleteFunc(all, func(c store.Character) bool { return !perms.On(c, perms.Corporation) }), err
	}
	chars, err := with()
	if err != nil {
		return err
	}
	if len(chars) == 0 {
		return userError("no character has corporation data turned on; its user can do that on the eve-mcp panel")
	}
	v.d.refreshAll(v.fresh, chars, "affiliation", "roles")
	if chars, err = with(); err != nil {
		return err
	}
	info, _ := syncer.Find("corp_info")
	chars = slices.DeleteFunc(chars, func(c store.Character) bool { return !syncer.Applies(ctx, v.d.st, c, info) })
	if len(chars) == 0 {
		return userError("none of the characters with corporation data turned on is known to be in a player corporation")
	}
	var names []string
	var ids []int64
	arg = strings.TrimSpace(arg)
	for _, c := range chars {
		if slices.Contains(ids, c.CorporationID) {
			continue
		}
		ids = append(ids, c.CorporationID)
		names = append(names, security.Sanitize(c.CorporationName))
		if arg == "" || strings.EqualFold(arg, c.CorporationName) || strings.EqualFold(arg, names[len(names)-1]) {
			v.id, v.name = c.CorporationID, names[len(names)-1]
		}
	}
	switch {
	case v.id == 0:
		return userErrorf("unknown corporation %q; known: %s", security.Sanitize(arg), strings.Join(names, ", "))
	case arg == "" && len(ids) > 1:
		return userErrorf("name one corporation; my characters are in: %s", strings.Join(names, ", "))
	}
	v.chars = slices.DeleteFunc(chars, func(c store.Character) bool { return c.CorporationID != v.id })
	return nil
}

// corpHolder is a character that may see one kind of data.
type corpHolder struct {
	store.Character
	state store.SyncState
}

// holders are the characters that may see an endpoint's data now, the one with
// the newest first.
func (v *corpView) holders(ctx context.Context, ep syncer.Endpoint) (out []corpHolder, err error) {
	for _, c := range v.chars {
		if !syncer.Applies(ctx, v.d.st, c, ep) {
			continue
		}
		st, _, err := v.d.st.GetSyncState(ctx, c.ID, ep.Name)
		if err != nil {
			return nil, err
		}
		out = append(out, corpHolder{c, st})
	}
	slices.SortStableFunc(out, func(a, b corpHolder) int { return b.state.LastOK.Compare(a.state.LastOK) })
	return out, nil
}

// refresh asks for newer data with one character for each endpoint, so that
// EVE isn't asked the same twice.
func (v *corpView) refresh(ctx context.Context, endpoints []string) error {
	var g errgroup.Group
	g.SetLimit(refreshAtOnce)
	for _, name := range endpoints {
		ep, _ := syncer.Find(name)
		holders, err := v.holders(ctx, ep)
		if err != nil {
			return errors.Join(err, g.Wait())
		}
		if len(holders) == 0 {
			continue
		}
		h := holders[0]
		if ep.Every >= corpSlowPace && !h.state.LastOK.IsZero() && v.d.now().Before(syncer.NextDue(ep, h.state)) {
			continue
		}
		g.Go(func() error {
			_ = v.d.esi.EnsureFresh(v.fresh, h.ID, name) // data_as_of tells
			return nil
		})
	}
	return g.Wait()
}

func (v *corpView) note(format string, args ...any) {
	if s := fmt.Sprintf(format, args...); !slices.Contains(v.notes, s) {
		v.notes = append(v.notes, s)
	}
}

func (v *corpView) used(at time.Time) {
	if v.asOf.IsZero() || at.Before(v.asOf) {
		v.asOf = at
	}
}

// why says why none of the characters has an endpoint's data.
func (v *corpView) why(ctx context.Context, ep syncer.Endpoint) string {
	var able, granted, known bool
	for _, c := range v.chars {
		var r syncer.Roles
		_, err := v.d.st.Document(ctx, c.ID, "roles", &r)
		known = known || err == nil
		if syncer.Applies(ctx, v.d.st, c, ep) {
			able = true
			granted = granted || c.TokenStatus != store.TokenRevoked && (ep.Scope == "" || slices.Contains(c.Scopes, ep.Scope))
		}
	}
	switch {
	case !able && !known:
		return "my characters' roles are not known yet; try again in a minute"
	case !able:
		return "none of my characters there has a role for it: " + corpRoleNames(ep.Roles, " or ")
	case !granted:
		return "the character has to be authorized again on the eve-mcp panel"
	}
	return "not synced yet; try again in a few minutes"
}

func corpRoleNames(roles []string, sep string) string {
	out := make([]string, len(roles))
	for i, r := range roles {
		out[i] = strings.ReplaceAll(security.Sanitize(r), "_", " ")
	}
	return strings.Join(out, sep)
}

// corpDoc is an endpoint's newest document. ok is false, with a note, when
// there is none.
func corpDoc[T any](ctx context.Context, v *corpView, endpoint string) (doc T, ok bool, err error) {
	ep, _ := syncer.Find(endpoint)
	holders, err := v.holders(ctx, ep)
	if err != nil {
		return doc, false, err
	}
	for _, h := range holders {
		at, err := v.d.st.Document(ctx, h.ID, endpoint, &doc)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return doc, false, err
		}
		if h.state.LastOK.After(at) { // unchanged since
			at = h.state.LastOK
		}
		v.used(at)
		return doc, true, nil
	}
	v.note("%s: %s", ep.Label, v.why(ctx, ep))
	return doc, false, nil
}

// corpRecords are one kind of an endpoint's records since then, newest first:
// what any of the characters has, each once.
func corpRecords[T any](ctx context.Context, v *corpView, endpoint, kind string, since time.Time) (out []T, ok bool, err error) {
	ep, _ := syncer.Find(endpoint)
	holders, err := v.holders(ctx, ep)
	if err != nil {
		return nil, false, err
	}
	seen := map[int64]bool{}
	var all []store.Record
	for _, h := range holders {
		if h.state.LastOK.IsZero() {
			continue
		}
		if !ok {
			v.used(h.state.LastOK)
		}
		ok = true
		list, err := v.d.st.Records(ctx, h.ID, kind, since, 0)
		if err != nil {
			return nil, false, err
		}
		for _, r := range list {
			if !seen[r.ID] {
				seen[r.ID] = true
				all = append(all, r)
			}
		}
	}
	if !ok {
		v.note("%s: %s", ep.Label, v.why(ctx, ep))
	}
	slices.SortStableFunc(all, func(a, b store.Record) int { return b.At.Compare(a.At) })
	out = make([]T, len(all))
	for i, r := range all {
		if err := json.Unmarshal(r.Body, &out[i]); err != nil {
			return nil, false, err
		}
	}
	return out, ok, nil
}

// names looks up characters, corporations, systems, stations and structures.
func (v *corpView) names(ids []int64) func(int64) string {
	got, _ := v.d.esi.Names(v.fresh, v.chars[0].ID, ids) // what is known, on failure
	return func(id int64) string {
		if n := got[id].Name; n != "" {
			return security.Sanitize(n)
		}
		if id == 0 {
			return ""
		}
		return fmt.Sprintf("unknown (%d)", id)
	}
}

// prices are EVE's estimates.
func (v *corpView) prices() map[int32]float64 {
	p, err := v.d.market.Averages(v.fresh)
	if err != nil {
		v.note("prices: EVE did not answer, so values are 0")
	}
	return p
}

// finish makes the head of the answer. It fails when a character left the
// corporation or lost the option meanwhile: then what was read may be another
// corporation's.
func (v *corpView) finish(ctx context.Context) (corpHead, error) {
	for _, c := range v.chars {
		now, err := v.d.st.GetCharacter(ctx, c.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return corpHead{}, err
		}
		if err != nil || now.CorporationID != v.id || !perms.On(now, perms.Corporation) {
			return corpHead{}, userError("a character's corporation or options changed meanwhile; ask again")
		}
	}
	h := corpHead{Corporation: v.name, DataAsOf: never, Notes: v.notes}
	if !v.asOf.IsZero() {
		h.DataAsOf = rfc3339(v.asOf)
	}
	return h, nil
}

func corpISK(x float64) float64 { return math.Round(x*100) / 100 }

func corpRows(limit int) int {
	if limit <= 0 {
		return corpDefaultRows
	}
	return min(limit, corpMaxRows)
}

// corpCut shortens a list to n and says how many it left out. It never
// returns nil, which would be null in the answer.
func corpCut[T any](list []T, n int) ([]T, int) {
	if len(list) > n {
		return list[:n], len(list) - n
	}
	if list == nil {
		list = []T{}
	}
	return list, 0
}

// corpDays is the time a number of days ago.
func (v *corpView) corpDays(days int) (time.Time, int) {
	if days <= 0 {
		days = corpDefaultDays
	}
	days = min(days, corpMaxDays)
	return v.d.now().AddDate(0, 0, -days), days
}

func corpMatches(filter string, texts ...string) bool {
	filter = strings.ToLower(strings.TrimSpace(filter))
	return filter == "" || slices.ContainsFunc(texts, func(s string) bool { return strings.Contains(strings.ToLower(s), filter) })
}

func corpTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return optionalTime(*t)
}

type corpOverviewIn struct {
	Corporation string `json:"corporation,omitempty" jsonschema:"corporation name; needed only when my characters are in several"`
	Include     string `json:"include,omitempty" jsonschema:"more sections, comma-separated: contacts, standings, medals, warfare, projects, freelance_jobs, shareholders"`
}

type corpCharacter struct {
	Name  string   `json:"name"`
	Roles []string `json:"roles"`
}

type corpAvailable struct {
	Data string `json:"data"`
	AsOf string `json:"as_of"`
}

type corpMissing struct {
	Data string `json:"data"`
	Why  string `json:"why"`
}

type corpOverviewOut struct {
	corpHead
	Ticker      string                      `json:"ticker,omitempty"`
	Alliance    string                      `json:"alliance,omitempty"`
	CEO         string                      `json:"ceo,omitempty"`
	Home        string                      `json:"home_station,omitempty"`
	Founded     string                      `json:"founded,omitempty"`
	Members     int64                       `json:"members"`
	TaxPercent  float64                     `json:"tax_percent"`
	WarEligible bool                        `json:"war_eligible"`
	Characters  []corpCharacter             `json:"my_characters"`
	WalletTotal *float64                    `json:"wallet_total,omitempty" jsonschema:"ISK in all divisions; absent when not allowed"`
	Attention   []corpStructureOut          `json:"structures_needing_attention"`
	Available   []corpAvailable             `json:"available_data"`
	Missing     []corpMissing               `json:"missing_data"`
	Sections    map[string][]corpSectionRow `json:"sections,omitempty"`
	Omitted     int                         `json:"omitted,omitempty" jsonschema:"rows of sections left out because of the size limit"`
}

// corpSectionRow is a row of any of the smaller lists.
type corpSectionRow struct {
	Name     string   `json:"name"`
	Type     string   `json:"type,omitempty"`
	Standing *float64 `json:"standing,omitempty"`
	Count    *int64   `json:"count,omitempty" jsonschema:"shares, times given, or the number itself"`
	Text     string   `json:"text,omitempty"`
	State    string   `json:"state,omitempty"`
	Current  *int64   `json:"current,omitempty"`
	Desired  *int64   `json:"desired,omitempty"`
	ISKLeft  *float64 `json:"isk_left,omitempty"`
	Time     string   `json:"time,omitempty"`
}

var corpSections = map[string][]string{
	"contacts": {"corp_contacts"}, "standings": {"corp_standings"}, "medals": {"corp_medals", "corp_medals_issued"}, "warfare": {"corp_warfare"},
	"projects": {"corp_projects"}, "freelance_jobs": {"corp_freelance_jobs"}, "shareholders": {"corp_shareholders"},
}

func (d *deps) corpOverview(ctx context.Context, in corpOverviewIn) (corpOverviewOut, error) {
	out := corpOverviewOut{corpHead: corpHead{Notes: []string{}}, Characters: []corpCharacter{}, Attention: []corpStructureOut{}, Available: []corpAvailable{}, Missing: []corpMissing{}}
	endpoints := []string{"corp_info", "corp_wallets", "corp_structures"}
	var sections []string
	for s := range strings.SplitSeq(in.Include, ",") {
		if s = strings.ToLower(strings.TrimSpace(s)); s == "" || slices.Contains(sections, s) {
			continue
		}
		if corpSections[s] == nil {
			return out, userErrorf("unknown section %q; known: contacts, standings, medals, warfare, projects, freelance_jobs, shareholders", security.Sanitize(s))
		}
		sections = append(sections, s)
		endpoints = append(endpoints, corpSections[s]...)
	}
	v, err := d.openCorp(ctx, in.Corporation, endpoints...)
	if err != nil {
		return out, err
	}
	defer v.stop()

	info, _, err := corpDoc[esidata.CorpInfo](ctx, v, "corp_info")
	if err != nil {
		return out, err
	}
	name := v.names([]int64{info.AllianceID, info.CEOID, info.HomeStationID})
	out.Ticker, out.Alliance, out.CEO, out.Home = security.Sanitize(info.Ticker), name(info.AllianceID), name(info.CEOID), name(info.HomeStationID)
	out.Members, out.TaxPercent, out.WarEligible, out.Founded = info.MemberCount, info.TaxRates.ISK, info.WarEligible, corpTime(info.Founded)

	for _, c := range v.chars {
		var r syncer.Roles
		if _, err := d.st.Document(ctx, c.ID, "roles", &r); err != nil && !errors.Is(err, store.ErrNotFound) {
			return out, err
		}
		out.Characters = append(out.Characters, corpCharacter{security.Sanitize(c.Name), corpShortRoles(r.Roles)})
	}
	for _, ep := range syncer.Endpoints {
		if ep.Option != perms.Corporation || ep.Name == "roles" {
			continue
		}
		holders, err := v.holders(ctx, ep)
		if err != nil {
			return out, err
		}
		if len(holders) > 0 && !holders[0].state.LastOK.IsZero() {
			out.Available = append(out.Available, corpAvailable{ep.Label, rfc3339(holders[0].state.LastOK)})
		} else {
			out.Missing = append(out.Missing, corpMissing{ep.Label, v.why(ctx, ep)})
		}
	}
	wallets, ok, err := corpDoc[[]esidata.CorpWallet](ctx, v, "corp_wallets")
	if err != nil {
		return out, err
	}
	if ok {
		sum := 0.0
		for _, w := range wallets {
			sum += w.Balance
		}
		sum = corpISK(sum)
		out.WalletTotal = &sum
	}
	structures, err := v.structures(ctx)
	if err != nil {
		return out, err
	}
	for _, s := range structures {
		if len(s.Attention) > 0 && len(out.Attention) < corpDefaultRows {
			out.Attention = append(out.Attention, s)
		}
	}
	v.notes = []string{} // missing_data says it
	for _, s := range sections {
		rows, err := v.section(ctx, s)
		if err != nil {
			return out, err
		}
		if out.Sections == nil {
			out.Sections = map[string][]corpSectionRow{}
		}
		n := 0
		out.Sections[s], n = corpCut(rows, corpDefaultRows)
		out.Omitted += n
	}
	out.corpHead, err = v.finish(ctx)
	return out, err
}

// corpShortRoles are roles for people; a director's others say nothing more.
func corpShortRoles(roles []string) []string {
	if slices.Contains(roles, "Director") {
		return []string{"Director"}
	}
	out := make([]string, len(roles))
	for i, r := range roles {
		out[i] = corpRoleNames([]string{r}, "")
	}
	slices.Sort(out)
	return out
}

func (v *corpView) section(ctx context.Context, section string) (rows []corpSectionRow, err error) {
	switch section {
	case "contacts":
		list, _, err := corpDoc[[]esidata.CorpContact](ctx, v, "corp_contacts")
		if err != nil {
			return nil, err
		}
		slices.SortStableFunc(list, func(a, b esidata.CorpContact) int { return cmp.Compare(math.Abs(b.Standing), math.Abs(a.Standing)) })
		name := v.names(corpIDs(list, func(c esidata.CorpContact) int64 { return c.ID }))
		for _, c := range list {
			rows = append(rows, corpSectionRow{Name: name(c.ID), Type: security.Sanitize(c.Type), Standing: &c.Standing})
		}
	case "standings":
		list, _, err := corpDoc[[]esidata.CorpStanding](ctx, v, "corp_standings")
		if err != nil {
			return nil, err
		}
		slices.SortStableFunc(list, func(a, b esidata.CorpStanding) int { return cmp.Compare(b.Standing, a.Standing) })
		name := v.names(corpIDs(list, func(s esidata.CorpStanding) int64 { return s.FromID }))
		for _, s := range list {
			rows = append(rows, corpSectionRow{Name: name(s.FromID), Type: security.Sanitize(s.FromType), Standing: &s.Standing})
		}
	case "medals":
		list, _, err := corpDoc[[]esidata.CorpMedal](ctx, v, "corp_medals")
		if err != nil {
			return nil, err
		}
		issued, known, err := corpDoc[[]esidata.CorpMedalIssued](ctx, v, "corp_medals_issued")
		if err != nil {
			return nil, err
		}
		for _, m := range list {
			row := corpSectionRow{Name: security.Sanitize(m.Title), Text: security.Sanitize(m.Description), Time: rfc3339(m.Created)}
			if known {
				n := int64(0)
				for _, i := range issued {
					if i.MedalID == m.ID {
						n++
					}
				}
				row.Count = &n
			}
			rows = append(rows, row)
		}
	case "warfare":
		w, ok, err := corpDoc[esidata.CorpWarfare](ctx, v, "corp_warfare")
		if err != nil || !ok {
			return nil, err
		}
		if w.FactionID == 0 {
			v.note("Faction warfare: the corporation is not enlisted")
			return nil, nil
		}
		row := func(name string, n int64) { rows = append(rows, corpSectionRow{Name: name, Count: &n}) }
		rows = append(rows, corpSectionRow{Name: v.names([]int64{w.FactionID})(w.FactionID), Type: "faction", Time: corpTime(w.Enlisted)})
		row("pilots", w.Pilots)
		row("kills yesterday", w.Kills.Yesterday)
		row("kills last week", w.Kills.LastWeek)
		row("kills in total", w.Kills.Total)
		row("victory points yesterday", w.VictoryPoints.Yesterday)
		row("victory points last week", w.VictoryPoints.LastWeek)
		row("victory points in total", w.VictoryPoints.Total)
	case "projects", "freelance_jobs":
		list, _, err := corpDoc[[]esidata.CorpProject](ctx, v, corpSections[section][0])
		if err != nil {
			return nil, err
		}
		slices.SortStableFunc(list, func(a, b esidata.CorpProject) int { // active ones first
			return cmp.Or(corpFirst(a.State == "Active", b.State == "Active"), b.Modified.Compare(a.Modified))
		})
		for _, p := range list {
			row := corpSectionRow{Name: security.Sanitize(p.Name), State: security.Sanitize(p.State), Current: &p.Progress.Current, Desired: &p.Progress.Desired, Time: rfc3339(p.Modified)}
			if p.Reward != nil {
				row.ISKLeft = &p.Reward.Remaining
			}
			rows = append(rows, row)
		}
	case "shareholders":
		list, _, err := corpDoc[[]esidata.CorpShareholder](ctx, v, "corp_shareholders")
		if err != nil {
			return nil, err
		}
		slices.SortStableFunc(list, func(a, b esidata.CorpShareholder) int { return cmp.Compare(b.Shares, a.Shares) })
		name := v.names(corpIDs(list, func(s esidata.CorpShareholder) int64 { return s.ID }))
		for _, s := range list {
			rows = append(rows, corpSectionRow{Name: name(s.ID), Type: security.Sanitize(s.Type), Count: &s.Shares})
		}
	}
	return rows, nil
}

// corpFirst sorts what is true before what is not.
func corpFirst(a, b bool) int {
	switch {
	case a && !b:
		return -1
	case b && !a:
		return 1
	}
	return 0
}

func corpIDs[T any](list []T, id func(T) int64) []int64 {
	out := make([]int64, len(list))
	for i, e := range list {
		out[i] = id(e)
	}
	return out
}
