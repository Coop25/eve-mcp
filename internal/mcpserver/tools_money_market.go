package mcpserver

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/security"
)

// jitaStation is the one Market.Jita is about.
const jitaStation = 60003760

const maxEnded = 20

type activityIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	Item       string `json:"item,omitempty" jsonschema:"only items whose name contains this text"`
	Days       int    `json:"days,omitempty" jsonschema:"how many days back for what was bought, sold and ended, 30 by default"`
	Limit      int    `json:"limit,omitempty" jsonschema:"most orders and items to list, 40 of each by default, up to 100"`
}

type orderOut struct {
	Character string  `json:"character"`
	Item      string  `json:"item"`
	Side      string  `json:"side" jsonschema:"buy or sell"`
	Price     float64 `json:"price"`
	Remaining int64   `json:"remaining"`
	Total     int64   `json:"total"`
	Value     float64 `json:"value" jsonschema:"price times remaining"`
	Location  string  `json:"location"`
	Expires   string  `json:"expires"`
	JitaPrice float64 `json:"jita_price,omitempty" jsonschema:"the best price in Jita on the same side"`
	State     string  `json:"state" jsonschema:"best_price, undercut (sell) or outbid (buy) for orders in Jita 4-4; elsewhere for others, where only jita_price is known; unknown when Jita was not looked up"`
	Corp      bool    `json:"for_corporation,omitempty"`
}

type endedOut struct {
	Character string  `json:"character"`
	Item      string  `json:"item"`
	Side      string  `json:"side"`
	Price     float64 `json:"price"`
	Remaining int64   `json:"remaining"`
	Total     int64   `json:"total"`
	State     string  `json:"state" jsonschema:"filled, expired or cancelled"`
	Ended     string  `json:"ended" jsonschema:"for a filled or cancelled order, when this server noticed; if it had ended before the first sync, when it was issued"`
}

type tradeOut struct {
	Item       string   `json:"item"`
	Bought     int64    `json:"bought"`
	BoughtISK  float64  `json:"bought_isk"`
	Sold       int64    `json:"sold"`
	SoldISK    float64  `json:"sold_isk"`
	AverageBuy float64  `json:"average_buy_price,omitempty" jsonschema:"over all purchases this server knows of, also earlier ones"`
	Profit     *float64 `json:"estimated_profit,omitempty" jsonschema:"absent when nothing was sold or no purchase is known"`
}

type activityOut struct {
	Orders         []orderOut `json:"orders"`
	OrdersOmitted  int        `json:"orders_omitted"`
	SellOrderValue float64    `json:"sell_order_value"`
	BuyOrderEscrow float64    `json:"buy_order_escrow"`
	Ended          []endedOut `json:"ended_orders"`
	EndedOmitted   int        `json:"ended_omitted"`
	Days           int        `json:"days"`
	Trades         []tradeOut `json:"trades"`
	TradesOmitted  int        `json:"trades_omitted"`
	BoughtISK      float64    `json:"bought_isk"`
	SoldISK        float64    `json:"sold_isk"`
	Profit         float64    `json:"estimated_profit"`
	Fees           *float64   `json:"taxes_and_fees,omitempty" jsonschema:"sales tax and broker fees of the period; absent with an item filter, since EVE does not say what they were for"`
	ProfitHow      string     `json:"profit_how"`
	Notes          []string   `json:"notes,omitempty"`
	DataAsOf       string     `json:"data_as_of"`
}

func side(buy bool) string {
	if buy {
		return "buy"
	}
	return "sell"
}

