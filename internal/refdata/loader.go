// Package refdata loads EVE Ref reference data (types, skills, blueprints,
// planets and so on) into the store.
package refdata

import (
	"archive/tar"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"

	"github.com/ulikunitz/xz"

	"github.com/Coop25/eve-mcp/internal/store"
)

type refMeta struct {
	BuildTime string `json:"build_time"`
	SDE       struct {
		Version int64 `json:"version"`
	} `json:"sde"`
}

// build is the SDE version, falling back to the archive's build time.
func (m refMeta) build() string {
	if m.SDE.Version != 0 {
		return strconv.FormatInt(m.SDE.Version, 10)
	}
	return m.BuildTime
}

type name struct {
	EN string `json:"en"`
}

type refType struct {
	Name           name          `json:"name"`
	GroupID        int32         `json:"group_id"`
	CategoryID     int32         `json:"category_id"`
	Published      bool          `json:"published"`
	Volume         float64       `json:"volume"`
	Packaged       float64       `json:"packaged_volume"`
	Capacity       float64       `json:"capacity"`
	MarketGroup    int32         `json:"market_group_id"`
	RequiredSkills map[int32]int `json:"required_skills"`
	// Only a few of hundreds, so that reading them all stays cheap.
	Dogma struct {
		JobTimePerLevel dogmaValue `json:"1982"` // manufactureTimePerLevel
		Charisma        dogmaValue `json:"175"`
		Intelligence    dogmaValue `json:"176"`
		Memory          dogmaValue `json:"177"`
		Perception      dogmaValue `json:"178"`
		Willpower       dogmaValue `json:"179"`
	} `json:"dogma_attributes"`
	Effects struct {
		Low       *struct{} `json:"11"`
		High      *struct{} `json:"12"`
		Medium    *struct{} `json:"13"`
		Rig       *struct{} `json:"2663"`
		Subsystem *struct{} `json:"3772"`
		Service   *struct{} `json:"6306"`
	} `json:"dogma_effects"`
}

type dogmaValue struct {
	Value float64 `json:"value"`
}

const categoryImplant = 20

func (t refType) bonus() store.Attributes {
	d := t.Dogma
	return store.Attributes{Charisma: int(d.Charisma.Value), Intelligence: int(d.Intelligence.Value), Memory: int(d.Memory.Value),
		Perception: int(d.Perception.Value), Willpower: int(d.Willpower.Value)}
}

// slot is the effect that says where a module goes. None has two of them.
func (t refType) slot() int {
	switch e := t.Effects; {
	case e.Low != nil:
		return 11
	case e.High != nil:
		return 12
	case e.Medium != nil:
		return 13
	case e.Rig != nil:
		return 2663
	case e.Subsystem != nil:
		return 3772
	case e.Service != nil:
		return 6306
	}
	return 0
}

type refGroup struct {
	Name name `json:"name"`
}

type refSkill struct {
	Primary   int32   `json:"primary_dogma_attribute_id"`
	Secondary int32   `json:"secondary_dogma_attribute_id"`
	Rank      float64 `json:"training_time_multiplier"`
}

type refItems map[int32]struct {
	Quantity    int64    `json:"quantity"`
	Probability *float64 `json:"probability"`
}

func (r refItems) quantities() map[int32]int64 {
	m := make(map[int32]int64, len(r))
	for id, i := range r {
		m[id] = i.Quantity
	}
	return m
}

type refBlueprint struct {
	MaxRuns    int64 `json:"max_production_limit"`
	Activities map[string]struct {
		Time      int64         `json:"time"`
		Materials refItems      `json:"materials"`
		Products  refItems      `json:"products"`
		Skills    map[int32]int `json:"required_skills"`
	} `json:"activities"`
}

type refSchematic struct {
	Name      name     `json:"name"`
	CycleTime int64    `json:"cycle_time"`
	Materials refItems `json:"materials"`
	Products  refItems `json:"products"`
}

type refSystem struct {
	Name     name    `json:"name"`
	Security float64 `json:"security_status"`
	RegionID int64   `json:"region_id"`
}

