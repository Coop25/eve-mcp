package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Activities of blueprints that make something to use or sell.
const (
	Manufacturing = "manufacturing"
	Reaction      = "reaction"
	invention     = "invention"
)

// RefBlueprint is one activity of a blueprint, with what one run takes.
type RefBlueprint struct {
	ID        int32
	Activity  string // as EVE Ref calls it: manufacturing, reaction, invention, copying, ...
	Seconds   int64
	MaxRuns   int64 // of a copy of it
	Materials map[int32]int64
	Skills    map[int32]int
	Products  []RefProduct
	// Invented is set on reading: the blueprint only comes from invention.
	Invented bool
}

// RefProduct is what one run gives. Probability is 1 unless it can fail.
type RefProduct struct {
	TypeID      int32
	Quantity    int64
	Probability float64
}

// RefSchematic is what a factory on a planet does in one cycle.
type RefSchematic struct {
	ID              int32
	Name            string
	Seconds         int64
	Inputs, Outputs map[int32]int64
}

// RefSystem is a solar system.
type RefSystem struct {
	ID       int64
	Name     string
	Security float64
	RegionID int64
}

// RefPlanet is a planet, the Number-th of its system.
type RefPlanet struct {
	ID, SystemID int64
	Number       int
}

// RefMoon is a moon, the Number-th of its planet.
type RefMoon struct {
	ID, PlanetID int64
	Number       int
}

// Types returns types by ID; unknown IDs are absent.
func (s *Ref) Types(ctx context.Context, ids []int32) (map[int32]RefType, error) {
	out := map[int32]RefType{}
	err := s.byIDs(ctx, refTypeQuery+"WHERE id IN (SELECT value FROM json_each(?))", ids, func(rows *sql.Rows) error {
		t, err := scanType(rows)
		out[t.ID] = t
		return err
	})
	return out, err
}

func (s *Ref) byIDs(ctx context.Context, query string, ids any, scan func(*sql.Rows) error) error {
	list, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx, query, string(list))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// makes finds blueprints that manufacture or react something, the published
// ones first.
const makes = `SELECT b.id, b.activity, b.seconds, b.max_runs, b.materials, b.skills, p.type_id, p.quantity, p.probability,
		EXISTS (SELECT 1 FROM ref_products i WHERE i.type_id = b.id AND i.activity = '` + invention + `')
	FROM ref_products p JOIN ref_blueprints b ON b.id = p.blueprint_id AND b.activity = p.activity
	LEFT JOIN ref_types t ON t.id = b.id
	WHERE p.activity IN ('` + Manufacturing + `', '` + Reaction + `') AND %s IN (SELECT value FROM json_each(?))
	ORDER BY coalesce(t.published, 0) DESC, b.id`

func (s *Ref) making(ctx context.Context, by string, ids []int32, key func(RefBlueprint) int32) (map[int32]RefBlueprint, error) {
	out := map[int32]RefBlueprint{}
	err := s.byIDs(ctx, fmt.Sprintf(makes, by), ids, func(rows *sql.Rows) error {
		var b RefBlueprint
		var p RefProduct
		var materials, skills []byte
		if err := rows.Scan(&b.ID, &b.Activity, &b.Seconds, &b.MaxRuns, &materials, &skills, &p.TypeID, &p.Quantity, &p.Probability, &b.Invented); err != nil {
			return err
		}
		b.Products = []RefProduct{p}
		if _, ok := out[key(b)]; ok {
			return nil
		}
		err := errors.Join(json.Unmarshal(materials, &b.Materials), json.Unmarshal(skills, &b.Skills))
		out[key(b)] = b
		return err
	})
	return out, err
}

// MadeBy returns, by product, the blueprint that manufactures or reacts it.
func (s *Ref) MadeBy(ctx context.Context, products []int32) (map[int32]RefBlueprint, error) {
	return s.making(ctx, "p.type_id", products, func(b RefBlueprint) int32 { return b.Products[0].TypeID })
}

// Blueprints returns, by blueprint, what it manufactures or reacts.
func (s *Ref) Blueprints(ctx context.Context, ids []int32) (map[int32]RefBlueprint, error) {
	return s.making(ctx, "b.id", ids, func(b RefBlueprint) int32 { return b.ID })
}

// ResearchSeconds are how long the first level of material and of time
// efficiency takes on a blueprint; the later ones take multiples of it.
func (s *Ref) ResearchSeconds(ctx context.Context, blueprints []int32) (map[int32][2]int64, error) {
	out := map[int32][2]int64{}
	err := s.byIDs(ctx, "SELECT id, activity = 'research_time', seconds FROM ref_blueprints WHERE activity IN ('research_material', 'research_time') AND id IN (SELECT value FROM json_each(?))", blueprints,
		func(rows *sql.Rows) error {
			var id int32
			var i int
			var seconds int64
			err := rows.Scan(&id, &i, &seconds)
			v := out[id]
			v[i] = seconds
			out[id] = v
			return err
		})
	return out, err
}

