package perms

import (
	"slices"
	"testing"

	"github.com/Coop25/eve-mcp/internal/store"
)

func TestScopes(t *testing.T) {
	if got := Scopes([]string{"unknown"}); !slices.Equal(got, Core) {
		t.Errorf("%v", got)
	}
	for _, s := range Core {
		for _, o := range Options {
			if slices.Contains(Of(o), s) {
				t.Errorf("%s of %s is asked for without it", s, o)
			}
		}
	}
	all := Scopes(Options)
	slices.Sort(all)
	if len(slices.Compact(slices.Clone(all))) != len(all) {
		t.Error("a permission is asked for twice")
	}
	c := store.Character{Scopes: Core, Options: []string{ActUI}}
	if got := Missing(c); !slices.Equal(got, Of(ActUI)) {
		t.Errorf("missing %v", got)
	}
}
