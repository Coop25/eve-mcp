package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

const maxStays = 50

// characterTools are about clones, fittings, kills, location and the like.
func (d *deps) characterTools() []tool {
	return []tool{
		newTool("get_character_sheet", "Get the whole picture of one character: age, security status, corporation history, titles, home station, jump clones and implants, "+
			"clone jump and jump fatigue timers, attributes, remaps and unallocated skill points. For the skills themselves use get_skills.",
			Public, guarded(d, "get_character_sheet", d.getCharacterSheet)),
		newTool("get_fittings", "List the ship fits saved in the game, or with name get one of them as EFT text, ready for can_fly or plan_skills. To know how good one is, use check_fit.",
			Public, guarded(d, "get_fittings", d.getFittings)),
		newTool("check_fit", checkFitText, Public, guarded(d, "check_fit", d.checkFit)),
		newTool("find_modules", findModulesText, Public, guarded(d, "find_modules", d.findModules)),
		newTool("get_standing_and_loyalty", "Get loyalty points per corporation and the standings of factions, corporations and agents towards my characters, "+
			"optionally only those whose name contains a filter.",
			Public, guarded(d, "get_standing_and_loyalty", d.getStandingAndLoyalty)),
		newTool("get_kills", "Get my characters' kills and losses of the last days: totals, the ships lost most, and each with ship, system, who, and an estimated value. "+
			"Kills are kept from the first sync on, which reaches back at most 90 days.",
			Public, guarded(d, "get_kills", d.getKills)),
		newTool("get_activities", "See what else my characters have going on: research agents, faction warfare, freelance jobs, military campaigns, mercenary dens, SKINs, medals and access lists. "+
			"Name one of these in about to get more of it.",
			Public, guarded(d, "get_activities", d.getActivities)),
		newTool("plan_skills", "Make a training plan for a ship, an item, a whole EFT fit or a list of skills: every level in order with its time, the total, "+
			"the best attribute remap for it and how many skill injectors would do instead. Times are for an Omega clone. To only check who can use something, use can_fly. "+
			"What a skill would change about a fit, check_fit with all_skills_5 gives an upper limit for.",
			Public, guarded(d, "plan_skills", d.planSkills)),
		newTool("where_is_everyone", "See where my characters are right now: system, station or structure, ship, and whether they are online. Only for characters with the location option on.",
			Public, guarded(d, "where_is_everyone", d.whereIsEveryone)).needs(perms.Location),
		newTool("get_fleet", "See the fleet my characters are in right now: all members with ship and system if one of my characters is its boss, else only my own place in it.",
			Public, guarded(d, "get_fleet", d.getFleet)).needs(perms.Location),
		newTool("plan_route", "Find the way between two solar systems, with the security status of every system on it and which are dangerous by recent kills. Kills don't choose the way, not even a safer one: compare_routes does that. "+
			"from may be left out to start where a character is, if it has the location option on.",
			Public, guarded(d, "plan_route", d.planRoute)),
	}
}

// charFresh brings what a tool reads up to date, as far as refreshBudget
// allows. charDoc reads it then, without waiting again.
func (d *deps) charFresh(ctx context.Context, chars []store.Character, endpoints ...string) {
	ctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	d.refreshAll(ctx, chars, endpoints...)
}

// charDoc returns an endpoint's stored document. A userError says why there
// is none.
func charDoc[T any](ctx context.Context, d *deps, c store.Character, endpoint string) (v T, err error) {
	if err := d.available(c, endpoint); err != nil {
		return v, err
	}
	_, err = d.st.Document(ctx, c.ID, endpoint, &v)
	if errors.Is(err, store.ErrNotFound) {
		err = d.missing(ctx, c, endpoint)
	}
	return v, err
}

// charAsOf is the time of the oldest data of these endpoints, leaving out
// those without any, for which there are notes.
func (d *deps) charAsOf(ctx context.Context, chars []store.Character, endpoints ...string) (string, error) {
	var oldest time.Time
	for _, c := range chars {
		states, err := d.st.ListSyncState(ctx, c.ID)
		if err != nil {
			return "", err
		}
		for _, s := range states {
			if slices.Contains(endpoints, s.Endpoint) && !s.LastOK.IsZero() && (oldest.IsZero() || s.LastOK.Before(oldest)) {
				oldest = s.LastOK
			}
		}
	}
	if oldest.IsZero() {
		return never, nil
	}
	return rfc3339(oldest), nil
}

