package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/industry"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	defaultShare = 10.0 // percent of a region's trade that one person gets
	sellingDays  = 7
	mostChecked  = 100 // items looked at closely
	snapshotWait = 25 * time.Second
	// oddPrice is how many times its 30-day average a price may be before it is
	// taken for a trap or a mistake.
	oddPrice = 1.5
)

type arbitrageIn struct {
	From        string   `json:"from,omitempty" jsonschema:"where to buy, default Jita: a trade hub (Jita, Amarr, Dodixie, Rens or Hek, which mean their main station), a region, solar system or station by name or ID; write region:, system: or station: before a name to say which is meant"`
	To          string   `json:"to" jsonschema:"where to sell, like from"`
	Items       string   `json:"items,omitempty" jsonschema:"up to 50 item names, separated by commas or one per line; default: everything both markets offer"`
	SellTo      string   `json:"sell_to,omitempty" jsonschema:"sell (the default): put up sell orders, at the lowest price there or the 30-day average, whichever is lower; buy: sell at once to buy orders put up there"`
	HaulPerM3   float64  `json:"haul_isk_per_m3,omitempty" jsonschema:"what hauling costs per m3; default 0"`
	HaulPercent float64  `json:"haul_percent_of_value,omitempty" jsonschema:"what hauling costs on top, as a share of the price paid for the goods, such as for collateral; default 0"`
	Budget      float64  `json:"budget_isk,omitempty" jsonschema:"most ISK to spend on one item"`
	Cargo       float64  `json:"cargo_m3,omitempty" jsonschema:"most m3 of one item"`
	Share       float64  `json:"market_share_percent,omitempty" jsonschema:"how much of the daily trade there I can get with sell orders, default 10"`
	Days        int      `json:"sell_within_days,omitempty" jsonschema:"take no more than sells in so many days with sell orders, default 7, at most 90"`
	MinMargin   float64  `json:"min_margin_percent,omitempty" jsonschema:"leave out what earns less than this share of its cost; default 0"`
	Characters  string   `json:"characters,omitempty" jsonschema:"whose skills count for tax and fee: a character name, an account label, or all (the default): the best of them"`
	SalesTax    *float64 `json:"sales_tax_percent,omitempty" jsonschema:"default: from the best Accounting skill"`
	BrokerFee   *float64 `json:"broker_fee_percent,omitempty" jsonschema:"for sell orders; default: from the best Broker Relations skill, without standings"`
	Limit       int      `json:"limit,omitempty" jsonschema:"most rows, default 20, at most 50"`
}

type arbitrageRow struct {
	Item        string   `json:"item"`
	Quantity    int64    `json:"quantity" jsonschema:"how many are worth taking"`
	LimitedBy   string   `json:"quantity_limited_by" jsonschema:"supply (at a price that leaves a profit), demand, budget or cargo"`
	BuyPrice    float64  `json:"buy_price" jsonschema:"for one, on average"`
	SellPrice   float64  `json:"sell_price" jsonschema:"for one, on average, before fees"`
	Cost        float64  `json:"cost"`
	Fees        float64  `json:"fees" jsonschema:"sales tax, and broker's fee for sell orders"`
	Hauling     float64  `json:"hauling_cost"`
	Profit      float64  `json:"profit" jsonschema:"after all of these"`
	Margin      float64  `json:"margin_percent" jsonschema:"profit as a share of cost and hauling"`
	M3          float64  `json:"m3"`
	PerM3       float64  `json:"break_even_isk_per_m3" jsonschema:"what hauling may cost per m3 in all before the profit is gone"`
	DailyVolume *float64 `json:"daily_volume_of_region,omitempty" jsonschema:"traded a day in the whole region where it is sold, over 30 days; absent when EVE did not answer"`
	Average30   float64  `json:"average_price_30_days,omitempty" jsonschema:"what it was really traded at in that region"`
	Warnings    []string `json:"warnings,omitempty"`
}