type refPlanet struct {
	SystemID int64 `json:"solar_system_id"`
	Number   int   `json:"celestial_index"`
}

type refMoon struct {
	PlanetID int64 `json:"orbit_id"`
	Number   int   `json:"orbit_index"`
}

type refRegion struct {
	Name name `json:"name"`
}

type refCorporation struct {
	Name name `json:"name"`
}

type refStargate struct {
	SystemID    int64 `json:"solar_system_id"`
	Destination struct {
		SystemID int64 `json:"solar_system_id"`
	} `json:"destination"`
}

type refStation struct {
	SystemID     int64 `json:"solar_system_id"`
	OrbitID      int64 `json:"orbit_id"`
	OwnerID      int32 `json:"owner_id"`
	OperationID  int32 `json:"operation_id"`
	UseOperation bool  `json:"use_operation_name"`
}

type refOperation struct {
	Name     name    `json:"operation_name"`
	Services []int32 `json:"services"`
}

// What a station offers, in station_services.json.
const (
	serviceMarket     = 7
	serviceFactory    = 14
	serviceLaboratory = 15
)

// wanted are the files read. What the archive has after them is not even
// downloaded.
var wanted = []string{"meta.json", "types.json", "groups.json", "skills.json", "blueprints.json", "regions.json", "schematics.json", "solar_systems.json", "planets.json",
	"npc_corporations.json", "moons.json", "stargates.json", "npc_stations.json", "station_operations.json"}