// charNotes tell what is missing in an answer, each once.
type charNotes []string

func (n *charNotes) add(format string, args ...any) {
	if s := fmt.Sprintf(format, args...); !slices.Contains(*n, s) {
		*n = append(*n, s)
	}
}

// take notes a userError and returns any other error.
func (n *charNotes) take(err error) error {
	var ue userError
	if errors.As(err, &ue) {
		n.add("%s", string(ue))
		return nil
	}
	return err
}

// charNames looks IDs up that may be stored. Don't ask it for anything about a
// location: see livePlaces.
func (d *deps) charNames(ctx context.Context, charID int64, ids []int64) func(int64) string {
	ctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	names, err := d.esi.Names(ctx, charID, ids) // on an error, with those it knows
	if err != nil && d.log != nil {
		d.log.Warn("names not complete", "err", err)
	}
	return func(id int64) string {
		if n := security.Sanitize(names[id].Name); n != "" {
			return n
		}
		if id == 0 {
			return ""
		}
		return fmt.Sprintf("unknown (%d)", id)
	}
}

// first cuts a list and adds what it left out to omitted.
func first[T any](list []T, n int, omitted *int) []T {
	if len(list) > n {
		*omitted += len(list) - n
		list = list[:n]
	}
	return list
}

func timeText(t *time.Time) string {
	if t == nil {
		return ""
	}
	return optionalTime(*t)
}

type sheetIn struct {
	Character string `json:"character,omitempty" jsonschema:"character name; may be left out when only one is signed in"`
}

type stayOut struct {
	Corporation string `json:"corporation"`
	Since       string `json:"since"`
	Until       string `json:"until,omitempty" jsonschema:"absent for the present one"`
}

type cloneOut struct {
	Name     string   `json:"name,omitempty"`
	Location string   `json:"location"`
	Implants []string `json:"implants"`
}

type sheetOut struct {
	Character          string         `json:"character"`
	Corporation        string         `json:"corporation"`
	Alliance           string         `json:"alliance,omitempty"`
	Birthday           string         `json:"birthday,omitempty"`
	SecurityStatus     *float64       `json:"security_status,omitempty"`
	Titles             []string       `json:"titles"`
	Medals             int            `json:"medals"`
	TotalSP            int64          `json:"total_sp"`
	UnallocatedSP      int64          `json:"unallocated_sp"`
	Attributes         *attributesOut `json:"attributes,omitempty"`
	BonusRemaps        int            `json:"bonus_remaps"`
	NextFreeRemap      string         `json:"next_free_remap,omitempty" jsonschema:"when the yearly remap is available, now or in the past if it already is"`
	Implants           []string       `json:"implants" jsonschema:"of the clone in use"`
	Home               string         `json:"home,omitempty"`
	JumpClones         []cloneOut     `json:"jump_clones"`
	LastCloneJump      string         `json:"last_clone_jump,omitempty"`
	NextCloneJump      string         `json:"next_clone_jump,omitempty" jsonschema:"when the character can jump to another clone; may be in the past"`
	LastJump           string         `json:"last_jump_drive_jump,omitempty"`
	JumpFatigueUntil   string         `json:"jump_fatigue_until,omitempty" jsonschema:"absent without fatigue"`
	CorporationHistory []stayOut      `json:"corporation_history"`
	Omitted            int            `json:"omitted" jsonschema:"older corporations left out"`
	Notes              charNotes      `json:"notes,omitempty" jsonschema:"what is missing and why"`
	DataAsOf           string         `json:"data_as_of"`
}

var colourTag = regexp.MustCompile(`<[^<>]*>`)

