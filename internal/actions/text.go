package actions

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Coop25/eve-mcp/internal/security"
)

const (
	maxMarks      = 3 // accents on one letter; more can cover other text
	maxBlankLines = 5
	maxSpaces     = 40
)

// Text prepares text that will be sent and shown for approval. What a person
// could not see is refused rather than removed: it was put there for a reason.
func Text(what, s string, limit int) (string, error) {
	s = strings.NewReplacer("\r\n", "\n", "\t", "    ").Replace(s)
	lines := strings.Split(s, "\n")
	for i, l := range lines { // else spaces could stretch blank lines
		lines[i] = strings.TrimRight(l, " ")
	}
	s = strings.TrimRight(strings.Join(lines, "\n"), "\n")
	return s, checkText(what, s, limit, true)
}

// OneLine is Text for text without line breaks.
func OneLine(what, s string, limit int) (string, error) {
	s = strings.TrimSpace(s)
	return s, checkText(what, s, limit, false)
}

func checkText(what, s string, limit int, lines bool) error {
	if !utf8.ValidString(s) {
		return problemf("%s is not valid text", what)
	}
	if n := utf8.RuneCountInString(s); n > limit {
		return problemf("%s has %d characters; EVE takes at most %d", what, n, limit)
	}
	marks, pos := 0, 0
	for _, r := range s {
		pos++
		if r == '\n' && lines {
			marks = 0
			continue
		}
		if unseen(r) {
			return problemf("%s has a character people can't see or that changes how text reads (U+%04X, number %d); leave it out", what, r, pos)
		}
		if marks++; !unicode.Is(unicode.M, r) {
			marks = 0
		}
		if marks > maxMarks {
			return problemf("%s has too many accents on one letter (number %d)", what, pos)
		}
	}
	if strings.Contains(s, strings.Repeat("\n", maxBlankLines+2)) || strings.Contains(s, strings.Repeat(" ", maxSpaces+1)) {
		return problemf("%s has too much empty space in it", what)
	}
	return nil
}

func unseen(r rune) bool {
	switch r {
	case ' ':
		return false
	case '\u2800', '\ufffc', '\ufffd', '\U0001d159': // blanks that count as symbols
		return true
	}
	return !unicode.IsGraphic(r) || unicode.IsSpace(r) || unicode.In(r, unicode.Zs, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

// code is what EVE's client reads as formatting instead of showing it.
var code = regexp.MustCompile(`<\S|&#?\w+;`)

// textLines show a text, and warn of what the game will show differently.
func textLines(label, s string) []Line {
	out := []Line{{Label: label, Text: s, Long: true}, {Label: "Length", Text: fmt.Sprintf("%d characters, %d lines", utf8.RuneCountInString(s), strings.Count(s, "\n")+1)}}
	if s == "" {
		out = []Line{{Label: label, Text: "(empty)"}}
	}
	return append(out, codeLines("text", s)...)
}

func codeLines(what, s string) (out []Line) {
	if code.MatchString(s) {
		out = append(out, Line{Label: "Careful", Warn: true, Text: "The " + what + " has formatting codes. EVE turns them into links, colors, sizes and so on, so it will look different in the game. A link can lead somewhere else than it says."})
	}
	return out
}

// Target is somebody or something an ID stands for, with the name EVE gave.
type Target struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

func (t Target) String() string { return fmt.Sprintf("%s (%s, EVE ID %d)", t.Name, t.Type, t.ID) }

func (t Target) check(types ...string) error {
	if t.ID <= 0 || t.Name == "" || t.Name != security.Sanitize(t.Name) {
		return problemf("EVE gave no usable name for one of these")
	}
	for _, k := range types {
		if t.Type == k {
			return nil
		}
	}
	return problemf("%s is a %s, which does not work here", t.Name, t.Type)
}

func checkAll(what string, list []Target, limit int, types ...string) error {
	if len(list) == 0 || len(list) > limit {
		return problemf("between 1 and %d %s are possible, not %d", limit, what, len(list))
	}
	for _, t := range list {
		if err := t.check(types...); err != nil {
			return err
		}
	}
	return nil
}

func listed(list []Target) string {
	all := make([]string, len(list))
	for i, t := range list {
		all[i] = t.String()
	}
	return strings.Join(all, "\n")
}

// brief names the first and counts the others.
func brief(list []Target) string {
	if len(list) == 0 {
		return ""
	}
	if len(list) == 1 {
		return list[0].Name
	}
	return fmt.Sprintf("%s and %d more", list[0].Name, len(list)-1)
}
