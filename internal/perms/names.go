package perms

import (
	"fmt"
	"io"
	"slices"
)

var names = map[string]string{
	Social:      "Mail, contacts and calendar",
	Location:    "Location",
	Corporation: "Corporation",
	ActUI:       "Waypoints and windows",
	ActFittings: "Fittings",
	ActSocial:   "Write mail, contacts and calendar",
	ActFleet:    "Fleet",
}

// Name is what people call an option.
func Name(option string) string { return names[option] }

// Print writes every permission this server can ask EVE for, one per line,
// under the option that needs it. One that two options need is there once.
func Print(w io.Writer) error {
	seen := []string{}
	list := func(title string, scopes []string) error {
		if _, err := fmt.Fprintf(w, "# %s\n", title); err != nil {
			return err
		}
		for _, s := range scopes {
			if slices.Contains(seen, s) {
				continue
			}
			seen = append(seen, s)
			if _, err := fmt.Fprintln(w, s); err != nil {
				return err
			}
		}
		return nil
	}
	if err := list("Every character", Core); err != nil {
		return err
	}
	for _, o := range Options {
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
		if err := list(Name(o), byOption[o]); err != nil {
			return err
		}
	}
	return nil
}