type arbitrageOut struct {
	From         placeOut       `json:"from"`
	To           placeOut       `json:"to"`
	Jumps        *int           `json:"jumps,omitempty" jsonschema:"on the shortest way through stargates, whatever its security; absent for whole regions"`
	Results      []arbitrageRow `json:"results" jsonschema:"the most profit first"`
	Omitted      int            `json:"omitted" jsonschema:"worse ones left out because of the limit"`
	Checked      int            `json:"items_checked"`
	NoProfit     int            `json:"without_profit" jsonschema:"checked, but they earn nothing, or less than min_margin_percent"`
	NoAnswer     int            `json:"no_answer" jsonschema:"not checked because EVE did not answer"`
	UnknownItems []string       `json:"unknown_items"`
	Assumptions  []string       `json:"assumptions"`
	Notes        []string       `json:"notes,omitempty"`
}

// hauler is what every item is computed with. Shares are of 1.
type hauler struct {
	toBuyers           bool
	keep               float64 // what is left of a sale after fees
	perM3, ofValue     float64
	budget, cargo      float64
	share, days, least float64
}

func (d *deps) findArbitrage(ctx context.Context, in arbitrageIn) (arbitrageOut, error) {
	out := arbitrageOut{Results: []arbitrageRow{}, UnknownItems: []string{}, Assumptions: []string{}}
	h := hauler{perM3: in.HaulPerM3, ofValue: in.HaulPercent / 100, budget: in.Budget, cargo: in.Cargo, share: cmp.Or(in.Share, defaultShare) / 100, days: float64(within(in.Days, sellingDays, 90)), least: in.MinMargin}
	for name, p := range map[string]float64{"haul_percent_of_value": in.HaulPercent, "market_share_percent": in.Share, "sales_tax_percent": deref(in.SalesTax), "broker_fee_percent": deref(in.BrokerFee)} {
		if !(p >= 0 && p <= 100) {
			return out, userErrorf("%s must be from 0 to 100", name)
		}
	}
	if !(in.HaulPerM3 >= 0 && in.Budget >= 0 && in.Cargo >= 0) {
		return out, userError("haul_isk_per_m3, budget_isk and cargo_m3 must not be negative")
	}
	switch strings.ToLower(strings.TrimSpace(in.SellTo)) {
	case "", "sell":
	case "buy":
		h.toBuyers = true
	default:
		return out, userError("sell_to must be sell or buy")
	}
	if err := d.needRef(ctx); err != nil {
		return out, err
	}
	if strings.TrimSpace(in.To) == "" {
		return out, userError("to is empty; say where to sell")
	}
	from, err := d.place(ctx, in.From)
	if err != nil {
		return out, err
	}
	to, err := d.place(ctx, in.To)
	if err != nil {
		return out, err
	}
	if from == to {
		return out, userError("from and to are the same place")
	}
	out.From, out.To = from.out(), to.out()

	accounting, relations := 0, 0
	chars, err := d.resolve(ctx, in.Characters)
	if err != nil {
		return out, err
	}
	d.freshen(ctx, chars, "skills")
	for _, c := range chars {
		levels, _, err := d.levels(ctx, c)
		if err != nil {
			return out, err
		}
		accounting, relations = max(accounting, levels[industry.SkillAccounting]), max(relations, levels[industry.SkillBrokerRelations])
	}
	tax, broker := industry.SalesTax(accounting), industry.BrokerFee(relations)
	if in.SalesTax != nil {
		tax = *in.SalesTax / 100
	}
	if in.BrokerFee != nil {
		broker = *in.BrokerFee / 100
	}
	h.keep = 1 - tax
	how := "at once to buy orders, without a broker's fee"
	if !h.toBuyers {
		h.keep -= broker
		how = fmt.Sprintf("with sell orders at the lowest sell price there or its 30-day average in the region, whichever is lower, for a broker's fee of %.3g%%; I get %.3g%% of the daily trade and sell within %g days", broker*100, h.share*100, h.days)
	}
	out.Assumptions = append(out.Assumptions, "bought at once from sell orders", "sold "+how, fmt.Sprintf("sales tax %.4g%%", tax*100))
	if h.perM3 == 0 && h.ofValue == 0 {
		out.Assumptions = append(out.Assumptions, "hauling is not counted; break_even_isk_per_m3 says what it may cost")
	} else {
		out.Assumptions = append(out.Assumptions, fmt.Sprintf("hauling %g ISK per m3 and %g%% of the price paid", h.perM3, in.HaulPercent))
	}

	phase, cancel := phases(ctx)
	defer cancel()
	var a answered
	var ids []int32
	names := map[int32]string{}
	if strings.TrimSpace(in.Items) != "" {
		l, err := d.wanted(ctx, in.Items, maxPriced)
		if err != nil {
			return out, err
		}
		ids, names, out.UnknownItems = l.ids, l.names, l.unknown
		if l.omitted > 0 {
			a.note("%d items beyond the limit of %d are left out", l.omitted, maxPriced)
		}
	} else if ids, err = d.worthHauling(phase(.55), from, to, h); err != nil {
		return out, err
	}
	out.Checked = len(ids)
	types, err := d.ref.Types(ctx, ids)
	if err != nil {
		return out, err
	}
	name, err := typeNames(ctx, d.ref, ids, func(id int32) int32 { return id })
	if err != nil {
		return out, err
	}
	var buys, sells map[int32]market.Book
	var histories map[int32]market.History
	ask := phase(1)
	a.together(
		func(a *answered) { buys = d.booksAt(ask, from, ids, a) },
		func(a *answered) { sells = d.booksAt(ask, to, ids, a) },
		func(a *answered) { histories = d.historyAt(ask, to, ids, a) })
	for _, id := range ids {
		buy, ok1 := buys[id]
		sell, ok2 := sells[id]
		if !ok1 || !ok2 {
			out.NoAnswer++
			continue
		}
		var p *market.Period
		if x, ok := histories[id]; ok {
			s := x.Over(demandDays, d.now())
			p = &s
		}
		r, ok := h.row(buy, sell, types[id], p)
		if !ok {
			out.NoProfit++
			continue
		}
		r.Item = cmp.Or(names[id], name(id))
		out.Results = append(out.Results, r)
	}
	slices.SortStableFunc(out.Results, func(x, y arbitrageRow) int { return cmp.Compare(y.Profit, x.Profit) })
	out.Results, out.Omitted = capped(out.Results, within(in.Limit, 20, 50))
	if from.system != 0 && to.system != 0 {
		gates, err := d.ref.Gates(ctx)
		if err != nil {
			return out, err
		}
		if n, ok := jumpsFrom(gates, from.system, 200, nil)[to.system]; ok {
			out.Jumps = &n
		}
	}
	out.Notes = a.Notes
	return out, nil
}

