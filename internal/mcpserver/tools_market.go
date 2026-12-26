package mcpserver

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/market"
)

const (
	mostHistories = 10
	mostMarkets   = 8
	mostCells     = 160 // items times markets
	demandDays    = 30  // over which the daily volume counts
)

// marketTools are about markets anywhere. What they tell is public, so they
// need no character.
func (d *deps) marketTools() []tool {
	return []tool{
		newTool("get_market_history", "Get what up to 10 items were really traded at in a region: average, highest and lowest price, volume a day and the price trend over 7, 30 and 90 days, and single days on request. "+
			"EVE keeps this for whole regions only.",
			Public, guarded(d, "get_market_history", d.getMarketHistory)),
		newTool("compare_markets", "Compare up to 20 items between markets, by default the five trade hubs: lowest sell and highest buy price, spread, what buying a quantity costs, what is on offer, daily volume and how liquid the market is. "+
			"Give one market to look at its spreads and liquidity only.",
			Public, guarded(d, "compare_markets", d.compareMarkets)),
		newTool("find_arbitrage", "Find items to buy at one market and sell at another for a profit after sales tax, broker's fee and hauling. Give items, or leave them out to search everything both markets offer. "+
			"Quantities are limited by what is on offer, by demand and by budget and cargo space if given. Ask the user what hauling costs them; without it break_even_isk_per_m3 tells what it may cost.",
			Public, guarded(d, "find_arbitrage", d.findArbitrage)),
	}
}

type historyIn struct {
	Items  string `json:"items" jsonschema:"up to 10 item names, separated by commas or one per line"`
	Market string `json:"market,omitempty" jsonschema:"where; default Jita, which means its region The Forge. Can be a region, or a hub, system or station in it"`
	Days   int    `json:"days,omitempty" jsonschema:"also list the last so many days one by one, up to 90"`
}

type periodOut struct {
	Days         int      `json:"days"`
	Average      float64  `json:"average_price,omitempty" jsonschema:"of all that were traded; absent when none were"`
	Highest      float64  `json:"highest_price,omitempty"`
	Lowest       float64  `json:"lowest_price,omitempty"`
	Volume       int64    `json:"volume"`
	PerDay       float64  `json:"daily_volume" jsonschema:"on average, over all days"`
	OrdersPerDay float64  `json:"daily_orders" jsonschema:"orders that traded in a day, on average"`
	Traded       int      `json:"days_traded" jsonschema:"on how many of the days there was any trade"`
	Trend        *float64 `json:"price_trend_percent,omitempty" jsonschema:"change of the price over the period along the line that fits the days best; absent with fewer than 3 days traded"`
}

type dayOut struct {
	Date    string  `json:"date"`
	Average float64 `json:"average"`
	Highest float64 `json:"highest"`
	Lowest  float64 `json:"lowest"`
	Volume  int64   `json:"volume"`
	Orders  int64   `json:"orders"`
}

type historyItem struct {
	Item     string      `json:"item"`
	NoAnswer bool        `json:"no_answer,omitempty"`
	Periods  []periodOut `json:"periods" jsonschema:"the last 7, 30 and 90 days"`
	Days     []dayOut    `json:"days,omitempty" jsonschema:"the newest last; days without trade are missing"`
	From     string      `json:"updated,omitempty" jsonschema:"when EVE made this history"`
	Until    string      `json:"next_update,omitempty"`
}

type historyOut struct {
	Region       string        `json:"region"`
	RegionID     int64         `json:"region_id"`
	LastDay      string        `json:"last_day" jsonschema:"the last day the periods count; EVE adds one at 11:05 EVE time"`
	Items        []historyItem `json:"items"`
	UnknownItems []string      `json:"unknown_items"`
	Omitted      int           `json:"omitted" jsonschema:"items beyond the limit"`
	Notes        []string      `json:"notes,omitempty"`
}

func periodOf(h market.History, days int, now time.Time) periodOut {
	p := h.Over(days, now)
	return periodOut{Days: days, Average: isk(p.Average), Highest: p.Highest, Lowest: p.Lowest, Volume: p.Volume, PerDay: isk(p.PerDay), OrdersPerDay: isk(p.OrdersPerDay), Traded: p.Traded, Trend: p.Trend}
}

