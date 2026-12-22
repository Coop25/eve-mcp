package security

import (
	"fmt"
	"html"
	"strings"
	"unicode"
)

const maxTargetRunes = 200

// SanitizeText turns a longer text by other players, such as a mail with its
// HTML-like markup, into plain text for an AI to read (SEC-21). Tags are
// dropped, a link becomes its text with the target in brackets, entities are
// decoded, and control, zero-width and other invisible characters go. Lines
// stay. After max characters it ends with how much was cut.
func SanitizeText(s string, max int) string {
	s = visible(s) // first, or a hidden character in a tag would save it
	s = tidy(visible(untag(s)))
	if runes := []rune(s); len(runes) > max {
		s = strings.TrimSpace(string(runes[:max])) + fmt.Sprintf("… [cut: %d more characters]", len(runes)-max)
	}
	return s
}

// visible drops what cannot be seen, and leaves " " and "\n" as the only space.
func visible(s string) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case strings.ContainsRune("\n\r\v\f\u0085\u2028\u2029", r):
			return '\n'
		case unicode.IsSpace(r):
			return ' '
		case unicode.In(r, unicode.C, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point):
			return -1
		}
		return r
	}, s)
}

// tidy trims lines and leaves at most one empty line between two.
func tidy(s string) string {
	var out []string
	for line := range strings.SplitSeq(s, "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" && (len(out) == 0 || out[len(out)-1] == "") {
			continue
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func untag(s string) string {
	var b strings.Builder
	target, linkStart := "", 0 // of the link that is open
	endLink := func() {
		if t := strings.TrimSpace(target); t != "" && strings.TrimSpace(b.String()[linkStart:]) != t {
			b.WriteString(" [" + t + "]")
		}
		target = ""
	}
	for s != "" {
		open := strings.IndexByte(s, '<')
		if open < 0 {
			break
		}
		b.WriteString(html.UnescapeString(s[:open]))
		s = s[open:]
		if !isTag(s) {
			b.WriteByte('<')
			s = s[1:]
			continue
		}
		end := strings.IndexByte(s, '>')
		if end < 0 {
			break
		}
		tag := s[1:end]
		s = s[end+1:]
		name := strings.ToLower(tag)
		if i := strings.IndexAny(name[1:], " \n/="); i >= 0 {
			name = name[:i+1]
		}
		switch name {
		case "br", "p", "/p", "div", "/div", "li", "tr":
			b.WriteByte('\n')
		case "a", "url":
			endLink()
			target, linkStart = linkTarget(tag), b.Len()
		case "/a", "/url":
			endLink()
		}
	}
	b.WriteString(html.UnescapeString(s))
	endLink()
	return b.String()
}

// isTag reports whether s, which begins with "<", goes on like a tag, unlike
// "<3" and "a < b".
func isTag(s string) bool {
	if len(s) < 2 {
		return false
	}
	c := s[1] | 0x20 // to lower case
	return c >= 'a' && c <= 'z' || s[1] == '/' || s[1] == '!' || s[1] == '?'
}

// linkTarget is where <a href="target"> or <url=target> leads.
func linkTarget(tag string) string {
	if i := strings.Index(strings.ToLower(tag), "href"); i >= 0 && len(strings.ToLower(tag)) == len(tag) {
		tag = tag[i:] // there may be other attributes before it
	}
	_, t, _ := strings.Cut(tag, "=")
	t = strings.TrimSpace(t)
	if t != "" && (t[0] == '"' || t[0] == '\'') {
		t, _, _ = strings.Cut(t[1:], t[:1])
	} else {
		t, _, _ = strings.Cut(t, " ")
	}
	t = strings.Join(strings.Fields(html.UnescapeString(t)), " ")
	if runes := []rune(t); len(runes) > maxTargetRunes {
		t = string(runes[:maxTargetRunes]) + "…"
	}
	return t
}
