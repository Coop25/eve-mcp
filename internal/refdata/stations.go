package refdata

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/Coop25/eve-mcp/internal/store"
)

// properNames are planets that the names of stations call by more than their
// number, which the reference data does not have. These are all of them.
var properNames = map[string]string{
	"Amarr VI":           "Amarr VI (Zorast)",
	"Amarr VII":          "Amarr VII (Nemantizor)",
	"Amarr VIII":         "Amarr VIII (Oris)",
	"Intaki V":           "Intaki V (Intaki Prime)",
	"Kor-Azor Prime IV":  "Kor-Azor Prime IV (Eclipticum)",
	"Luminaire III":      "Luminaire III (Astrin)",
	"Luminaire VII":      "Luminaire VII (Caldari Prime)",
	"New Caldari I":      "New Caldari I (Matigu)",
	"New Caldari II":     "New Caldari II (Matias)",
	"New Caldari IV":     "New Caldari Prime",
	"New Caldari V":      "New Caldari V (Oniteseru)",
	"Pator III":          "Pator III (Huggar)",
	"Pator IV":           "Pator IV (Matar)",
	"Pator V":            "Pator V (Vakir)",
	"Pator VII":          "Pator VII (Kulheim)",
	"Starkman II":        "Starkman Prime",
	"Uplingur IV":        "Uplingur IV (Ndoria)",
	"Yulai IX":           "Yulai IX (Kjarval)",
	"Kor-Azor Prime IV1": "Moon Griklaeum", // the only moon with one
}

// named puts together what stations are called, as the game does: where they
// are, whose they are and mostly what they are for.
func named(stations map[int32]refStation, operations map[int32]refOperation, corporations map[int32]string, d store.RefData) []store.RefStation {
	systems := map[int64]string{}
	for _, y := range d.Systems {
		systems[y.ID] = y.Name
	}
	orbits := map[int64]bool{}
	for _, s := range stations {
		orbits[s.OrbitID] = true
	}
	moons := map[int64]store.RefMoon{}
	for _, m := range d.Moons {
		if orbits[m.ID] {
			moons[m.ID] = m
			orbits[m.PlanetID] = true
		}
	}
	planets := map[int64]string{}
	for _, p := range d.Planets {
		if orbits[p.ID] {
			planets[p.ID] = systems[p.SystemID] + " " + store.Roman(p.Number)
		}
	}
	var out []store.RefStation
	for id, s := range stations {
		where := systems[s.SystemID]
		if m, ok := moons[s.OrbitID]; ok {
			p := planets[m.PlanetID]
			where = cmp.Or(properNames[p], p) + " - " + cmp.Or(properNames[fmt.Sprint(p, m.Number)], fmt.Sprintf("Moon %d", m.Number))
		} else if p, ok := planets[s.OrbitID]; ok {
			where = cmp.Or(properNames[p], p)
		}
		op := operations[s.OperationID]
		name := where + " - " + corporations[s.OwnerID]
		if s.UseOperation {
			name += " " + op.Name.EN
		}
		out = append(out, store.RefStation{ID: int64(id), SystemID: s.SystemID, Name: strings.TrimSpace(name), Market: slices.Contains(op.Services, serviceMarket),
			Factory: slices.Contains(op.Services, serviceFactory), Laboratory: slices.Contains(op.Services, serviceLaboratory)})
	}
	return out
}
