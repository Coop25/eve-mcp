// Package industry computes what industry jobs take, cost and earn.
//
// The formulas are EVE's, as published in CCP's support articles and dev blogs
// and on the EVE University wiki (Manufacturing, Industry job cost). The
// bonuses of structures are attributes 2600-2602 and 2721 of their types.
package industry

import (
	"math"
	"time"
)

const (
	// SCCSurcharge is the share of a job's estimated value that every job
	// costs on top.
	SCCSurcharge = 0.04

	baseSalesTax  = 0.075 // less 11% of it per level of Accounting
	baseBrokerFee = 0.03  // less 0.3 points per level of Broker Relations
)

// Skills that count for every job, whatever the blueprint requires.
const (
	SkillIndustry         = 3380
	SkillAdvancedIndustry = 3388
	SkillReactions        = 45746
	SkillAccounting       = 16622
	SkillBrokerRelations  = 3446
)

// Facility is where jobs run: by how much it multiplies their materials, time
// and system cost index.
type Facility struct {
	Name                 string
	Material, Time, Cost float64
}

// Facilities are the structures' own bonuses by name, without rigs, for
// manufacturing or for reactions; one without a bonus for that is as good as a
// station.
func Facilities(reaction bool) map[string]Facility {
	m := map[string]Facility{}
	for _, n := range []string{"station", "raitaru", "azbel", "sotiyo", "athanor", "tatara"} {
		m[n] = Facility{n, 1, 1, 1}
	}
	if reaction {
		m["tatara"] = Facility{"tatara", 1, .75, 1}
		return m
	}
	m["raitaru"] = Facility{"raitaru", .99, .85, .97}
	m["azbel"] = Facility{"azbel", .99, .80, .96}
	m["sotiyo"] = Facility{"sotiyo", .99, .70, .95}
	return m
}

// Material is how many of one item a job takes. EVE multiplies everything,
// rounds to two decimals, then up; and a run never takes less than one.
func Material(base, runs int64, me int, facility float64) int64 {
	n := float64(base) * float64(runs) * (1 - float64(me)/100) * facility
	return max(runs, int64(math.Ceil(math.Round(n*100)/100)))
}

// Seconds is how long one run takes. skills are the shares of time that skills
// leave.
func Seconds(base int64, te int, facility, skills float64) float64 {
	return float64(base) * (1 - float64(te)/100) * facility * skills
}

// researchLevels are what each level of material or time efficiency takes, as
// multiples of a 105th of the first. One of time efficiency is 2%.
var researchLevels = [...]float64{105, 250, 595, 1414, 3360, 8000, 19000, 45255, 107700, 256000}

// Research is how many seconds a blueprint takes from nothing to the tenth
// level (ME 10 or TE 20), in a station and without skills. first is what the
// first level takes.
func Research(first int64) (seconds float64) {
	for _, n := range researchLevels {
		seconds += float64(first) * n / researchLevels[0]
	}
	return seconds
}

// SkillTime is the share of a job's time that is left with these skill levels.
// bonus is the percentage per level of the skills the blueprint requires.
func SkillTime(reaction bool, levels map[int32]int, required map[int32]int, bonus func(int32) float64) float64 {
	per := func(id int32, percent float64) float64 { return 1 + percent*float64(levels[id])/100 }
	if reaction {
		return per(SkillReactions, -4)
	}
	f := per(SkillIndustry, -4) * per(SkillAdvancedIndustry, -3)
	for id := range required {
		f *= per(id, bonus(id))
	}
	return f
}

// Value is a job's estimated value: what its materials would be at adjusted
// prices, before any material efficiency. missing are those without a price.
func Value(materials map[int32]int64, runs int64, adjusted map[int32]float64) (value float64, missing []int32) {
	for id, n := range materials {
		p := adjusted[id]
		if p == 0 {
			missing = append(missing, id)
		}
		value += float64(n*runs) * p
	}
	return math.Round(value), missing
}

// JobCost is what starting a job costs: the system's index, which a structure
// can lower, the facility's tax and the surcharge, all of the job's value.
func JobCost(value, index, facility, tax float64) float64 {
	return math.Round(value * (index*facility + tax + SCCSurcharge))
}

// SalesTax is the share of a sale that goes to tax.
func SalesTax(accounting int) float64 { return baseSalesTax * (1 - .11*float64(accounting)) }

// BrokerFee is the share of an order that putting it up in a station costs,
// without any standings.
func BrokerFee(brokerRelations int) float64 { return baseBrokerFee - .003*float64(brokerRelations) }

// Duration turns seconds into a time, rounded up to a second, but not because
// of a float's last digits. More than the
// type can hold becomes the most it can.
func Duration(seconds float64) time.Duration {
	const most = math.MaxInt64 / int64(time.Second)
	return time.Duration(min(math.Ceil(seconds-1e-3), float64(most-1))) * time.Second
}