// Load downloads the reference-data tar.xz from url and replaces the store's
// reference data in one transaction. loaded is false when the archive's build
// is the stored one. On any error the stored data stays as it was.
func Load(ctx context.Context, hc *http.Client, url, userAgent string, st *store.Ref) (loaded bool, err error) {
	stored, err := st.RefBuild(ctx)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := hc.Do(req)
	if err != nil {
		return false, fmt.Errorf("download reference data: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("download reference data: HTTP %d", resp.StatusCode)
	}
	xr, err := xz.NewReader(bufio.NewReaderSize(resp.Body, 1<<16))
	if err != nil {
		return false, fmt.Errorf("open xz: %w", err)
	}

	var build string
	var d store.RefData
	jobTime := map[int32]float64{}
	groups := map[int32]string{}
	corporations := map[int32]string{}
	stations := map[int32]refStation{}
	operations := map[int32]refOperation{}
	seen := map[string]bool{}
	tr := tar.NewReader(xr)
	for len(seen) < len(wanted) {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return false, fmt.Errorf("read tar: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		file := path.Base(hdr.Name)
		switch file {
		case "meta.json":
			var m refMeta
			if err = json.NewDecoder(tr).Decode(&m); err == nil && m.build() == "" {
				err = errors.New("no build identifier")
			}
			build = m.build()
			if err == nil && build == stored {
				return false, nil
			}
		case "types.json":
			err = streamEntries(tr, func(id int32, t refType) {
				if t.Name.EN != "" {
					d.Types = append(d.Types, store.RefType{ID: id, Name: t.Name.EN, GroupID: t.GroupID, CategoryID: t.CategoryID,
						Published: t.Published, Volume: t.Volume, PackagedVolume: t.Packaged, Capacity: t.Capacity, RequiredSkills: t.RequiredSkills, Slot: t.slot(), MarketGroup: t.MarketGroup})
				}
				if v := t.Dogma.JobTimePerLevel.Value; v != 0 {
					jobTime[id] = v
				}
				if b := t.bonus(); t.CategoryID == categoryImplant && b != (store.Attributes{}) {
					d.Implants = append(d.Implants, store.RefImplant{ID: id, Bonus: b})
				}
			})
		case "groups.json":
			err = streamEntries(tr, func(id int32, g refGroup) { groups[id] = g.Name.EN })
		case "skills.json":
			err = streamEntries(tr, func(id int32, k refSkill) {
				d.Skills = append(d.Skills, store.RefSkill{ID: id, PrimaryAttr: k.Primary, SecondaryAttr: k.Secondary, Rank: int(k.Rank)})
			})
		case "blueprints.json":
			err = streamEntries(tr, func(id int32, b refBlueprint) {
				for activity, a := range b.Activities {
					r := store.RefBlueprint{ID: id, Activity: activity, Seconds: a.Time, MaxRuns: b.MaxRuns, Materials: a.Materials.quantities(), Skills: a.Skills}
					for product, p := range a.Products {
						chance := 1.0
						if p.Probability != nil {
							chance = *p.Probability
						}
						r.Products = append(r.Products, store.RefProduct{TypeID: product, Quantity: p.Quantity, Probability: chance})
					}
					d.Blueprints = append(d.Blueprints, r)
				}
			})
		case "schematics.json":
			err = streamEntries(tr, func(id int32, c refSchematic) {
				d.Schematics = append(d.Schematics, store.RefSchematic{ID: id, Name: c.Name.EN, Seconds: c.CycleTime, Inputs: c.Materials.quantities(), Outputs: c.Products.quantities()})
			})
		case "solar_systems.json":
			err = streamEntries(tr, func(id int32, y refSystem) {
				d.Systems = append(d.Systems, store.RefSystem{ID: int64(id), Name: y.Name.EN, Security: y.Security, RegionID: y.RegionID})
			})
		case "planets.json":
			err = streamEntries(tr, func(id int32, p refPlanet) {
				d.Planets = append(d.Planets, store.RefPlanet{ID: int64(id), SystemID: p.SystemID, Number: p.Number})
			})
		case "moons.json":
			err = streamEntries(tr, func(id int32, m refMoon) {
				d.Moons = append(d.Moons, store.RefMoon{ID: int64(id), PlanetID: m.PlanetID, Number: m.Number})
			})
		case "regions.json":
			err = streamEntries(tr, func(id int32, r refRegion) {
				d.Regions = append(d.Regions, store.RefRegion{ID: int64(id), Name: r.Name.EN})
			})
		case "npc_corporations.json":
			err = streamEntries(tr, func(id int32, c refCorporation) { corporations[id] = c.Name.EN })
		case "stargates.json":
			err = streamEntries(tr, func(_ int32, g refStargate) {
				d.Gates = append(d.Gates, store.RefGate{From: g.SystemID, To: g.Destination.SystemID})
			})
		case "npc_stations.json":
			err = streamEntries(tr, func(id int32, s refStation) { stations[id] = s })
		case "station_operations.json":
			err = streamEntries(tr, func(id int32, o refOperation) { operations[id] = o })
		default:
			continue
		}
		if err != nil {
			return false, fmt.Errorf("read %s: %w", hdr.Name, err)
		}
		seen[file] = true
	}
	if len(seen) < len(wanted) || min(len(d.Types), len(groups), len(d.Skills), len(d.Blueprints), len(d.Schematics), len(d.Systems), len(d.Planets), len(d.Moons),
		len(d.Regions), len(corporations), len(d.Gates), len(stations), len(operations)) == 0 {
		return false, fmt.Errorf("reference data archive lacks one of %v, or it is empty", wanted)
	}
	for i := range d.Types {
		d.Types[i].GroupName = groups[d.Types[i].GroupID]
	}
	for i := range d.Skills {
		d.Skills[i].JobTimeBonus = jobTime[d.Skills[i].ID]
	}
	d.Stations = named(stations, operations, corporations, d)
	if err := st.ReplaceRef(ctx, build, d); err != nil {
		return false, fmt.Errorf("store reference data: %w", err)
	}
	return true, nil
}

// streamEntries decodes a JSON object keyed by ID one entry at a time, since
// types.json is hundreds of megabytes.
func streamEntries[T any](r io.Reader, fn func(id int32, v T)) error {
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('{') {
		return fmt.Errorf("unexpected top-level JSON token %v", tok)
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		id, err := strconv.ParseInt(key.(string), 10, 32)
		if err != nil {
			return fmt.Errorf("key %q is not an ID", key)
		}
		var v T
		if err := dec.Decode(&v); err != nil {
			return fmt.Errorf("entry %d: %w", id, err)
		}
		fn(int32(id), v)
	}
	_, err = dec.Token()
	return err
}
