package industry

import (
	"maps"
	"slices"
)

// Recipe is what one run of a blueprint takes and gives.
type Recipe struct {
	Blueprint int32
	Reaction  bool
	Product   int32
	PerRun    int64
	Materials map[int32]int64
}

// How says how a recipe's jobs are done.
type How struct {
	ME int
	// MaxRuns is how many runs one job can have, 0 for any number.
	MaxRuns int64
	// Material is the facility's multiplier.
	Material float64
	// Seconds is how long one run takes.
	Seconds float64
}

// Job is all runs of one recipe in a plan.
type Job struct {
	Recipe
	Runs      int64
	Jobs      int64           // how many jobs the runs are split into
	PerJob    int64           // runs of each, the last may have fewer
	Materials map[int32]int64 // of all jobs
	Needed    int64           // more is made when a run gives several
	Seconds   float64         // of all jobs, one after the other
	Longest   float64         // of one job
}

// Plan is how to get a number of an item.
type Plan struct {
	Jobs  []Job           // the product first, what it needs after it
	Buy   map[int32]int64 // materials to get
	Stock map[int32]int64 // materials there already
	// Shortest is how long it takes with a free slot for every job.
	Shortest float64
}

// Make plans quantity of product. An item is made when recipes has it, else
// bought; what is in stock is used first, except of the product itself.
func Make(product int32, quantity int64, recipes map[int32]Recipe, stock map[int32]int64, how func(Recipe) How) Plan {
	p := Plan{Buy: map[int32]int64{}, Stock: map[int32]int64{}}
	stock = maps.Clone(stock)
	need := map[int32]int64{product: quantity}
	done := map[int32]bool{}
	order := order(product, recipes)
	for _, id := range order {
		n := need[id]
		if id != product {
			n -= p.take(stock, id, n)
		}
		done[id] = true
		if n <= 0 {
			continue
		}
		j := run(recipes[id], n, how(recipes[id]))
		p.Jobs = append(p.Jobs, j)
		for m, q := range j.Materials {
			if _, made := recipes[m]; made && !done[m] {
				need[m] += q
				continue
			}
			if b := q - p.take(stock, m, q); b > 0 {
				p.Buy[m] += b
			}
		}
	}
	ready := map[int32]float64{}
	for _, j := range slices.Backward(p.Jobs) {
		var wait float64
		for m := range j.Materials {
			wait = max(wait, ready[m])
		}
		ready[j.Product] = wait + j.Longest
	}
	p.Shortest = ready[product]
	return p
}

func (p *Plan) take(stock map[int32]int64, id int32, want int64) int64 {
	n := min(stock[id], want)
	if n <= 0 {
		return 0
	}
	stock[id] -= n
	p.Stock[id] += n
	return n
}

// order lists what is made so that everything comes before what it is made of:
// only then is it known how much of that is needed in all.
func order(product int32, recipes map[int32]Recipe) []int32 {
	var out []int32
	seen := map[int32]bool{}
	var visit func(int32)
	visit = func(id int32) {
		r, ok := recipes[id]
		if !ok || seen[id] {
			return
		}
		seen[id] = true
		for _, m := range slices.Sorted(maps.Keys(r.Materials)) {
			visit(m)
		}
		out = append(out, id)
	}
	visit(product)
	slices.Reverse(out)
	return out
}

func run(r Recipe, quantity int64, how How) Job {
	j := Job{Recipe: r, Runs: (quantity + r.PerRun - 1) / r.PerRun, Needed: quantity, Materials: map[int32]int64{}}
	j.PerJob = j.Runs
	if how.MaxRuns > 0 {
		j.PerJob = min(j.Runs, how.MaxRuns)
	}
	full, rest := j.Runs/j.PerJob, j.Runs%j.PerJob
	add := func(jobs, runs int64) {
		j.Jobs += jobs
		for id, base := range r.Materials {
			j.Materials[id] += jobs * Material(base, runs, how.ME, how.Material)
		}
	}
	add(full, j.PerJob)
	if rest > 0 {
		add(1, rest)
	}
	j.Seconds, j.Longest = float64(j.Runs)*how.Seconds, float64(j.PerJob)*how.Seconds
	return j
}
