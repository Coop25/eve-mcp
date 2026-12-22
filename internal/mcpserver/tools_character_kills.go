package mcpserver

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/security"
)

const (
	killRecords   = "killmail"
	maxKillDays   = 3650
	maxKills      = 100
	topKills      = 10
	blueprintCopy = 2
)

type killsIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	Days       int    `json:"days,omitempty" jsonschema:"how many days back; 30 when left out"`
	Only       string `json:"only,omitempty" jsonschema:"kills or losses; both when left out"`
	Limit      int    `json:"limit,omitempty" jsonschema:"how many to list, the newest; 25 when left out, at most 100"`
}

type killOut struct {
	Time       string   `json:"time"`
	Kind       string   `json:"kind" jsonschema:"kill or loss"`
	Characters []string `json:"characters" jsonschema:"which of mine were part of it"`
	Ship       string   `json:"ship" jsonschema:"what was destroyed"`
	System     string   `json:"system"`
	Value      *float64 `json:"value,omitempty" jsonschema:"ISK of ship and contents at average prices"`
	Victim     string   `json:"victim"`
	VictimCorp string   `json:"victim_corporation,omitempty"`
	FinalBlow  string   `json:"final_blow"`
	KillerShip string   `json:"final_blow_ship,omitempty"`
	KillerCorp string   `json:"final_blow_corporation,omitempty"`
	Attackers  int      `json:"attackers"`
	KillmailID int64    `json:"killmail_id"`
}

type killCount struct {
	Name  string  `json:"name"`
	Count int     `json:"count"`
	Value float64 `json:"value"`
}

type killsOut struct {
	Since          string      `json:"since"`
	Kills          int         `json:"kills"`
	Losses         int         `json:"losses"`
	ValueDestroyed float64     `json:"value_destroyed" jsonschema:"ISK, all of what died, however small my part was"`
	ValueLost      float64     `json:"value_lost"`
	LostShips      []killCount `json:"lost_ships" jsonschema:"the most valuable first"`
	List           []killOut   `json:"list"`
	Omitted        int         `json:"omitted"`
	Notes          charNotes   `json:"notes,omitempty" jsonschema:"what is missing and why"`
	DataAsOf       string      `json:"data_as_of"`
}

