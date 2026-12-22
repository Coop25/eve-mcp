package mcpserver

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/security"
)

const (
	corpMaxPilots = 10
	corpMaxShips  = 20
)

type corpMembersIn struct {
	Corporation  string `json:"corporation,omitempty" jsonschema:"corporation name; needed only when my characters are in several"`
	Name         string `json:"name,omitempty" jsonschema:"only members whose name contains this text"`
	Title        string `json:"title,omitempty" jsonschema:"only members with a title that contains this text"`
	Role         string `json:"role,omitempty" jsonschema:"only members with a role that contains this text, such as director"`
	InactiveDays int    `json:"inactive_days,omitempty" jsonschema:"only members who have not been online for this many days, the longest away first"`
	Limit        int    `json:"limit,omitempty" jsonschema:"most members to list, default 50, at most 200"`
}

type corpMemberOut struct {
	Name     string   `json:"name"`
	Titles   []string `json:"titles,omitempty"`
	Roles    []string `json:"roles,omitempty"`
	Joined   string   `json:"joined,omitempty"`
	LastSeen string   `json:"last_seen,omitempty" jsonschema:"last login or logout, whichever is later"`
	DaysAway *int     `json:"days_away,omitempty"`

	seen time.Time
}

type corpMembersOut struct {
	corpHead
	Members  int             `json:"members" jsonschema:"in the corporation"`
	Active7  *int            `json:"online_in_last_7_days,omitempty" jsonschema:"absent when last logins are not known"`
	Active30 *int            `json:"online_in_last_30_days,omitempty"`
	Matching int             `json:"matching"`
	List     []corpMemberOut `json:"list"`
	Omitted  int             `json:"omitted"`
}

func (d *deps) corpMembers(ctx context.Context, in corpMembersIn) (corpMembersOut, error) {
	out := corpMembersOut{corpHead: corpHead{Notes: []string{}}, List: []corpMemberOut{}}
	v, err := d.openCorp(ctx, in.Corporation, "corp_members", "corp_member_tracking", "corp_member_titles", "corp_titles", "corp_member_roles")
	if err != nil {
		return out, err
	}
	defer v.stop()
	members, _, err := corpDoc[[]int64](ctx, v, "corp_members")
	if err != nil {
		return out, err
	}
	tracking, tracked, err := corpDoc[[]esidata.CorpMember](ctx, v, "corp_member_tracking")
	if err != nil {
		return out, err
	}
	held, _, err := corpDoc[[]esidata.CorpMemberTitles](ctx, v, "corp_member_titles")
	if err != nil {
		return out, err
	}
	titles, _, err := corpDoc[[]esidata.CorpTitle](ctx, v, "corp_titles")
	if err != nil {
		return out, err
	}
	roles, _, err := corpDoc[[]esidata.CorpMemberRoles](ctx, v, "corp_member_roles")
	if err != nil {
		return out, err
	}

	now := d.now()
	rows := map[int64]*corpMemberOut{}
	for _, id := range members {
		rows[id] = &corpMemberOut{}
	}
	out.Members = len(rows)
	if tracked {
		out.Active7, out.Active30 = new(int), new(int)
	}
	// The lists are of different times: who is not in the first one has left.
	for _, t := range tracking {
		r := rows[t.CharacterID]
		if r == nil {
			continue
		}
		r.Joined = corpTime(t.Joined)
		for _, at := range []*time.Time{t.Logon, t.Logoff} {
			if at != nil && at.After(r.seen) {
				r.seen = *at
			}
		}
		if r.seen.IsZero() {
			continue
		}
		away := int(max(now.Sub(r.seen), 0).Hours() / 24)
		r.LastSeen, r.DaysAway = rfc3339(r.seen), &away
		if away < 7 {
			*out.Active7++
		}
		if away < 30 {
			*out.Active30++
		}
	}
	titleNames := map[int64]string{}
	for _, t := range titles {
		titleNames[t.ID] = security.Sanitize(t.Name)
	}
	for _, h := range held {
		if r := rows[h.CharacterID]; r != nil {
			for _, id := range h.Titles {
				if n := titleNames[id]; n != "" {
					r.Titles = append(r.Titles, n)
				}
			}
		}
	}
	for _, h := range roles {
		if r := rows[h.CharacterID]; r != nil && len(h.Roles) > 0 {
			r.Roles = corpShortRoles(h.Roles)
		}
	}
	name := v.names(members)
	for id, r := range rows {
		r.Name = name(id)
		if !corpMatches(in.Name, r.Name) || in.Title != "" && !corpMatches(in.Title, r.Titles...) || in.Role != "" && !corpMatches(strings.ReplaceAll(in.Role, "_", " "), r.Roles...) ||
			in.InactiveDays > 0 && (r.DaysAway == nil || *r.DaysAway < in.InactiveDays) {
			continue
		}
		out.List = append(out.List, *r)
	}
	slices.SortFunc(out.List, func(a, b corpMemberOut) int {
		bySeen := b.seen.Compare(a.seen)
		if in.InactiveDays > 0 {
			bySeen = -bySeen
		}
		return cmp.Or(bySeen, cmp.Compare(a.Name, b.Name))
	})
	out.Matching = len(out.List)
	out.List, out.Omitted = corpCut(out.List, corpRows(in.Limit))
	out.corpHead, err = v.finish(ctx)
	return out, err
}