func (d *deps) getMarketHistory(ctx context.Context, in historyIn) (historyOut, error) {
	out := historyOut{Items: []historyItem{}, UnknownItems: []string{}}
	if in.Days < 0 || in.Days > 90 {
		return out, userError("days must be from 1 to 90")
	}
	l, err := d.wanted(ctx, in.Items, mostHistories)
	if err != nil {
		return out, err
	}
	p, err := d.place(ctx, in.Market)
	if err != nil {
		return out, err
	}
	now := d.now()
	last := market.LastDay(now)
	out.Region, out.RegionID, out.LastDay, out.UnknownItems, out.Omitted = p.regionName, p.region, last.Format(time.DateOnly), l.unknown, l.omitted
	var a answered
	if p.scope != inRegion {
		a.note("EVE has no history for single stations or systems; this is all of %s", p.regionName)
	}
	histories := d.historyAt(ctx, p, l.ids, &a)
	for _, id := range l.ids {
		h, ok := histories[id]
		r := historyItem{Item: l.names[id], NoAnswer: !ok, Periods: []periodOut{}}
		if ok {
			for _, days := range []int{7, 30, 90} {
				r.Periods = append(r.Periods, periodOf(h, days, now))
			}
			for _, x := range h.Days {
				if in.Days > 0 && !x.Date.Before(last.AddDate(0, 0, 1-in.Days)) {
					r.Days = append(r.Days, dayOut{x.Date.Format(time.DateOnly), x.Average, x.Highest, x.Lowest, x.Volume, x.Orders})
				}
			}
			r.From, r.Until = optionalTime(h.Updated), optionalTime(h.Expires)
		}
		out.Items = append(out.Items, r)
	}
	out.Notes = a.Notes
	return out, nil
}

// Liquidity says how easily an item is sold, from what its region traded over
// demandDays.
const liquidityHelp = "from the region's last 30 days: high is trade on 25 days or more and 1 billion ISK a day; medium 15 days and 100 million; low less; none no trade at all"

func liquidity(p market.Period) string {
	turnover := p.PerDay * p.Average
	switch {
	case p.Traded == 0:
		return "none"
	case p.Traded >= 25 && turnover >= 1e9:
		return "high"
	case p.Traded >= 15 && turnover >= 1e8:
		return "medium"
	}
	return "low"
}

type compareIn struct {
	Items   string `json:"items" jsonschema:"up to 20 item names, separated by commas or one per line, each with an optional quantity"`
	Markets string `json:"markets,omitempty" jsonschema:"up to 8 places, separated by commas or one per line; default: the five trade hubs. Each can be a trade hub (its main station), a region, a solar system or a station, by name or ID; write region:, system: or station: before a name to say which is meant"`
}

type marketCell struct {
	Market        string       `json:"market"`
	NoAnswer      bool         `json:"no_answer,omitempty" jsonschema:"EVE did not answer, so nothing is known about its orders"`
	LowestSell    float64      `json:"lowest_sell,omitempty"`
	HighestBuy    float64      `json:"highest_buy,omitempty"`
	Spread        *float64     `json:"spread_percent,omitempty" jsonschema:"by how much the lowest sell is above the highest buy, as a share of the lowest sell"`
	SellAvailable int64        `json:"sell_available"`
	BuyWanted     int64        `json:"buy_wanted"`
	SellOrders    int          `json:"sell_orders"`
	BuyOrders     int          `json:"buy_orders"`
	Purchase      *purchaseOut `json:"purchase,omitempty" jsonschema:"buying the quantity there at once"`
	DailyVolume   *float64     `json:"daily_volume_of_region,omitempty" jsonschema:"traded a day in the whole region, over 30 days; absent when EVE did not answer"`
	DaysOfSupply  *float64     `json:"days_of_supply,omitempty" jsonschema:"what is for sale at the market, divided by daily_volume_of_region"`
	Liquidity     string       `json:"liquidity,omitempty"`
	From          string       `json:"prices_from,omitempty"`
}

type comparedItem struct {
	Item       string       `json:"item"`
	Quantity   int64        `json:"quantity"`
	Markets    []marketCell `json:"markets"`
	CheapestAt string       `json:"cheapest_to_buy_at,omitempty" jsonschema:"where the whole quantity costs the least; absent when no market has enough"`
	HighestAt  string       `json:"highest_buy_order_at,omitempty"`
	Difference *float64     `json:"sell_price_difference_percent,omitempty" jsonschema:"between the lowest and the highest of the markets' lowest sell prices"`
}

