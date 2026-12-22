package mcpserver

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

const maxItemsShown = 15

type contractsIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	State      string `json:"state,omitempty" jsonschema:"open (the default: also in progress, and expired but not taken back), finished, failed (also cancelled and rejected) or all"`
	Limit      int    `json:"limit,omitempty" jsonschema:"most contracts to list, 25 by default, up to 40"`

	// attention picks those that need the user, for the daily brief.
	attention bool
}

type contractItem struct {
	Item          string `json:"item"`
	Quantity      int64  `json:"quantity"`
	BlueprintCopy bool   `json:"blueprint_copy,omitempty"`
}

type contractOut struct {
	ContractID     int64          `json:"contract_id"`
	Characters     []string       `json:"characters" jsonschema:"my characters that see this contract"`
	Type           string         `json:"type"`
	State          string         `json:"state"`
	Title          string         `json:"title,omitempty" jsonschema:"written by the issuer"`
	Issuer         string         `json:"issuer"`
	ForCorporation string         `json:"issued_for_corporation,omitempty"`
	Availability   string         `json:"availability"`
	Assignee       string         `json:"assignee,omitempty"`
	Acceptor       string         `json:"acceptor,omitempty"`
	Price          float64        `json:"price,omitempty" jsonschema:"what the acceptor pays; the starting bid of an auction"`
	Buyout         float64        `json:"buyout,omitempty"`
	Reward         float64        `json:"reward,omitempty" jsonschema:"what the acceptor gets"`
	Collateral     float64        `json:"collateral,omitempty"`
	Volume         float64        `json:"volume,omitempty" jsonschema:"in m3"`
	From           string         `json:"from,omitempty"`
	To             string         `json:"to,omitempty"`
	Issued         string         `json:"issued"`
	Expires        string         `json:"expires"`
	Accepted       string         `json:"accepted,omitempty"`
	Completed      string         `json:"completed,omitempty"`
	DaysToComplete int            `json:"days_to_complete,omitempty"`
	Items          []contractItem `json:"items,omitempty" jsonschema:"what the issuer gives"`
	Wanted         []contractItem `json:"items_wanted,omitempty" jsonschema:"what the issuer wants for it"`
	ItemsOmitted   int            `json:"items_omitted,omitempty"`
	ItemsValue     float64        `json:"items_value,omitempty" jsonschema:"of what the issuer gives, at EVE's average price, without blueprint copies"`
	ItemsUnknown   bool           `json:"items_unknown,omitempty" jsonschema:"EVE has not shown the items (yet)"`
}

type contractsOut struct {
	Contracts []contractOut `json:"contracts"`
	Omitted   int           `json:"omitted"`
	Notes     []string      `json:"notes,omitempty"`
	DataAsOf  string        `json:"data_as_of"`
}

// contractState is a contract's state in words, and the filter it is under.
// listed is whether EVE still tells about it.
func contractState(c esidata.Contract, listed bool, now time.Time) (state, group string) {
	switch c.Status {
	case "outstanding", "in_progress":
		switch {
		case !listed:
			return "no longer listed by EVE", "failed"
		case c.Status == "outstanding" && c.Expires.Before(now):
			return "expired", "open"
		}
		return strings.ReplaceAll(c.Status, "_", " "), "open"
	case "finished", "finished_issuer", "finished_contractor":
		return strings.ReplaceAll(c.Status, "_", " "), "finished"
	}
	return security.Sanitize(c.Status), "failed"
}

