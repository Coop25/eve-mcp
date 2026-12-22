package perms

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// all are the permissions of every option, sorted.
func all() []string {
	l := Scopes(Options)
	slices.Sort(l)
	return l
}

func TestPrint_EveryPermissionOnce(t *testing.T) {
	var b bytes.Buffer
	if err := Print(&b); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range strings.Split(b.String(), "\n") {
		if l != "" && !strings.HasPrefix(l, "#") {
			got = append(got, l)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, all()) {
		t.Errorf("%v", got)
	}
	for _, o := range Options {
		if Name(o) == "" || !strings.Contains(b.String(), "\n# "+Name(o)+"\n") {
			t.Errorf("no heading for %s", o)
		}
	}
}

// Whoever sets up a server ticks what the README says at EVE. A permission
// missing there makes EVE refuse everybody's sign-in.
func TestReadme_ListsEveryPermission(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, step, _ := strings.Cut(string(b), "\n## 1. EVE application\n")
	step, _, _ = strings.Cut(step, "\n## ")
	got := regexp.MustCompile(`\besi[-.][a-z_]+\.[a-z_.:0-9]+`).FindAllString(step, -1)
	slices.Sort(got)
	if !slices.Equal(got, all()) {
		t.Errorf("README has %d permissions, the server asks for %d", len(got), len(all()))
		for _, s := range all() {
			if !slices.Contains(got, s) {
				t.Errorf("not in README: %s", s)
			}
		}
		for i, s := range got {
			if !slices.Contains(all(), s) || i > 0 && got[i-1] == s {
				t.Errorf("wrongly in README: %s", s)
			}
		}
	}
	if !strings.Contains(step, fmt.Sprintf("these %d", len(all()))) {
		t.Errorf("README does not say that there are %d", len(all()))
	}
}
