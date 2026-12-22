package security

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitize(t *testing.T) {
	cases := map[string]string{
		"Bad\u200bName\u202e":     "BadName",
		"a\n\tb":                  "a b",
		"  padded \u00a0 name ":   "padded name",
		"nul\x00esc\x1b[31m":      "nulesc[31m",
		"tag\U000E0041\U000E0042": "tag",
		"vs\ufe0f\U000E0101":      "vs",
		"bad\xff utf8":            "bad utf8",
		"line\u2028sep":           "line sep",
		"filler\u3164":            "filler",
		"Zoë O'Brien-Ōta 北":       "Zoë O'Brien-Ōta 北",
		"":                        "",
	}
	for in, want := range cases {
		if got := Sanitize(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := Sanitize(strings.Repeat("é", 100)); got != strings.Repeat("é", 100) {
		t.Error("100 characters were cut")
	}
	got := Sanitize(strings.Repeat("é", 150))
	if utf8.RuneCountInString(got) != 100 || !strings.HasSuffix(got, "é…") {
		t.Errorf("150 runes became %d: %s", utf8.RuneCountInString(got), got)
	}
}
