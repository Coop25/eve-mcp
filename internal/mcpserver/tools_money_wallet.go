package mcpserver

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/security"
)

type walletIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	Days       int    `json:"days,omitempty" jsonschema:"how many days back, 30 by default. EVE gives 30 days; older entries are there as far as this server has collected them"`
	Filter     string `json:"filter,omitempty" jsonschema:"only entries whose type, description or reason contains this text, such as bounty or insurance"`
	Limit      int    `json:"limit,omitempty" jsonschema:"most entries to list, 30 by default, up to 120"`
}

type walletCharacter struct {
	Character string  `json:"character"`
	Balance   float64 `json:"balance"`
	Income    float64 `json:"income"`
	Spending  float64 `json:"spending"`
}

type walletType struct {
	Type     string  `json:"type"`
	Income   float64 `json:"income"`
	Spending float64 `json:"spending"`
	Entries  int     `json:"entries"`
}

type walletEntry struct {
	Time        string   `json:"time"`
	Character   string   `json:"character"`
	Type        string   `json:"type"`
	Amount      float64  `json:"amount" jsonschema:"negative when paid"`
	Balance     *float64 `json:"balance,omitempty"`
	With        string   `json:"with,omitempty" jsonschema:"the other party"`
	Description string   `json:"description,omitempty"`
	Reason      string   `json:"reason,omitempty" jsonschema:"written by whoever paid"`
}

type walletOut struct {
	Balance    float64           `json:"balance" jsonschema:"of all these characters together"`
	Days       int               `json:"days"`
	Income     float64           `json:"income" jsonschema:"without what my characters sent each other"`
	Spending   float64           `json:"spending" jsonschema:"without what my characters sent each other"`
	Characters []walletCharacter `json:"characters"`
	ByType     []walletType      `json:"by_type"`
	Entries    []walletEntry     `json:"entries"`
	Omitted    int               `json:"omitted"`
	Notes      []string          `json:"notes,omitempty"`
	DataAsOf   string            `json:"data_as_of"`
}

// ownTransfer stands for ISK that one of the user's characters gave another.
const ownTransfer = "transfer between my characters"

func (d *deps) getWallet(ctx context.Context, in walletIn) (walletOut, error) {
	out := walletOut{Days: within(in.Days, 30, maxDays), Characters: []walletCharacter{}, ByType: []walletType{}, Entries: []walletEntry{}}
	chars, asOf, notes, err := d.gather(ctx, in.Characters, "wallet", "wallet_journal")
	if err != nil {
		return out, err
	}
	out.DataAsOf, out.Notes = asOf, notes
	mine := map[int64]bool{}
	all, err := d.st.ListCharacters(ctx)
	if err != nil {
		return out, err
	}
	for _, c := range all {
		mine[c.ID] = true
	}
	type entry struct {
		esidata.JournalEntry
		char  int // of chars
		other int64
		kind  string
	}
	var entries []entry
	types := map[string]*walletType{}
	since := d.now().AddDate(0, 0, -out.Days)
	for i, c := range chars {
		w := walletCharacter{Character: security.Sanitize(c.Name)}
		if w.Balance, err = storedDoc[float64](ctx, d, c.ID, "wallet"); err != nil {
			return out, err
		}
		list, err := recordsAs[esidata.JournalEntry](ctx, d, c.ID, "wallet_journal", since)
		if err != nil {
			return out, err
		}
		for _, j := range list {
			e := entry{j, i, j.SecondPartyID, strings.ReplaceAll(security.Sanitize(j.RefType), "_", " ")}
			if e.other == c.ID {
				e.other = j.FirstPartyID
			}
			own := j.RefType == "player_donation" && e.other != c.ID && mine[e.other]
			if own {
				e.kind = ownTransfer
			}
			if !contains(e.kind, in.Filter) && !contains(j.RefType, in.Filter) && !contains(security.Sanitize(j.Description), in.Filter) && !contains(security.Sanitize(j.Reason), in.Filter) {
				continue
			}
			entries = append(entries, e)
			t := types[e.kind]
			if t == nil {
				t = &walletType{Type: e.kind}
				types[e.kind] = t
			}
			t.Entries++
			income, spending := max(j.Amount, 0), max(-j.Amount, 0)
			t.Income += income
			t.Spending += spending
			w.Income += income
			w.Spending += spending
			if !own {
				out.Income += income
				out.Spending += spending
			}
		}
		out.Balance += w.Balance
		w.Balance, w.Income, w.Spending = isk(w.Balance), isk(w.Income), isk(w.Spending)
		out.Characters = append(out.Characters, w)
	}
	out.Balance, out.Income, out.Spending = isk(out.Balance), isk(out.Income), isk(out.Spending)
	slices.SortFunc(out.Characters, func(a, b walletCharacter) int { return cmp.Compare(b.Balance, a.Balance) })
	for _, t := range types {
		t.Income, t.Spending = isk(t.Income), isk(t.Spending)
		out.ByType = append(out.ByType, *t)
	}
	slices.SortFunc(out.ByType, func(a, b walletType) int {
		return cmp.Or(cmp.Compare(max(b.Income, b.Spending), max(a.Income, a.Spending)), cmp.Compare(a.Type, b.Type))
	})
	slices.SortStableFunc(entries, func(a, b entry) int { return cmp.Or(b.Date.Compare(a.Date), cmp.Compare(b.ID, a.ID)) })
	entries, out.Omitted = capped(entries, within(in.Limit, 30, 120))
	var others []int64
	for _, e := range entries {
		if e.other > 0 && e.other < playerPlace {
			others = append(others, e.other)
		}
	}
	nctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	if len(entries) > 0 {
		names := d.lookUp(nctx, chars[entries[0].char].ID, others)
		for _, e := range entries {
			out.Entries = append(out.Entries, walletEntry{Time: rfc3339(e.Date), Character: security.Sanitize(chars[e.char].Name), Type: e.kind, Amount: isk(e.Amount),
				Balance: e.Balance, With: security.Sanitize(names[e.other].Name), Description: security.Sanitize(e.Description), Reason: security.Sanitize(e.Reason)})
		}
	}
	return out, nil
}