// row works out how many of an item to take, and what that earns. p is what the
// region traded, nil when it is not known.
func (h hauler) row(buy, sell market.Book, t store.RefType, p *market.Period) (r arbitrageRow, ok bool) {
	m3 := packaged(t)
	most, limit := int64(math.MaxInt64), ""
	cut := func(n float64, why string) {
		if n < float64(most) {
			most, limit = int64(max(n, 0)), why
		}
	}
	if h.cargo > 0 && m3 > 0 {
		cut(math.Floor(h.cargo/m3), "cargo")
	}
	var buyers []market.Order
	if h.toBuyers {
		// Those that want several at once are left out, to be on the safe side.
		buyers = slices.DeleteFunc(slices.Clone(sell.Side(true)), func(o market.Order) bool { return o.Min > 1 })
	} else {
		q := sell.Quote()
		if q.Sell == 0 {
			return r, false
		}
		price := q.Sell
		if p != nil {
			cut(math.Floor(p.PerDay*h.share*h.days), "demand")
			if p.Average > 0 && price > p.Average {
				price = p.Average
			}
			if p.Average > 0 && q.Sell > oddPrice*p.Average {
				r.Warnings = append(r.Warnings, "the lowest sell order there is far above what it is traded at, so it counts at its 30-day average")
			}
		} else {
			r.Warnings = append(r.Warnings, "demand is not known, so the quantity is not limited by it")
		}
		buyers = []market.Order{{Price: price, Remain: math.MaxInt64}}
	}
	var paid, got float64
	why := "supply"
trading:
	for _, s := range buy.Side(false) {
		for left := s.Remain; left > 0; {
			if len(buyers) == 0 {
				why = "demand"
				break trading
			}
			b := &buyers[0]
			if b.Price*h.keep <= s.Price*(1+h.ofValue)+m3*h.perM3 { // and so are all that are left
				break trading
			}
			n := min(left, b.Remain)
			full := false
			if can := most - r.Quantity; can <= n {
				n, why, full = can, limit, true
			}
			if h.budget > 0 {
				if can := int64((h.budget - paid) / s.Price); can < n {
					n, why, full = can, "budget", true
				}
			}
			r.Quantity, paid, got = r.Quantity+n, paid+float64(n)*s.Price, got+float64(n)*b.Price
			if full {
				break trading
			}
			left -= n
			if b.Remain -= n; b.Remain == 0 {
				buyers = buyers[1:]
			}
		}
	}
	if r.Quantity == 0 {
		return r, false
	}
	n := float64(r.Quantity)
	r.LimitedBy, r.BuyPrice, r.SellPrice, r.Cost, r.M3 = why, isk(paid/n), isk(got/n), isk(paid), isk(m3*n)
	r.Fees, r.Hauling = isk(got*(1-h.keep)), isk(m3*n*h.perM3+paid*h.ofValue)
	r.Profit = isk(got - r.Fees - paid - r.Hauling)
	r.Margin = *percent(r.Profit / (paid + r.Hauling))
	if m3 > 0 {
		r.PerM3 = isk((r.Profit + m3*n*h.perM3) / (m3 * n))
	}
	if p != nil {
		v := isk(p.PerDay)
		r.DailyVolume, r.Average30 = &v, isk(p.Average)
	}
	return r, r.Profit > 0 && r.Margin >= h.least
}