func (d *deps) getCharacterSheet(ctx context.Context, in sheetIn) (sheetOut, error) {
	out := sheetOut{Titles: []string{}, Implants: []string{}, JumpClones: []cloneOut{}, CorporationHistory: []stayOut{}}
	c, err := d.resolveOne(ctx, in.Character)
	if err != nil {
		return out, err
	}
	endpoints := []string{"skills", "attributes", "affiliation", "profile", "corporation_history", "remaps", "clones", "implants", "fatigue", "medals", "titles"}
	d.charFresh(ctx, []store.Character{c}, endpoints...)
	if out.DataAsOf, err = d.charAsOf(ctx, []store.Character{c}, endpoints...); err != nil {
		return out, err
	}
	if c, err = d.st.GetCharacter(ctx, c.ID); err != nil { // with its corporation of now
		return out, err
	}
	out.Character, out.Corporation, out.Alliance = security.Sanitize(c.Name), security.Sanitize(c.CorporationName), security.Sanitize(c.AllianceName)

	profile, err1 := charDoc[esidata.Profile](ctx, d, c, "profile")
	stays, err2 := charDoc[[]esidata.CorporationStay](ctx, d, c, "corporation_history")
	remaps, err3 := charDoc[esidata.Remaps](ctx, d, c, "remaps")
	clones, err4 := charDoc[esidata.Clones](ctx, d, c, "clones")
	implants, err5 := charDoc[[]int32](ctx, d, c, "implants")
	fatigue, err6 := charDoc[esidata.Fatigue](ctx, d, c, "fatigue")
	medals, err7 := charDoc[[]esidata.Medal](ctx, d, c, "medals")
	titles, err8 := charDoc[[]esidata.Title](ctx, d, c, "titles")
	for _, err := range []error{err1, err2, err3, err4, err5, err6, err7, err8} {
		if err := out.Notes.take(err); err != nil {
			return out, err
		}
	}

	set, err := d.st.Skills(ctx, c.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return out, err
	}
	out.TotalSP, out.UnallocatedSP = set.TotalSP, set.UnallocatedSP
	a, err := d.st.Attributes(ctx, c.ID)
	if err == nil {
		out.Attributes = &attributesOut{a.Charisma, a.Intelligence, a.Memory, a.Perception, a.Willpower}
	} else if !errors.Is(err, store.ErrNotFound) {
		return out, err
	}

	types := slices.Clone(implants)
	ids := []int64{}
	if clones.Home != nil {
		ids = append(ids, clones.Home.LocationID)
	}
	for _, j := range clones.JumpClones {
		types, ids = append(types, j.Implants...), append(ids, j.LocationID)
	}
	slices.SortFunc(stays, func(a, b esidata.CorporationStay) int { return b.StartDate.Compare(a.StartDate) })
	shown := first(stays, maxStays, &out.Omitted)
	for _, s := range shown {
		ids = append(ids, s.CorporationID)
	}
	typeName, err := typeNames(ctx, d.ref, types, func(id int32) int32 { return id })
	if err != nil {
		return out, err
	}
	name := d.charNames(ctx, c.ID, ids)

	out.Birthday, out.SecurityStatus = optionalTime(profile.Birthday), profile.SecurityStatus
	for _, t := range titles {
		if s := security.Sanitize(colourTag.ReplaceAllString(t.Name, "")); s != "" {
			out.Titles = append(out.Titles, s)
		}
	}
	out.Medals = len(medals)
	out.BonusRemaps, out.NextFreeRemap = remaps.Bonus, timeText(remaps.NextFree)
	for _, id := range implants {
		out.Implants = append(out.Implants, typeName(id))
	}
	if clones.Home != nil {
		out.Home = name(clones.Home.LocationID)
	}
	for _, j := range clones.JumpClones {
		o := cloneOut{Name: security.Sanitize(j.Name), Location: name(j.LocationID), Implants: []string{}}
		for _, id := range j.Implants {
			o.Implants = append(o.Implants, typeName(id))
		}
		out.JumpClones = append(out.JumpClones, o)
	}
	if clones.LastJump != nil {
		wait, err := d.cloneJumpWait(ctx, set)
		if err != nil {
			return out, err
		}
		out.LastCloneJump, out.NextCloneJump = rfc3339(*clones.LastJump), rfc3339(clones.LastJump.Add(wait))
	}
	out.LastJump = timeText(fatigue.LastJump)
	if fatigue.Expires != nil && fatigue.Expires.After(d.now()) {
		out.JumpFatigueUntil = rfc3339(*fatigue.Expires)
	}
	until := ""
	for _, s := range shown {
		out.CorporationHistory = append(out.CorporationHistory, stayOut{Corporation: name(s.CorporationID), Since: rfc3339(s.StartDate), Until: until})
		until = rfc3339(s.StartDate)
	}
	return out, nil
}