type compareOut struct {
	Markets      []placeOut     `json:"markets"`
	Items        []comparedItem `json:"items"`
	Liquidity    string         `json:"liquidity_means"`
	UnknownItems []string       `json:"unknown_items"`
	Omitted      int            `json:"omitted" jsonschema:"items beyond the limit"`
	Notes        []string       `json:"notes,omitempty"`
}

// places finds the places of a list.
func (d *deps) places(ctx context.Context, text string) (out []marketPlace, err error) {
	for _, n := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == '\n' || r == ';' }) {
		if strings.TrimSpace(n) == "" {
			continue
		}
		p, err := d.place(ctx, n)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		for _, h := range hubOrder {
			out = append(out, hubs[h])
		}
	}
	if len(out) > mostMarkets {
		return nil, userErrorf("that is %d markets; give at most %d", len(out), mostMarkets)
	}
	return out, nil
}

func (d *deps) compareMarkets(ctx context.Context, in compareIn) (compareOut, error) {
	out := compareOut{Items: []comparedItem{}, UnknownItems: []string{}, Markets: []placeOut{}, Liquidity: liquidityHelp}
	l, err := d.wanted(ctx, in.Items, 20)
	if err != nil {
		return out, err
	}
	places, err := d.places(ctx, in.Markets)
	if err != nil {
		return out, err
	}
	out.UnknownItems, out.Omitted = l.unknown, l.omitted
	if n := mostCells / len(places); len(l.ids) > n {
		out.Omitted += len(l.ids) - n
		l.ids = l.ids[:n]
	}
	for _, id := range l.ids {
		out.Items = append(out.Items, comparedItem{Item: l.names[id], Quantity: l.pieces[id], Markets: []marketCell{}})
	}
	var a answered
	now := d.now()
	for _, p := range places {
		out.Markets = append(out.Markets, p.out())
		books, histories := d.booksAt(ctx, p, l.ids, &a), d.historyAt(ctx, p, l.ids, &a)
		for i, id := range l.ids {
			r := &out.Items[i]
			c := marketCell{Market: p.name}
			b, ok := books[id]
			if c.NoAnswer = !ok; ok {
				q := b.Quote()
				c.LowestSell, c.HighestBuy, c.SellAvailable, c.BuyWanted, c.From = q.Sell, q.Buy, q.SellVolume, q.BuyVolume, optionalTime(b.Updated)
				c.SellOrders, c.BuyOrders = len(b.Side(false)), len(b.Side(true))
				if q.Sell > 0 && q.Buy > 0 {
					c.Spread = percent((q.Sell - q.Buy) / q.Sell)
				}
				if f := b.Take(r.Quantity, false); f.Quantity > 0 {
					c.Purchase = &purchaseOut{Cost: isk(f.Total), Filled: f.Quantity, Short: r.Quantity - f.Quantity, Average: isk(f.Total / float64(f.Quantity)), Highest: f.Worst, Orders: f.Orders}
				}
			}
			if h, known := histories[id]; known {
				s := h.Over(demandDays, now)
				v := isk(s.PerDay)
				c.DailyVolume, c.Liquidity = &v, liquidity(s)
				if ok && s.PerDay > 0 {
					days := isk(float64(c.SellAvailable) / s.PerDay)
					c.DaysOfSupply = &days
				}
			}
			r.Markets = append(r.Markets, c)
		}
	}
	for i := range out.Items {
		r := &out.Items[i]
		var cost, buy, low, high float64
		for _, c := range r.Markets {
			if c.Purchase != nil && c.Purchase.Short == 0 && (r.CheapestAt == "" || c.Purchase.Cost < cost) {
				cost, r.CheapestAt = c.Purchase.Cost, c.Market
			}
			if c.HighestBuy > buy {
				buy, r.HighestAt = c.HighestBuy, c.Market
			}
			if c.LowestSell > 0 {
				high = max(high, c.LowestSell)
				low = min(cmp.Or(low, c.LowestSell), c.LowestSell)
			}
		}
		if high > low {
			r.Difference = percent(high/low - 1)
		}
	}
	out.Notes = a.Notes
	return out, nil
}

// percent is a share as percent, with one decimal.
func percent(share float64) *float64 {
	p := math.Round(share*1000) / 10
	return &p
}
