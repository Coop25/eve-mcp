package security

import (
	"strings"
	"unicode"
)

const maxNameRunes = 100

// Sanitize cleans text other players control before an AI reads it (SEC-21):
// it drops control, zero-width and other invisible characters, collapses
// whitespace and caps the length at 100 characters.
func Sanitize(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.In(r, unicode.C, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point):
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	s = strings.Join(strings.Fields(s), " ")
	if runes := []rune(s); len(runes) > maxNameRunes {
		s = string(runes[:maxNameRunes-1]) + "…"
	}
	return s
}