// worthHauling are the items that look best from all orders of both regions.
func (d *deps) worthHauling(ctx context.Context, from, to marketPlace, h hauler) ([]int32, error) {
	wctx, cancel := context.WithTimeout(ctx, snapshotWait)
	defer cancel()
	type result struct {
		s   *market.Snapshot
		err error
	}
	other := make(chan result, 1)
	go func() { // both at once
		s, err := d.market.Snapshot(wctx, to.region)
		other <- result{s, err}
	}()
	buy, err := d.market.Snapshot(wctx, from.region)
	r := <-other
	if err = errors.Join(err, r.err); err != nil {
		if errors.Is(err, market.ErrLoading) {
			return nil, noData{userErrorf("all orders of %s and %s are still being read, which takes about a minute for the biggest region; ask the same again in a minute, or name items", from.regionName, to.regionName)}
		}
		return nil, noData{noAnswer(err)}
	}
	averages := d.averages(ctx)
	estimate := map[int32]float64{}
	for id, spots := range buy.Spots {
		if id == market.PLEX {
			continue
		}
		b, s := from.quote(spots), to.quote(r.s.Spots[id])
		price, n := s.Sell, float64(min(b.SellVolume, max(s.SellVolume, s.BuyVolume)))
		if h.toBuyers {
			price, n = s.Buy, float64(min(b.SellVolume, s.BuyVolume))
		} else if avg := averages[id]; avg > 0 {
			price = min(price, oddPrice*avg)
		}
		if b.Sell == 0 || price == 0 {
			continue
		}
		if h.budget > 0 {
			n = min(n, h.budget/b.Sell)
		}
		each := price*h.keep - b.Sell*(1+h.ofValue)
		if each > 0 && each >= b.Sell*h.least/100 {
			estimate[id] = each * n
		}
	}
	ids := make([]int32, 0, len(estimate))
	for id := range estimate {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(x, y int32) int { return cmp.Or(cmp.Compare(estimate[y], estimate[x]), cmp.Compare(x, y)) })
	return ids[:min(len(ids), mostChecked)], nil
}
