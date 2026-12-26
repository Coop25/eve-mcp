package market

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"
)

const (
	keptDays = 100
	maxDays  = 400_000 // kept in memory, about 60 bytes each

	day = 24 * time.Hour
	// published is when in a day EVE adds the day before to the history.
	published = 11*time.Hour + 5*time.Minute
)

// Day is what was traded of an item in a region on one day.
type Day struct {
	Date                     time.Time
	Average, Highest, Lowest float64
	Volume, Orders           int64
}

// History is an item's last days, the oldest first. Days without any trade are
// missing.
type History struct {
	Days             []Day
	Updated, Expires time.Time
}

func (h History) size() int { return len(h.Days) + 1 }

// History is what was traded of items in a region. Items that EVE did not
// answer for are missing; the error is only for when that is all of them.
func (c *Client) History(ctx context.Context, region int64, types []int32) (map[int32]History, error) {
	return each(ctx, c, &c.histories, region, types, len(types), func(ctx context.Context, k key) (h History, until time.Time, err error) {
		list, m, err := fetch[[]struct {
			Date    string  `json:"date"`
			Average float64 `json:"average"`
			Highest float64 `json:"highest"`
			Lowest  float64 `json:"lowest"`
			Volume  int64   `json:"volume"`
			Orders  int64   `json:"order_count"`
		}](ctx, c, fmt.Sprintf("/markets/%d/history?type_id=%d", k.region, k.id))
		if gone(err) { // nothing the market trades
			now := c.now()
			return History{Updated: now, Expires: now.Add(time.Hour)}, now.Add(time.Hour), nil
		}
		if err != nil {
			return h, until, err
		}
		h.Updated, h.Expires = m.Modified, m.Expires
		for _, l := range list[max(0, len(list)-keptDays):] {
			at, err := time.Parse(time.DateOnly, l.Date)
			if err != nil {
				return h, until, fmt.Errorf("market history: %w", err)
			}
			h.Days = append(h.Days, Day{at, l.Average, l.Highest, l.Lowest, l.Volume, l.Orders})
		}
		slices.SortFunc(h.Days, func(a, b Day) int { return a.Date.Compare(b.Date) })
		return h, h.Expires, nil
	})
}

// LastDay is the last day that the history has at a time.
func LastDay(now time.Time) time.Time {
	return now.UTC().Add(-published).Truncate(day).Add(-day)
}

// Period sums some days up.
type Period struct {
	Days, Traded             int     // calendar days, and those with any trade
	Average, Highest, Lowest float64 // Average is for one item, whatever the day
	Volume                   int64
	PerDay, OrdersPerDay     float64 // over all days
	// Trend is by how many percent the price changed over the period, along the
	// straight line that fits the days best; nil with fewer than 3 days.
	Trend *float64
}

// Over sums the last days up to LastDay up.
func (h History) Over(days int, now time.Time) Period {
	p := Period{Days: days}
	last := LastDay(now)
	first := last.AddDate(0, 0, 1-days)
	var isk, orders, n, sx, sy, sxx, sxy float64
	for _, d := range h.Days {
		if d.Date.Before(first) || d.Date.After(last) {
			continue
		}
		p.Traded++
		p.Volume += d.Volume
		isk += d.Average * float64(d.Volume)
		orders += float64(d.Orders)
		p.Highest = max(p.Highest, d.Highest)
		if p.Lowest == 0 || d.Lowest < p.Lowest {
			p.Lowest = d.Lowest
		}
		x := d.Date.Sub(first).Hours() / 24
		n, sx, sy, sxx, sxy = n+1, sx+x, sy+d.Average, sxx+x*x, sxy+x*d.Average
	}
	if p.Volume > 0 {
		p.Average = isk / float64(p.Volume)
	}
	p.PerDay, p.OrdersPerDay = float64(p.Volume)/float64(days), orders/float64(days)
	if n >= 3 && sy > 0 {
		slope := (n*sxy - sx*sy) / (n*sxx - sx*sx)
		start := (sy - slope*sx) / n // on the first day of the period
		if end := start + slope*float64(days-1); start > 0 {
			t := math.Round((end/start-1)*1000) / 10
			p.Trend = &t
		}
	}
	return p
}