func (d *deps) getKills(ctx context.Context, in killsIn) (killsOut, error) {
	out := killsOut{LostShips: []killCount{}, List: []killOut{}}
	if in.Only != "" && in.Only != "kills" && in.Only != "losses" {
		return out, userError("only has to be kills or losses, or left out")
	}
	chars, err := d.resolve(ctx, in.Characters)
	if err != nil {
		return out, err
	}
	since := d.now().Add(-time.Duration(min(maxKillDays, max(1, cmp.Or(in.Days, 30)))) * 24 * time.Hour)
	out.Since = rfc3339(since)
	d.charFresh(ctx, chars, "kills")
	if out.DataAsOf, err = d.charAsOf(ctx, chars, "kills"); err != nil {
		return out, err
	}

	type kill struct {
		esidata.Killmail
		by   []string
		via  int64 // a character that can ask for names
		loss bool
	}
	found := map[int64]*kill{}
	for _, c := range chars {
		records, err := d.st.Records(ctx, c.ID, killRecords, since, 0)
		if err != nil {
			return out, err
		}
		state, _, err := d.st.GetSyncState(ctx, c.ID, "kills")
		if err != nil {
			return out, err
		}
		if state.LastOK.IsZero() {
			_ = out.Notes.take(d.missing(ctx, c, "kills"))
		}
		for _, r := range records {
			k := found[r.ID]
			if k == nil {
				k = &kill{via: c.ID}
				if err := json.Unmarshal(r.Body, &k.Killmail); err != nil {
					return out, err
				}
				found[r.ID] = k
			}
			k.by = append(k.by, security.Sanitize(c.Name))
			k.loss = k.loss || k.Victim.CharacterID == c.ID
		}
	}
	list := slices.Collect(maps.Values(found))
	list = slices.DeleteFunc(list, func(k *kill) bool { return in.Only == "kills" && k.loss || in.Only == "losses" && !k.loss })
	slices.SortFunc(list, func(a, b *kill) int { return cmp.Or(b.Time.Compare(a.Time), cmp.Compare(b.ID, a.ID)) })
	if len(list) == 0 {
		return out, nil
	}

	prices, err := d.market.Averages(ctx)
	if err != nil {
		out.Notes.add("EVE did not give its prices, so there are no values")
	}
	types := make([]int32, 0, 2*len(list))
	for _, k := range list {
		types = append(types, k.Victim.ShipTypeID)
		for _, a := range k.Attackers {
			if a.FinalBlow {
				types = append(types, a.ShipTypeID)
			}
		}
	}
	typeName, err := typeNames(ctx, d.ref, types, func(id int32) int32 { return id })
	if err != nil {
		return out, err
	}
	lost := map[int32]*killCount{}
	for _, k := range list {
		value := killValue(k.Killmail, prices)
		if !k.loss {
			out.Kills++
			out.ValueDestroyed += value
			continue
		}
		out.Losses++
		out.ValueLost += value
		s := lost[k.Victim.ShipTypeID]
		if s == nil {
			s = &killCount{Name: typeName(k.Victim.ShipTypeID)}
			lost[k.Victim.ShipTypeID] = s
		}
		s.Count++
		s.Value += value
	}
	for _, s := range lost {
		out.LostShips = append(out.LostShips, *s)
	}
	slices.SortFunc(out.LostShips, func(a, b killCount) int {
		return cmp.Or(cmp.Compare(b.Value, a.Value), cmp.Compare(b.Count, a.Count), cmp.Compare(a.Name, b.Name))
	})
	out.LostShips = out.LostShips[:min(len(out.LostShips), topKills)]

	shown := first(list, min(maxKills, max(1, cmp.Or(in.Limit, 25))), &out.Omitted)
	var ids []int64
	for _, k := range shown {
		ids = append(ids, k.SystemID, k.Victim.CharacterID, k.Victim.CorporationID, k.Victim.FactionID)
		for _, a := range k.Attackers {
			if a.FinalBlow {
				ids = append(ids, a.CharacterID, a.CorporationID, a.FactionID)
			}
		}
	}
	name := d.charNames(ctx, shown[0].via, slices.DeleteFunc(ids, func(id int64) bool { return id == 0 }))
	for _, k := range shown {
		o := killOut{Time: rfc3339(k.Time), Kind: "kill", Characters: k.by, Ship: typeName(k.Victim.ShipTypeID), System: name(k.SystemID),
			Victim: name(cmp.Or(k.Victim.CharacterID, k.Victim.CorporationID, k.Victim.FactionID)), VictimCorp: name(k.Victim.CorporationID),
			Attackers: len(k.Attackers), KillmailID: k.ID}
		if k.loss {
			o.Kind = "loss"
		}
		if prices != nil {
			v := killValue(k.Killmail, prices)
			o.Value = &v
		}
		for _, a := range k.Attackers {
			if a.FinalBlow {
				o.FinalBlow, o.KillerCorp = name(cmp.Or(a.CharacterID, a.CorporationID, a.FactionID)), name(a.CorporationID)
				if a.ShipTypeID != 0 {
					o.KillerShip = typeName(a.ShipTypeID)
				}
			}
		}
		out.List = append(out.List, o)
	}
	return out, nil
}

// killValue is the average price of a ship and all that was in it, whether it
// was destroyed or dropped. Copies of blueprints have no price of their own.
func killValue(k esidata.Killmail, prices map[int32]float64) float64 {
	var of func(items []esidata.KillItem) float64
	of = func(items []esidata.KillItem) (sum float64) {
		for _, i := range items {
			if i.Singleton != blueprintCopy {
				sum += float64(i.Destroyed+i.Dropped) * prices[i.TypeID]
			}
			sum += of(i.Items)
		}
		return sum
	}
	return prices[k.Victim.ShipTypeID] + of(k.Victim.Items)
}