type corpKillsIn struct {
	Corporation string `json:"corporation,omitempty" jsonschema:"corporation name; needed only when my characters are in several"`
	Days        int    `json:"days,omitempty" jsonschema:"how many days back, default 30, at most 365"`
	Only        string `json:"only,omitempty" jsonschema:"kills or losses; both when left out"`
	Filter      string `json:"filter,omitempty" jsonschema:"only those with a ship, pilot, corporation or system that contains this text"`
	Limit       int    `json:"limit,omitempty" jsonschema:"most to list, default 50, at most 200"`
}

type corpKillOut struct {
	Time       string   `json:"time"`
	Kind       string   `json:"kind" jsonschema:"kill or loss"`
	Ship       string   `json:"ship"`
	Victim     string   `json:"victim,omitempty"`
	VictimCorp string   `json:"victim_corporation,omitempty"`
	System     string   `json:"system"`
	Value      float64  `json:"value"`
	Attackers  int      `json:"attackers"`
	FinalBlow  string   `json:"final_blow,omitempty"`
	Ours       []string `json:"our_pilots,omitempty" jsonschema:"attackers of my corporation, at most 10"`
}

type corpShipOut struct {
	Ship   string `json:"ship"`
	Kills  int    `json:"kills"`
	Losses int    `json:"losses"`
}

type corpKillsOut struct {
	corpHead
	Days      int           `json:"days"`
	Kills     int           `json:"kills"`
	Losses    int           `json:"losses"`
	Destroyed float64       `json:"isk_destroyed" jsonschema:"ship and what was in it, by EVE's average prices of today"`
	Lost      float64       `json:"isk_lost"`
	Ships     []corpShipOut `json:"by_ship"`
	List      []corpKillOut `json:"list"`
	Omitted   int           `json:"omitted"`
}

func corpItemsValue(items []esidata.CorpKillItem, prices map[int32]float64) (sum float64) {
	for _, i := range items {
		if i.Singleton != 2 {
			sum += prices[i.TypeID] * float64(i.Destroyed+i.Dropped)
		}
		sum += corpItemsValue(i.Items, prices)
	}
	return sum
}

func (d *deps) corpKills(ctx context.Context, in corpKillsIn) (corpKillsOut, error) {
	out := corpKillsOut{corpHead: corpHead{Notes: []string{}}, Ships: []corpShipOut{}, List: []corpKillOut{}}
	only := strings.ToLower(strings.TrimSpace(in.Only))
	if only != "" && only != "kills" && only != "losses" {
		return out, userError("only is kills or losses")
	}
	v, err := d.openCorp(ctx, in.Corporation, "corp_kills")
	if err != nil {
		return out, err
	}
	defer v.stop()
	var since time.Time
	since, out.Days = v.corpDays(in.Days)
	kills, _, err := corpRecords[esidata.CorpKill](ctx, v, "corp_kills", "corp_kills", since)
	if err != nil {
		return out, err
	}
	types := map[int32]bool{}
	var ids []int64
	for _, k := range kills {
		types[k.Victim.ShipTypeID] = true
		ids = append(ids, k.SystemID, k.Victim.CharacterID, k.Victim.CorporationID)
		for _, a := range k.Attackers {
			ids = append(ids, a.CharacterID, a.CorporationID)
		}
	}
	typeName, err := v.typeNames(ctx, types)
	if err != nil {
		return out, err
	}
	name := v.names(ids)
	prices := v.prices()
	ships := map[int32]*corpShipOut{}
	for _, k := range kills {
		loss := k.Victim.CorporationID == v.id
		if only != "" && loss == (only == "kills") {
			continue
		}
		row := corpKillOut{Time: rfc3339(k.Time), Kind: "kill", Ship: typeName(k.Victim.ShipTypeID), Victim: name(k.Victim.CharacterID), VictimCorp: name(k.Victim.CorporationID),
			System: name(k.SystemID), Value: corpISK(prices[k.Victim.ShipTypeID] + corpItemsValue(k.Victim.Items, prices)), Attackers: k.AttackerCount}
		if loss {
			row.Kind = "loss"
		}
		texts := []string{row.Ship, row.Victim, row.VictimCorp, row.System}
		for _, a := range k.Attackers {
			who := name(cmp.Or(a.CharacterID, a.CorporationID))
			texts = append(texts, who, name(a.CorporationID))
			if a.FinalBlow {
				row.FinalBlow = who
			}
			if a.CorporationID == v.id && a.CharacterID != 0 && len(row.Ours) < corpMaxPilots {
				row.Ours = append(row.Ours, who)
			}
		}
		if !corpMatches(in.Filter, texts...) {
			continue
		}
		s := ships[k.Victim.ShipTypeID]
		if s == nil {
			s = &corpShipOut{Ship: row.Ship}
			ships[k.Victim.ShipTypeID] = s
		}
		if loss {
			out.Losses, out.Lost, s.Losses = out.Losses+1, out.Lost+row.Value, s.Losses+1
		} else {
			out.Kills, out.Destroyed, s.Kills = out.Kills+1, out.Destroyed+row.Value, s.Kills+1
		}
		out.List = append(out.List, row)
	}
	for _, s := range ships {
		out.Ships = append(out.Ships, *s)
	}
	slices.SortFunc(out.Ships, func(a, b corpShipOut) int {
		return cmp.Or(cmp.Compare(b.Kills+b.Losses, a.Kills+a.Losses), cmp.Compare(a.Ship, b.Ship))
	})
	out.Ships, _ = corpCut(out.Ships, corpMaxShips)
	out.List, out.Omitted = corpCut(out.List, corpRows(in.Limit))
	out.Destroyed, out.Lost = corpISK(out.Destroyed), corpISK(out.Lost)
	out.corpHead, err = v.finish(ctx)
	return out, err
}