func (d *deps) getContracts(ctx context.Context, in contractsIn) (contractsOut, error) {
	out := contractsOut{Contracts: []contractOut{}}
	want := strings.ToLower(strings.TrimSpace(in.State))
	if want == "" {
		want = "open"
	}
	if !slices.Contains([]string{"open", "finished", "failed", "all"}, want) {
		return out, userErrorf("unknown state %q; use open, finished, failed or all", security.Sanitize(in.State))
	}
	chars, asOf, notes, err := d.gather(ctx, in.Characters, "contracts")
	if err != nil {
		return out, err
	}
	out.DataAsOf, out.Notes = asOf, notes
	type contract struct {
		esidata.Contract
		state string
		chars []int // of chars; the first one's copy is used
	}
	var found []*contract
	byID := map[int64]*contract{}
	for i, c := range chars {
		listed, err := storedDoc[[]int64](ctx, d, c.ID, "contracts")
		if err != nil {
			return out, err
		}
		list, err := recordsAs[esidata.Contract](ctx, d, c.ID, "contract", time.Time{})
		if err != nil {
			return out, err
		}
		for _, k := range list {
			state, group := contractState(k, slices.Contains(listed, k.ID), d.now())
			if want != "all" && want != group {
				continue
			}
			if in.attention && k.Status == "outstanding" && !k.Expires.Before(d.now().Add(briefDay)) &&
				!slices.ContainsFunc(chars, func(c store.Character) bool { return c.ID == k.AssigneeID }) {
				continue
			}
			if have := byID[k.ID]; have != nil {
				have.chars = append(have.chars, i)
				continue
			}
			byID[k.ID] = &contract{k, state, []int{i}}
			found = append(found, byID[k.ID])
		}
	}
	slices.SortStableFunc(found, func(a, b *contract) int {
		if in.attention {
			return a.Expires.Compare(b.Expires)
		}
		return b.Issued.Compare(a.Issued)
	})
	found, out.Omitted = capped(found, within(in.Limit, 25, 40))
	if len(found) == 0 {
		return out, nil
	}

	nctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	prices := d.averages(ctx)
	var people []int64
	places := map[int64]place{}
	items := map[int64][]esidata.ContractItem{}
	var flat []esidata.ContractItem
	for i, c := range chars {
		var at []int64
		for _, k := range found {
			if k.chars[0] != i {
				continue
			}
			people = append(people, k.IssuerID, k.AssigneeID, k.AcceptorID)
			if k.ForCorporation {
				people = append(people, k.IssuerCorporationID)
			}
			at = append(at, k.StartLocationID, k.EndLocationID)
			for _, j := range k.chars { // one of them may have seen the items when another has not
				list, ok, err := syncer.ContractItems(ctx, d.st, chars[j].ID, k.ID)
				if err != nil {
					return out, err
				}
				if ok {
					items[k.ID] = list
					flat = append(flat, list...)
					break
				}
			}
		}
		slices.Sort(at)
		d.addPlaces(nctx, c.ID, slices.Compact(at), places)
	}
	names, err := typeNames(ctx, d.ref, flat, func(i esidata.ContractItem) int32 { return i.TypeID })
	if err != nil {
		return out, err
	}
	who := d.lookUp(nctx, chars[0].ID, slices.DeleteFunc(people, func(id int64) bool { return id <= 0 }))
	person := func(id int64) string {
		if n := security.Sanitize(who[id].Name); n != "" || id <= 0 {
			return n
		}
		return "unknown"
	}
	for _, k := range found {
		v := contractOut{ContractID: k.ID, Type: strings.ReplaceAll(security.Sanitize(k.Type), "_", " "), State: k.state, Title: security.Sanitize(k.Title), Issuer: person(k.IssuerID),
			Availability: security.Sanitize(k.Availability), Assignee: person(k.AssigneeID), Acceptor: person(k.AcceptorID),
			Price: k.Price, Buyout: k.Buyout, Reward: k.Reward, Collateral: k.Collateral, Volume: k.Volume,
			From: places[k.StartLocationID].Name, To: places[k.EndLocationID].Name, Issued: rfc3339(k.Issued), Expires: rfc3339(k.Expires), DaysToComplete: k.DaysToComplete}
		if k.ForCorporation {
			v.ForCorporation = person(k.IssuerCorporationID)
		}
		if v.To == v.From {
			v.To = ""
		}
		if k.Accepted != nil {
			v.Accepted = rfc3339(*k.Accepted)
		}
		if k.Completed != nil {
			v.Completed = rfc3339(*k.Completed)
		}
		for _, i := range k.chars {
			v.Characters = append(v.Characters, security.Sanitize(chars[i].Name))
		}
		list, ok := items[k.ID]
		v.ItemsUnknown = !ok && k.Type != "courier"
		for i, it := range list {
			if i >= maxItemsShown {
				v.ItemsOmitted++
				continue
			}
			o := contractItem{names(it.TypeID), it.Quantity, it.RawQuantity == -2}
			if it.Included {
				v.Items = append(v.Items, o)
			} else {
				v.Wanted = append(v.Wanted, o)
			}
		}
		value, _ := syncer.ItemsValue(list, prices)
		v.ItemsValue = isk(value)
		out.Contracts = append(out.Contracts, v)
	}
	return out, nil
}
