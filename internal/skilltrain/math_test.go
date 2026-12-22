package skilltrain

import (
	"slices"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/store"
)

func TestSPForLevel_Rank1(t *testing.T) {
	for level, want := range []int64{0, 250, 1415, 8000, 45255, 256000} {
		if got := SPForLevel(1, level); got != want {
			t.Errorf("level %d: %d, want %d", level, got, want)
		}
	}
}

func TestSPForLevel_Rank6(t *testing.T) {
	if got := SPForLevel(6, 5); got != 1536000 {
		t.Errorf("got %d", got)
	}
	if got := SPForLevel(6, 3); got != 48000 {
		t.Errorf("level 3: got %d", got)
	}
}

var attrs = store.Attributes{Charisma: 17, Intelligence: 18, Memory: 19, Perception: 27, Willpower: 21}

func TestSPPerMinute(t *testing.T) {
	for _, c := range []struct {
		primary, secondary int32
		want               float64
	}{{167, 168, 37.5}, {165, 166, 27.5}, {164, 165, 26}, {0, 0, 0}} {
		if got := SPPerMinute(attrs, c.primary, c.secondary); got != c.want {
			t.Errorf("%d/%d: %v, want %v", c.primary, c.secondary, got, c.want)
		}
	}
}

func TestExpand_TransitiveMaxLevel(t *testing.T) {
	const b, c = 2, 9
	graph := map[int32]map[int32]int{b: {c: 4}}
	got := Expand(map[int32]int{b: 3, c: 1}, func(id int32) map[int32]int { return graph[id] })
	if want := []Requirement{{c, 4}, {b, 3}}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestExpand_DiamondOrderAndCycle(t *testing.T) {
	graph := map[int32]map[int32]int{1: {2: 1, 3: 1}, 2: {4: 2}, 3: {4: 5}, 5: {5: 1}}
	got := Expand(map[int32]int{1: 1, 5: 1}, func(id int32) map[int32]int { return graph[id] })
	if want := []Requirement{{4, 5}, {2, 1}, {3, 1}, {1, 1}, {5, 1}}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

var rank1 = map[int32]store.RefSkill{1: {ID: 1, PrimaryAttr: 167, SecondaryAttr: 168, Rank: 1}}

func TestEvaluate_PartialSPCounts(t *testing.T) {
	missing, total := Evaluate([]Requirement{{1, 4}}, map[int32]int{1: 3}, map[int32]int64{1: 20000}, rank1, attrs)
	// 45255 - 20000 = 25255 SP at 37.5 SP/min = 673.4667 min
	want := 40408 * time.Second
	if len(missing) != 1 || missing[0].SP != 25255 || missing[0].Have != 3 || missing[0].Need != 4 || missing[0].Duration.Round(time.Second) != want || total != missing[0].Duration {
		t.Errorf("got %+v total %v", missing, total)
	}
}

func TestEvaluate_SPBelowCurrentLevel(t *testing.T) {
	missing, _ := Evaluate([]Requirement{{1, 2}}, map[int32]int{1: 1}, nil, rank1, attrs)
	if len(missing) != 1 || missing[0].SP != 1415-250 {
		t.Errorf("got %+v", missing)
	}
}

// An Alpha clone keeps the SP of a level it cannot use: missing, no training.
func TestEvaluate_TrainedButInactive(t *testing.T) {
	missing, total := Evaluate([]Requirement{{1, 5}}, map[int32]int{1: 4}, map[int32]int64{1: 256000}, rank1, attrs)
	if len(missing) != 1 || missing[0].SP != 0 || total != 0 {
		t.Errorf("got %+v total %v", missing, total)
	}
}

func TestEvaluate_AlreadyMet(t *testing.T) {
	missing, total := Evaluate([]Requirement{{1, 3}}, map[int32]int{1: 3}, map[int32]int64{1: 8000}, rank1, attrs)
	if len(missing) != 0 || total != 0 {
		t.Errorf("got %+v total %v", missing, total)
	}
}
