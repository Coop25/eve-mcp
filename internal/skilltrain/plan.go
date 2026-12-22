package skilltrain

import (
	"time"

	"github.com/Coop25/eve-mcp/internal/store"
)

// Step is one level of one skill to train.
type Step struct {
	SkillID int32
	Level   int
	SP      int64
}

// Steps lists the levels to train for the requirements, in an order in which
// the game accepts them, given the trained levels and the SP in each skill.
func Steps(reqs []Requirement, trained map[int32]int, spIn map[int32]int64, skills map[int32]store.RefSkill) (out []Step) {
	for _, r := range reqs { // Expand has prerequisites first
		rank := skills[r.SkillID].Rank
		for level := trained[r.SkillID] + 1; level <= r.Level; level++ {
			from := max(SPForLevel(rank, level-1), min(spIn[r.SkillID], SPForLevel(rank, level)))
			out = append(out, Step{SkillID: r.SkillID, Level: level, SP: SPForLevel(rank, level) - from})
		}
	}
	return out
}

// Duration is how long a step takes, 0 when that is not known.
func (s Step) Duration(skills map[int32]store.RefSkill, a store.Attributes) time.Duration {
	k := skills[s.SkillID]
	speed := SPPerMinute(a, k.PrimaryAttr, k.SecondaryAttr)
	if speed <= 0 {
		return 0
	}
	return time.Duration(float64(s.SP) / speed * float64(time.Minute))
}

// Total is how long all steps take.
func Total(steps []Step, skills map[int32]store.RefSkill, a store.Attributes) (d time.Duration) {
	for _, s := range steps {
		d += s.Duration(skills, a)
	}
	return d
}

// What a remap can do: 14 points above 17 in every attribute, at most 10 in one.
const (
	attributeMin = 17
	remapPoints  = 14
	remapMax     = 10
	baseTotal    = 5*attributeMin + remapPoints
)

// Sum of the attributes.
func sum(a store.Attributes) int {
	return a.Charisma + a.Intelligence + a.Memory + a.Perception + a.Willpower
}

func add(a, b store.Attributes, sign int) store.Attributes {
	return store.Attributes{Charisma: a.Charisma + sign*b.Charisma, Intelligence: a.Intelligence + sign*b.Intelligence,
		Memory: a.Memory + sign*b.Memory, Perception: a.Perception + sign*b.Perception, Willpower: a.Willpower + sign*b.Willpower}
}

// Split takes a character's attributes apart into those a remap sets and what
// implants and boosters add to them. ok is false when the numbers don't fit.
// The attributes may be with or without the implants: the sum tells.
func Split(a, implants store.Attributes) (base, bonus store.Attributes, ok bool) {
	bonus = implants
	if base = a; sum(a) != baseTotal {
		base = add(a, implants, -1)
		if more := sum(base) - baseTotal; more > 0 && more%5 == 0 { // a booster adds the same to each
			each := store.Attributes{Charisma: more / 5, Intelligence: more / 5, Memory: more / 5, Perception: more / 5, Willpower: more / 5}
			base, bonus = add(base, each, -1), add(bonus, each, 1)
		}
	}
	for _, v := range []int{base.Charisma, base.Intelligence, base.Memory, base.Perception, base.Willpower} {
		if v < attributeMin || v > attributeMin+remapMax {
			return base, bonus, false
		}
	}
	return base, bonus, sum(base) == baseTotal
}

// With are attributes with a bonus.
func With(base, bonus store.Attributes) store.Attributes { return add(base, bonus, 1) }

// BestRemap finds the attributes with which the steps take the least time,
// given what implants add. It returns them without the bonus.
func BestRemap(steps []Step, skills map[int32]store.RefSkill, bonus store.Attributes) (best store.Attributes, total time.Duration) {
	type pair struct{ primary, secondary int32 }
	sp := map[pair]float64{}
	for _, s := range steps {
		k := skills[s.SkillID]
		sp[pair{k.PrimaryAttr, k.SecondaryAttr}] += float64(s.SP)
	}
	least := -1.0
	for c := range remapMax + 1 {
		for i := range remapMax + 1 {
			for m := range remapMax + 1 {
				for p := range remapMax + 1 {
					w := remapPoints - c - i - m - p
					if w < 0 || w > remapMax {
						continue
					}
					base := store.Attributes{Charisma: attributeMin + c, Intelligence: attributeMin + i, Memory: attributeMin + m,
						Perception: attributeMin + p, Willpower: attributeMin + w}
					a, minutes := With(base, bonus), 0.0
					for k, n := range sp {
						if speed := SPPerMinute(a, k.primary, k.secondary); speed > 0 {
							minutes += n / speed
						}
					}
					if least < 0 || minutes < least-1e-6 {
						least, best = minutes, base
					}
				}
			}
		}
	}
	return best, Total(steps, skills, With(best, bonus))
}

// Injectors is how many Large Skill Injectors a character with total SP
// (unallocated ones included) needs to gain need more. Each gives less the
// more SP the character has.
func Injectors(total, need int64) (n int) {
	for ; need > 0; n++ {
		gain := int64(150_000)
		switch {
		case total < 5_000_000:
			gain = 500_000
		case total < 50_000_000:
			gain = 400_000
		case total < 80_000_000:
			gain = 300_000
		}
		total, need = total+gain, need-gain
	}
	return n
}
