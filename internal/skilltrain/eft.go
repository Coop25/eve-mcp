package skilltrain

import (
	"regexp"
	"strconv"
	"strings"
)

// FitItem is one line of a fit.
type FitItem struct {
	Name string
	Qty  int
}

// Fit is a parsed EFT fit.
type Fit struct {
	Ship, Name string
	Items      []FitItem
	// The same items by where they are: in a slot, one entry each; loaded into
	// one of those; or with a quantity, in a bay.
	Fitted, Loaded []string
	Carried        []FitItem
}

var (
	qtySuffix     = regexp.MustCompile(`\s+x(\d{1,9})$`)
	offlineSuffix = regexp.MustCompile(`(?i)\s*/offline$`)
	mutatedSuffix = regexp.MustCompile(`\s*\[\d+\]$`)
	mutatedDetail = regexp.MustCompile(`^\[\d+\]`)
)

// ParseEFT parses an EFT fit. ok is false when the first non-blank line is
// not "[Ship, Name]". It drops empty slots and /OFFLINE marks and lists
// loaded charges as items of their own.
func ParseEFT(text string) (fit Fit, ok bool) {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !ok {
			inner, open := strings.CutPrefix(line, "[")
			inner, closed := strings.CutSuffix(inner, "]")
			ship, name, comma := strings.Cut(inner, ",")
			fit.Ship, fit.Name = strings.TrimSpace(ship), strings.TrimSpace(name)
			if !open || !closed || !comma || fit.Ship == "" {
				return Fit{}, false
			}
			ok = true
			continue
		}
		if mutatedDetail.MatchString(line) {
			break // the rest describes the rolls of mutated modules
		}
		if strings.HasPrefix(line, "[") {
			continue
		}
		line = mutatedSuffix.ReplaceAllString(offlineSuffix.ReplaceAllString(line, ""), "")
		qty, carried := 1, false
		if m := qtySuffix.FindStringSubmatch(line); m != nil {
			qty, _ = strconv.Atoi(m[1])
			line, carried = strings.TrimSuffix(line, m[0]), true
		}
		module, charge, _ := strings.Cut(line, ",")
		for i, n := range []string{module, charge} {
			if n = strings.TrimSpace(n); n == "" {
				continue
			}
			it := FitItem{Name: n, Qty: qty}
			fit.Items = append(fit.Items, it)
			switch {
			case carried:
				fit.Carried = append(fit.Carried, it)
			case i == 0:
				fit.Fitted = append(fit.Fitted, n)
			default:
				fit.Loaded = append(fit.Loaded, n)
			}
		}
	}
	return fit, ok
}