func (d *deps) getMarketActivity(ctx context.Context, in activityIn) (activityOut, error) {
	out := activityOut{Orders: []orderOut{}, Ended: []endedOut{}, Trades: []tradeOut{}, Days: within(in.Days, 30, maxDays),
		ProfitHow: "units sold times (average sale price of the period minus average price of all known purchases), before taxes and fees; units sold beyond what is known to have been bought are left out, as they may have been built or looted"}
	chars, asOf, notes, err := d.gather(ctx, in.Characters, "orders", "order_history", "wallet_transactions", "wallet_journal")
	if err != nil {
		return out, err
	}
	out.DataAsOf = asOf
	since := d.now().AddDate(0, 0, -out.Days)
	type order struct {
		esidata.Order
		char  int // of chars
		ended time.Time
	}
	type trade struct {
		typeID                    int32
		bought, sold, everBought  int64
		boughtISK, soldISK, spent float64
	}
	var open, ended []order
	var fees float64
	trades := map[int32]*trade{}
	var ids []int32
	for i, c := range chars {
		current, err := storedDoc[[]esidata.Order](ctx, d, c.ID, "orders")
		if err != nil {
			return out, err
		}
		past, err := d.st.Records(ctx, c.ID, "order_history", since, 0)
		if err != nil {
			return out, err
		}
		txs, err := recordsAs[esidata.Transaction](ctx, d, c.ID, "wallet_transaction", time.Time{})
		if err != nil {
			return out, err
		}
		journal, err := recordsAs[esidata.JournalEntry](ctx, d, c.ID, "wallet_journal", since)
		if err != nil {
			return out, err
		}
		for _, o := range current {
			open = append(open, order{Order: o, char: i})
			ids = append(ids, o.TypeID)
		}
		for _, r := range past {
			o := order{char: i, ended: r.At}
			if err := json.Unmarshal(r.Body, &o.Order); err != nil {
				return out, err
			}
			ended = append(ended, o)
			ids = append(ids, o.TypeID)
		}
		for _, t := range txs {
			if !t.IsPersonal {
				continue
			}
			s := trades[t.TypeID]
			if s == nil {
				s = &trade{typeID: t.TypeID}
				trades[t.TypeID] = s
				ids = append(ids, t.TypeID)
			}
			total, recent := t.UnitPrice*float64(t.Quantity), !t.Date.Before(since)
			switch {
			case t.IsBuy:
				s.everBought += t.Quantity
				s.spent += total
				if recent {
					s.bought += t.Quantity
					s.boughtISK += total
				}
			case recent:
				s.sold += t.Quantity
				s.soldISK += total
			}
		}
		for _, j := range journal {
			if slices.Contains([]string{"transaction_tax", "brokers_fee", "market_provider_tax"}, j.RefType) {
				fees -= j.Amount
			}
		}
	}
	names, err := typeNames(ctx, d.ref, ids, func(id int32) int32 { return id })
	if err != nil {
		return out, err
	}
	limit := within(in.Limit, 40, 100)
	other := func(o order) bool { return !contains(names(o.TypeID), in.Item) }

	open = slices.DeleteFunc(open, other)
	for _, o := range open {
		switch {
		case o.IsCorporation:
		case o.IsBuy:
			out.BuyOrderEscrow += o.Escrow
		default:
			out.SellOrderValue += o.Price * float64(o.VolumeRemain)
		}
	}
	out.BuyOrderEscrow, out.SellOrderValue = isk(out.BuyOrderEscrow), isk(out.SellOrderValue)
	slices.SortStableFunc(open, func(a, b order) int {
		return cmp.Or(cmp.Compare(b.Price*float64(b.VolumeRemain), a.Price*float64(a.VolumeRemain)), cmp.Compare(a.ID, b.ID))
	})
	open, out.OrdersOmitted = capped(open, limit)
	nctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	jita := map[int32]market.Quote{}
	if len(open) > 0 {
		var ask []int32
		for _, o := range open {
			if !slices.Contains(ask, o.TypeID) {
				ask = append(ask, o.TypeID)
			}
		}
		if jita, err = d.market.Jita(nctx, ask); err != nil {
			notes = append(notes, "Jita's prices are not available right now")
		}
	}
	places := map[int64]place{}
	for i, c := range chars {
		var at []int64
		for _, o := range open {
			if o.char == i && !slices.Contains(at, o.LocationID) {
				at = append(at, o.LocationID)
			}
		}
		d.addPlaces(nctx, c.ID, at, places)
	}
	for _, o := range open {
		q, known := jita[o.TypeID]
		v := orderOut{Character: security.Sanitize(chars[o.char].Name), Item: names(o.TypeID), Side: side(o.IsBuy), Price: o.Price, Remaining: o.VolumeRemain, Total: o.VolumeTotal,
			Value: isk(o.Price * float64(o.VolumeRemain)), Location: places[o.LocationID].Name, Expires: rfc3339(o.Issued.AddDate(0, 0, o.Duration)),
			JitaPrice: q.Sell, State: "best_price", Corp: o.IsCorporation}
		if o.IsBuy {
			v.JitaPrice = q.Buy
		}
		switch {
		case !known:
			v.State = "unknown"
		case o.LocationID != jitaStation && o.TypeID != market.PLEX: // which has one market for all of EVE
			v.State = "elsewhere"
		case o.IsBuy && o.Price < q.Buy:
			v.State = "outbid"
		case !o.IsBuy && q.Sell > 0 && o.Price > q.Sell:
			v.State = "undercut"
		}
		out.Orders = append(out.Orders, v)
	}

	ended = slices.DeleteFunc(ended, other)
	slices.SortStableFunc(ended, func(a, b order) int { return b.ended.Compare(a.ended) })
	ended, out.EndedOmitted = capped(ended, maxEnded)
	for _, o := range ended {
		state := security.Sanitize(o.State)
		if o.VolumeRemain == 0 {
			state = "filled"
		}
		out.Ended = append(out.Ended, endedOut{Character: security.Sanitize(chars[o.char].Name), Item: names(o.TypeID), Side: side(o.IsBuy), Price: o.Price,
			Remaining: o.VolumeRemain, Total: o.VolumeTotal, State: state, Ended: rfc3339(o.ended)})
	}

	for _, s := range trades {
		if s.bought == 0 && s.sold == 0 || !contains(names(s.typeID), in.Item) {
			continue
		}
		t := tradeOut{Item: names(s.typeID), Bought: s.bought, BoughtISK: isk(s.boughtISK), Sold: s.sold, SoldISK: isk(s.soldISK)}
		if s.everBought > 0 {
			cost := s.spent / float64(s.everBought)
			t.AverageBuy = isk(cost)
			if s.sold > 0 {
				p := isk((s.soldISK/float64(s.sold) - cost) * float64(min(s.sold, s.everBought)))
				t.Profit = &p
				out.Profit += p
			}
		}
		out.BoughtISK += s.boughtISK
		out.SoldISK += s.soldISK
		out.Trades = append(out.Trades, t)
	}
	out.BoughtISK, out.SoldISK, out.Profit = isk(out.BoughtISK), isk(out.SoldISK), isk(out.Profit)
	if in.Item == "" {
		fees = isk(fees)
		out.Fees = &fees
	}
	slices.SortFunc(out.Trades, func(a, b tradeOut) int {
		return cmp.Or(cmp.Compare(b.BoughtISK+b.SoldISK, a.BoughtISK+a.SoldISK), cmp.Compare(a.Item, b.Item))
	})
	out.Trades, out.TradesOmitted = capped(out.Trades, limit)
	out.Notes = notes
	return out, nil
}