// cloneJumpWait is the time between two clone jumps: a day, and an hour less
// for each level of a skill.
func (d *deps) cloneJumpWait(ctx context.Context, set store.SkillSet) (time.Duration, error) {
	t, ok, err := d.ref.TypeByName(ctx, "Infomorph Synchronizing")
	wait := 24 * time.Hour
	for _, r := range set.Rows {
		if ok && r.SkillID == t.ID {
			wait -= time.Duration(r.ActiveLevel) * time.Hour
		}
	}
	return wait, err
}

type standingIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	Filter     string `json:"filter,omitempty" jsonschema:"only corporations, factions and agents whose name contains this text"`
}

type loyaltyOut struct {
	Corporation string `json:"corporation"`
	Points      int64  `json:"points"`
}

type standingOut struct {
	From     string  `json:"from"`
	Type     string  `json:"type" jsonschema:"faction, npc_corp or agent"`
	Standing float64 `json:"standing" jsonschema:"-10 to 10, without the bonus of social skills"`
}

type characterStanding struct {
	Character string        `json:"character"`
	Loyalty   []loyaltyOut  `json:"loyalty_points"`
	Standings []standingOut `json:"standings"`
	Omitted   int           `json:"omitted"`
}

type standingsOut struct {
	Characters []characterStanding `json:"characters"`
	Notes      charNotes           `json:"notes,omitempty" jsonschema:"what is missing and why"`
	DataAsOf   string              `json:"data_as_of"`
}

func (d *deps) getStandingAndLoyalty(ctx context.Context, in standingIn) (standingsOut, error) {
	out := standingsOut{Characters: []characterStanding{}}
	chars, err := d.resolve(ctx, in.Characters)
	if err != nil {
		return out, err
	}
	d.charFresh(ctx, chars, "loyalty", "standings")
	if out.DataAsOf, err = d.charAsOf(ctx, chars, "loyalty", "standings"); err != nil {
		return out, err
	}
	limit := min(100, max(10, 400/max(1, len(chars))))
	filter := strings.ToLower(strings.TrimSpace(in.Filter))
	for _, c := range chars {
		points, err1 := charDoc[[]esidata.LoyaltyPoints](ctx, d, c, "loyalty")
		standings, err2 := charDoc[[]esidata.Standing](ctx, d, c, "standings")
		for _, err := range []error{err1, err2} {
			if err := out.Notes.take(err); err != nil {
				return out, err
			}
		}
		if err1 != nil && err2 != nil {
			continue
		}
		var ids []int64
		for _, p := range points {
			ids = append(ids, p.CorporationID)
		}
		for _, s := range standings {
			ids = append(ids, s.FromID)
		}
		name := d.charNames(ctx, c.ID, ids)
		o := characterStanding{Character: security.Sanitize(c.Name), Loyalty: []loyaltyOut{}, Standings: []standingOut{}}
		slices.SortFunc(points, func(a, b esidata.LoyaltyPoints) int { return int(b.Points - a.Points) })
		for _, p := range points {
			if n := name(p.CorporationID); p.Points > 0 && strings.Contains(strings.ToLower(n), filter) {
				o.Loyalty = append(o.Loyalty, loyaltyOut{n, p.Points})
			}
		}
		// The ones that matter first: factions, then corporations, then agents.
		order := []string{"faction", "npc_corp", "agent"}
		slices.SortFunc(standings, func(a, b esidata.Standing) int {
			if a.FromType != b.FromType {
				return slices.Index(order, a.FromType) - slices.Index(order, b.FromType)
			}
			switch {
			case a.Standing > b.Standing:
				return -1
			case a.Standing < b.Standing:
				return 1
			}
			return 0
		})
		for _, s := range standings {
			if n := name(s.FromID); strings.Contains(strings.ToLower(n), filter) {
				o.Standings = append(o.Standings, standingOut{From: n, Type: security.Sanitize(s.FromType), Standing: s.Standing})
			}
		}
		o.Loyalty, o.Standings = first(o.Loyalty, limit, &o.Omitted), first(o.Standings, limit, &o.Omitted)
		out.Characters = append(out.Characters, o)
	}
	return out, nil
}
