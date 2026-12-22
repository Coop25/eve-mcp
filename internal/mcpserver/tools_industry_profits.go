package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/Coop25/eve-mcp/internal/industry"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	defaultRuns   = 10
	mostRuns      = 1_000_000
	mostCompared  = 50
	mostUnpriced  = 10
	profitPerHour = "isk_per_hour"
)

type profitsIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"whose blueprints: a character name, an account label, or all (the default)"`
	Items      string `json:"items,omitempty" jsonschema:"item or blueprint names, separated by commas or one per line, instead of all blueprints owned; also ones nobody owns"`
	Runs       int64  `json:"runs,omitempty" jsonschema:"runs per job, default 10; copies are used for no more than the runs they have"`
	SortBy     string `json:"sort_by,omitempty" jsonschema:"profit (the default) or isk_per_hour"`
	Limit      int    `json:"limit,omitempty" jsonschema:"most rows, default 20, at most 100"`
	costsIn
}

type profitOut struct {
	Item          string   `json:"item"`
	Owner         string   `json:"owner,omitempty" jsonschema:"absent when none of the characters has the blueprint"`
	Kind          string   `json:"kind,omitempty" jsonschema:"original or copy"`
	ME            int      `json:"me"`
	TE            int      `json:"te"`
	Runs          int64    `json:"runs"`
	Quantity      int64    `json:"quantity"`
	Materials     float64  `json:"materials_cost"`
	JobCost       float64  `json:"job_cost"`
	Revenue       float64  `json:"revenue" jsonschema:"before fees"`
	Fees          float64  `json:"fees" jsonschema:"sales tax and broker's fee"`
	Profit        float64  `json:"profit"`
	MarginPercent float64  `json:"margin_percent" jsonschema:"profit as a share of the costs"`
	Time          string   `json:"time" jsonschema:"of the whole job"`
	PerHour       float64  `json:"isk_per_hour"`
	Lacks         []string `json:"missing_skills,omitempty" jsonschema:"the character running it, the owner or else the ablest, needs these first"`
}

type profitsOut struct {
	Results     []profitOut `json:"results"`
	Omitted     int         `json:"omitted" jsonschema:"worse ones left out because of the limit"`
	NotCompared int         `json:"not_compared" jsonschema:"left out before asking for prices, since they looked worst at EVE's average prices"`
	Unpriced    []string    `json:"without_price" jsonschema:"left out because the product or a material is not on offer in Jita; some of them if there are many"`
	Assumptions []string    `json:"assumptions"`
	answered
}

// job is one candidate.
type job struct {
	bp        store.RefBlueprint
	print     usedPrint
	who       worker
	runs      int64
	materials map[int32]int64
	hours     float64
	cost      float64
	complete  bool
	estimate  float64
}

func (j job) product() store.RefProduct { return j.bp.Products[0] }

func (d *deps) blueprintProfits(ctx context.Context, in profitsIn) (profitsOut, error) {
	out := profitsOut{Results: []profitOut{}, Unpriced: []string{}}
	if err := d.needRef(ctx); err != nil {
		return out, err
	}
	sortBy := cmp.Or(strings.ToLower(strings.TrimSpace(in.SortBy)), "profit")
	if sortBy != "profit" && sortBy != profitPerHour {
		return out, userError("sort_by must be profit or isk_per_hour")
	}
	if in.Runs < 0 || in.Runs > mostRuns {
		return out, userErrorf("runs must be from 1 to %d", mostRuns)
	}
	people, err := d.workers(ctx, in.Characters, &out.answered)
	if err != nil {
		return out, err
	}
	c, err := d.costs(ctx, in.costsIn, people, &out.answered)
	if err != nil {
		return out, err
	}
	out.Assumptions = append(c.assumptions, "a blueprint itself costs nothing, neither a copy nor inventing it")
	own, _ := ownPrints(people)
	blueprints, err := d.compared(ctx, in.Items, own, &out.answered)
	if err != nil {
		return out, err
	}

	averages := d.averages(ctx)
	var jobs []job
	for id, b := range blueprints {
		j := job{bp: b, runs: cmp.Or(in.Runs, defaultRuns)}
		if p, ok := own[id]; ok {
			j.print, j.who = p, p.owner
			if p.runs > 0 {
				j.runs = min(j.runs, p.runs)
			}
		} else {
			j.print, j.who = unowned(b), c.ablest(people, b)
		}
		f, _ := c.facility(b.Activity == store.Reaction)
		j.materials = map[int32]int64{}
		for m, n := range b.Materials {
			j.materials[m] = industry.Material(n, j.runs, j.print.me, f.Material)
			j.estimate -= float64(j.materials[m]) * averages[m]
		}
		j.hours = float64(j.runs) * c.seconds(b, j.print.te, j.who.levels) / 3600
		j.cost, j.complete = c.jobCost(b, j.runs)
		j.estimate += c.afterFees(float64(j.runs*j.product().Quantity)*averages[j.product().TypeID]) - j.cost
		if sortBy == profitPerHour {
			j.estimate /= max(j.hours, 1./3600)
		}
		jobs = append(jobs, j)
	}
	slices.SortFunc(jobs, func(a, b job) int {
		return cmp.Or(cmp.Compare(b.estimate, a.estimate), cmp.Compare(a.bp.ID, b.bp.ID))
	})

	// Prices are asked for one item at a time, so only for the likeliest.
	ask := map[int32]bool{}
	jobs = slices.DeleteFunc(jobs, func(j job) bool {
		need := maps.Clone(ask)
		need[j.product().TypeID] = true
		for m := range j.materials {
			need[m] = true
		}
		if len(need) > market.MaxTypes {
			out.NotCompared++
			return true
		}
		ask = need
		return false
	})
	prices := d.quotes(ctx, slices.Collect(maps.Keys(ask)), &out.answered)
	var types []int32
	for _, j := range jobs {
		types = append(types, j.product().TypeID)
		types = slices.AppendSeq(types, maps.Keys(j.bp.Skills))
	}
	item, err := typeNames(ctx, d.ref, types, func(id int32) int32 { return id })
	if err != nil {
		return out, err
	}
	partial := 0
	for _, j := range jobs {
		p := j.product()
		r := profitOut{Item: item(p.TypeID), Owner: j.print.owner.name, Kind: j.print.kind, ME: j.print.me, TE: j.print.te, Runs: j.runs, Quantity: j.runs * p.Quantity, JobCost: j.cost}
		unit := c.unitPrice(prices[p.TypeID])
		priced := unit > 0
		for m, n := range j.materials {
			cost := c.unitCost(prices[m])
			priced = priced && cost > 0
			r.Materials += cost * float64(n)
		}
		if !priced {
			out.Unpriced = append(out.Unpriced, r.Item)
			continue
		}
		if !j.complete {
			partial++
		}
		r.Revenue = isk(unit * float64(r.Quantity))
		r.Fees = isk(r.Revenue - c.afterFees(r.Revenue))
		r.Materials = isk(r.Materials)
		r.Profit = isk(r.Revenue - r.Fees - r.Materials - r.JobCost)
		r.MarginPercent = math.Round(r.Profit/(r.Materials+r.JobCost)*1000) / 10
		r.Time = FormatDuration(industry.Duration(j.hours * 3600))
		if j.hours > 0 {
			r.PerHour = isk(r.Profit / j.hours)
		}
		for _, id := range j.who.lacks(j.bp.Skills) {
			r.Lacks = append(r.Lacks, fmt.Sprintf("%s %d", item(id), j.bp.Skills[id]))
		}
		out.Results = append(out.Results, r)
	}
	if partial > 0 {
		out.note("some materials have no adjusted price, so the job cost of %d results is too low", partial)
	}
	slices.Sort(out.Unpriced)
	out.Unpriced, _ = capped(out.Unpriced, mostUnpriced)
	slices.SortStableFunc(out.Results, func(a, b profitOut) int {
		if sortBy == profitPerHour {
			return cmp.Compare(b.PerHour, a.PerHour)
		}
		return cmp.Compare(b.Profit, a.Profit)
	})
	out.Results, out.Omitted = capped(out.Results, within(in.Limit, 20, 100))
	return out, nil
}

// compared are the blueprints to compare, by ID: those named, or else all own.
func (d *deps) compared(ctx context.Context, items string, own map[int32]usedPrint, a *answered) (map[int32]store.RefBlueprint, error) {
	names := strings.FieldsFunc(items, func(r rune) bool { return r == ',' || r == '\n' })
	names = slices.DeleteFunc(names, func(n string) bool { return strings.TrimSpace(n) == "" })
	if len(names) == 0 {
		return d.ref.Blueprints(ctx, slices.Collect(maps.Keys(own)))
	}
	if len(names) > mostCompared {
		return nil, userErrorf("that is %d items; give at most %d", len(names), mostCompared)
	}
	out := map[int32]store.RefBlueprint{}
	for _, n := range names {
		b, err := d.blueprintFor(ctx, n)
		var ue userError
		if errors.As(err, &ue) {
			a.note("%v", ue)
			continue
		}
		if err != nil {
			return nil, err
		}
		out[b.ID] = b
	}
	return out, nil
}
