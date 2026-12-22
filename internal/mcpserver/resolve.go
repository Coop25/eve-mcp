package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
)

// userError is text the caller may see; any other error is hidden.
type userError string

func (e userError) Error() string { return string(e) }

func userErrorf(format string, args ...any) error { return userError(fmt.Sprintf(format, args...)) }

// resolve finds the characters an argument means: all of them for "" or
// "all", else the one with that name, else those with that account label.
func (d *deps) resolve(ctx context.Context, arg string) ([]store.Character, error) {
	all, err := d.st.ListCharacters(ctx)
	if err != nil {
		return nil, err
	}
	arg = strings.TrimSpace(arg)
	if arg == "" || strings.EqualFold(arg, "all") {
		return all, nil
	}
	var labelled []store.Character
	for _, c := range all {
		if strings.EqualFold(c.Name, arg) {
			return []store.Character{c}, nil
		}
		if strings.EqualFold(c.AccountLabel, arg) {
			labelled = append(labelled, c)
		}
	}
	if len(labelled) == 0 {
		return nil, userErrorf("unknown character %q; known: %s", security.Sanitize(arg), nameList(all))
	}
	return labelled, nil
}

// resolveOne is resolve for tools that report on a single character.
func (d *deps) resolveOne(ctx context.Context, arg string) (store.Character, error) {
	chars, err := d.resolve(ctx, arg)
	if err != nil {
		return store.Character{}, err
	}
	switch len(chars) {
	case 0:
		return store.Character{}, userError("no characters are signed in yet")
	case 1:
		return chars[0], nil
	}
	return store.Character{}, userErrorf("name one character; this matches: %s", nameList(chars))
}

func nameList(chars []store.Character) string {
	names := make([]string, len(chars))
	for i, c := range chars {
		names[i] = security.Sanitize(c.Name)
	}
	return strings.Join(names, ", ")
}

// FormatDuration writes a duration in days, hours and minutes, rounded up to
// a whole minute: "2d 4h 13m", "45m", "0m".
func FormatDuration(d time.Duration) string {
	m := int64((d + time.Minute - 1) / time.Minute)
	if m <= 0 {
		return "0m"
	}
	var parts []string
	for _, u := range []struct {
		minutes int64
		suffix  string
	}{{24 * 60, "d"}, {60, "h"}, {1, "m"}} {
		if n := m / u.minutes; n > 0 {
			parts = append(parts, fmt.Sprintf("%d%s", n, u.suffix))
			m %= u.minutes
		}
	}
	return strings.Join(parts, " ")
}