// Schematics returns all planetary schematics by ID.
func (s *Ref) Schematics(ctx context.Context) (map[int32]RefSchematic, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, name, seconds, inputs, outputs FROM ref_schematics")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int32]RefSchematic{}
	for rows.Next() {
		var c RefSchematic
		var in, made []byte
		if err := rows.Scan(&c.ID, &c.Name, &c.Seconds, &in, &made); err != nil {
			return nil, err
		}
		if err := errors.Join(json.Unmarshal(in, &c.Inputs), json.Unmarshal(made, &c.Outputs)); err != nil {
			return nil, err
		}
		out[c.ID] = c
	}
	return out, rows.Err()
}

// SystemByName finds a solar system by name, ignoring case.
func (s *Ref) SystemByName(ctx context.Context, name string) (RefSystem, bool, error) {
	var y RefSystem
	err := s.db.QueryRowContext(ctx, "SELECT id, name, security, region_id FROM ref_systems WHERE lower(name) = lower(?)", strings.TrimSpace(name)).Scan(&y.ID, &y.Name, &y.Security, &y.RegionID)
	if errors.Is(err, sql.ErrNoRows) {
		return y, false, nil
	}
	return y, err == nil, err
}

// Systems returns solar systems by ID; unknown IDs are absent.
func (s *Ref) Systems(ctx context.Context, ids []int64) (map[int64]RefSystem, error) {
	out := map[int64]RefSystem{}
	err := s.byIDs(ctx, "SELECT id, name, security, region_id FROM ref_systems WHERE id IN (SELECT value FROM json_each(?))", ids, func(rows *sql.Rows) error {
		var y RefSystem
		err := rows.Scan(&y.ID, &y.Name, &y.Security, &y.RegionID)
		out[y.ID] = y
		return err
	})
	return out, err
}

// PlanetNames returns the names of planets as the game writes them, such as
// "Jita IV"; unknown IDs are absent.
func (s *Ref) PlanetNames(ctx context.Context, ids []int64) (map[int64]string, error) {
	out := map[int64]string{}
	err := s.byIDs(ctx, "SELECT p.id, s.name, p.number FROM ref_planets p JOIN ref_systems s ON s.id = p.system_id WHERE p.id IN (SELECT value FROM json_each(?))", ids,
		func(rows *sql.Rows) error {
			var id int64
			var system string
			var n int
			err := rows.Scan(&id, &system, &n)
			out[id] = system + " " + Roman(n)
			return err
		})
	return out, err
}

// MoonNames returns the names of moons as the game writes them, such as
// "Jita IV - Moon 4"; unknown IDs are absent.
func (s *Ref) MoonNames(ctx context.Context, ids []int64) (map[int64]string, error) {
	out := map[int64]string{}
	err := s.byIDs(ctx, `SELECT m.id, s.name, p.number, m.number FROM ref_moons m JOIN ref_planets p ON p.id = m.planet_id JOIN ref_systems s ON s.id = p.system_id
		WHERE m.id IN (SELECT value FROM json_each(?))`, ids,
		func(rows *sql.Rows) error {
			var id int64
			var system string
			var planet, n int
			err := rows.Scan(&id, &system, &planet, &n)
			out[id] = fmt.Sprintf("%s %s - Moon %d", system, Roman(planet), n)
			return err
		})
	return out, err
}

var planetName = regexp.MustCompile(`(?i)^(.+?)\s+([ivxl]+|\d{1,2})(?:\s+-\s+(moon|asteroid belt)\s+(\d{1,3}))?$`)

// PlanetByName finds the solar system of a planet, or of a moon or belt at one,
// by a name such as "Jita IV" or "jita 4 - moon 4". name is how the game writes
// it. checked is false for a belt: those are not in the reference data, so only
// the planet is known to be there.
func (s *Ref) PlanetByName(ctx context.Context, text string) (system RefSystem, name string, checked, ok bool, err error) {
	m := planetName.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return system, "", false, false, nil
	}
	if system, ok, err = s.SystemByName(ctx, m[1]); err != nil || !ok {
		return system, "", false, false, err
	}
	number, _ := strconv.Atoi(m[2])
	for n := 1; number == 0 && n < 90; n++ {
		if strings.EqualFold(Roman(n), m[2]) {
			number = n
		}
	}
	query, args := "SELECT count(*) FROM ref_planets WHERE system_id = ? AND number = ?", []any{system.ID, number}
	name = system.Name + " " + Roman(number)
	checked = true
	switch strings.ToLower(m[3]) {
	case "moon":
		query = "SELECT count(*) FROM ref_moons m JOIN ref_planets p ON p.id = m.planet_id WHERE p.system_id = ? AND p.number = ? AND m.number = ?"
		args = append(args, m[4])
		name += " - Moon " + m[4]
	case "asteroid belt":
		name += " - Asteroid Belt " + m[4]
		checked = false
	}
	var n int
	err = s.db.QueryRowContext(ctx, query, args...).Scan(&n)
	return system, name, checked, err == nil && n > 0, err
}

// Roman writes a number as the game writes those of planets.
func Roman(n int) (s string) {
	for _, d := range []struct {
		value int
		text  string
	}{{50, "L"}, {40, "XL"}, {10, "X"}, {9, "IX"}, {5, "V"}, {4, "IV"}, {1, "I"}} {
		for ; n >= d.value; n -= d.value {
			s += d.text
		}
	}
	return s
}
