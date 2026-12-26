package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// RefType is an EVE item type. RequiredSkills holds direct prerequisites
// only (skill ID to level).
type RefType struct {
	ID             int32
	Name           string
	GroupID        int32
	GroupName      string
	CategoryID     int32
	Published      bool
	Volume         float64
	PackagedVolume float64 // as it is hauled; of ships far less than Volume
	Capacity       float64
	RequiredSkills map[int32]int
	// Slot is the dogma effect that says which kind of slot a module goes
	// into, 0 for what is not fitted.
	Slot int
	// MarketGroup is 0 for what cannot be on the market, such as blueprints that
	// only exist as copies.
	MarketGroup int32
}

// RefSkill is how a skill trains. The attributes are dogma attribute IDs.
type RefSkill struct {
	ID                         int32
	PrimaryAttr, SecondaryAttr int32
	Rank                       int
	// JobTimeBonus is by how many percent a level changes the time of the
	// manufacturing jobs that require the skill: -1 or 0, mostly.
	JobTimeBonus float64
}

// RefImplant is what an implant adds to attributes.
type RefImplant struct {
	ID    int32
	Bonus Attributes
}

// RefData is all reference data.
type RefData struct {
	Types      []RefType
	Skills     []RefSkill
	Implants   []RefImplant
	Blueprints []RefBlueprint
	Schematics []RefSchematic
	Systems    []RefSystem
	Planets    []RefPlanet
	Moons      []RefMoon
	Regions    []RefRegion
	Gates      []RefGate
	Stations   []RefStation
}

// ReplaceRefData is ReplaceRef with types and skills only.
func (s *Ref) ReplaceRefData(ctx context.Context, build string, types []RefType, skills []RefSkill) error {
	return s.ReplaceRef(ctx, build, RefData{Types: types, Skills: skills})
}

// ReplaceRef replaces all reference data in one transaction.
func (s *Ref) ReplaceRef(ctx context.Context, build string, d RefData) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		for _, t := range []string{"ref_types", "ref_skills", "ref_implants", "ref_blueprints", "ref_products", "ref_schematics", "ref_systems", "ref_planets", "ref_moons", "ref_regions", "ref_gates", "ref_stations"} {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+t); err != nil {
				return err
			}
		}
		if err := errors.Join(
			insert(ctx, tx, `INSERT INTO ref_types (id, name, group_id, group_name, category_id, published, volume, packaged_volume, capacity, required_skills, slot, market_group)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, d.Types, func(t RefType) []any {
				return []any{t.ID, t.Name, t.GroupID, t.GroupName, t.CategoryID, t.Published, t.Volume, t.PackagedVolume, t.Capacity, idJSON(t.RequiredSkills), t.Slot, t.MarketGroup}
			}),
			insert(ctx, tx, "INSERT INTO ref_skills (id, primary_attr, secondary_attr, rank, job_time_bonus) VALUES (?, ?, ?, ?, ?)", d.Skills,
				func(k RefSkill) []any { return []any{k.ID, k.PrimaryAttr, k.SecondaryAttr, k.Rank, k.JobTimeBonus} }),
			insert(ctx, tx, "INSERT INTO ref_implants (id, charisma, intelligence, memory, perception, willpower) VALUES (?, ?, ?, ?, ?, ?)", d.Implants,
				func(i RefImplant) []any {
					return []any{i.ID, i.Bonus.Charisma, i.Bonus.Intelligence, i.Bonus.Memory, i.Bonus.Perception, i.Bonus.Willpower}
				}),
			insert(ctx, tx, "INSERT INTO ref_blueprints (id, activity, seconds, max_runs, materials, skills) VALUES (?, ?, ?, ?, ?, ?)", d.Blueprints,
				func(b RefBlueprint) []any {
					return []any{b.ID, b.Activity, b.Seconds, b.MaxRuns, idJSON(b.Materials), idJSON(b.Skills)}
				}),
			insert(ctx, tx, "INSERT INTO ref_schematics (id, name, seconds, inputs, outputs) VALUES (?, ?, ?, ?, ?)", d.Schematics,
				func(c RefSchematic) []any {
					return []any{c.ID, c.Name, c.Seconds, idJSON(c.Inputs), idJSON(c.Outputs)}
				}),
			insert(ctx, tx, "INSERT INTO ref_systems (id, name, security, region_id) VALUES (?, ?, ?, ?)", d.Systems,
				func(y RefSystem) []any { return []any{y.ID, y.Name, y.Security, y.RegionID} }),
			insert(ctx, tx, "INSERT INTO ref_planets (id, system_id, number) VALUES (?, ?, ?)", d.Planets,
				func(p RefPlanet) []any { return []any{p.ID, p.SystemID, p.Number} }),
			insert(ctx, tx, "INSERT INTO ref_moons (id, planet_id, number) VALUES (?, ?, ?)", d.Moons,
				func(m RefMoon) []any { return []any{m.ID, m.PlanetID, m.Number} }),
			insert(ctx, tx, "INSERT INTO ref_regions (id, name) VALUES (?, ?)", d.Regions,
				func(r RefRegion) []any { return []any{r.ID, r.Name} }),
			insert(ctx, tx, "INSERT OR IGNORE INTO ref_gates (from_id, to_id) VALUES (?, ?)", d.Gates,
				func(g RefGate) []any { return []any{g.From, g.To} }),
			insert(ctx, tx, "INSERT INTO ref_stations (id, system_id, name, market, factory, laboratory) VALUES (?, ?, ?, ?, ?, ?)", d.Stations,
				func(s RefStation) []any {
					return []any{s.ID, s.SystemID, s.Name, s.Market, s.Factory, s.Laboratory}
				}),
		); err != nil {
			return err
		}
		for _, b := range d.Blueprints {
			if err := insert(ctx, tx, "INSERT INTO ref_products (type_id, activity, blueprint_id, quantity, probability) VALUES (?, ?, ?, ?, ?)", b.Products,
				func(p RefProduct) []any { return []any{p.TypeID, b.Activity, b.ID, p.Quantity, p.Probability} }); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO ref_meta (id, build) VALUES (1, ?)", build)
		return err
	})
}

func insert[T any](ctx context.Context, tx *sql.Tx, query string, list []T, values func(T) []any) error {
	if len(list) == 0 {
		return nil
	}
	ins, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return err
	}
	defer ins.Close()
	for _, v := range list {
		if _, err := ins.ExecContext(ctx, values(v)...); err != nil {
			return err
		}
	}
	return nil
}

// idJSON writes what is counted by ID.
func idJSON[N int | int64](m map[int32]N) string {
	if len(m) == 0 {
		return "{}"
	}
	b, _ := json.Marshal(m) // numbers cannot fail
	return string(b)
}

// RefBuild is the loaded reference data's build, "" when none is loaded.
func (s *Ref) RefBuild(ctx context.Context) (string, error) {
	var b string
	err := s.db.QueryRowContext(ctx, "SELECT build FROM ref_meta WHERE id = 1").Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return b, err
}

const refTypeQuery = "SELECT id, name, group_id, group_name, category_id, published, volume, packaged_volume, capacity, required_skills, slot, market_group FROM ref_types "

func scanType(row interface{ Scan(...any) error }) (RefType, error) {
	var t RefType
	var req []byte
	err := row.Scan(&t.ID, &t.Name, &t.GroupID, &t.GroupName, &t.CategoryID, &t.Published, &t.Volume, &t.PackagedVolume, &t.Capacity, &req, &t.Slot, &t.MarketGroup)
	if err == nil {
		err = json.Unmarshal(req, &t.RequiredSkills)
	}
	return t, err
}

func (s *Ref) refType(ctx context.Context, where string, arg any) (RefType, bool, error) {
	t, err := scanType(s.db.QueryRowContext(ctx, refTypeQuery+where, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return RefType{}, false, nil
	}
	return t, err == nil, err
}

// TypeByName finds a type by name, ignoring case and surrounding space, and
// prefers a published one when several share the name.
func (s *Ref) TypeByName(ctx context.Context, name string) (RefType, bool, error) {
	return s.refType(ctx, "WHERE lower(name) = lower(?) ORDER BY published DESC, id LIMIT 1", strings.TrimSpace(name))
}

// TypeByID finds a type by ID.
func (s *Ref) TypeByID(ctx context.Context, id int32) (RefType, bool, error) {
	return s.refType(ctx, "WHERE id = ?", id)
}

// TypeNames maps type IDs to names; unknown IDs are absent.
func (s *Ref) TypeNames(ctx context.Context, ids []int32) (map[int32]string, error) {
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	return s.idText(ctx, "SELECT id, name FROM ref_types WHERE id IN (SELECT value FROM json_each(?))", string(list))
}

// GroupNameOfSkills maps every skill's type ID to its group name.
func (s *Ref) GroupNameOfSkills(ctx context.Context) (map[int32]string, error) {
	return s.idText(ctx, "SELECT t.id, t.group_name FROM ref_types t JOIN ref_skills k ON k.id = t.id")
}

func (s *Ref) idText(ctx context.Context, query string, args ...any) (map[int32]string, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int32]string{}
	for rows.Next() {
		var id int32
		var text string
		if err := rows.Scan(&id, &text); err != nil {
			return nil, err
		}
		out[id] = text
	}
	return out, rows.Err()
}

// RefSkills returns every skill's training data by skill ID.
func (s *Ref) RefSkills(ctx context.Context) (map[int32]RefSkill, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, primary_attr, secondary_attr, rank, job_time_bonus FROM ref_skills")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int32]RefSkill{}
	for rows.Next() {
		var k RefSkill
		if err := rows.Scan(&k.ID, &k.PrimaryAttr, &k.SecondaryAttr, &k.Rank, &k.JobTimeBonus); err != nil {
			return nil, err
		}
		out[k.ID] = k
	}
	return out, rows.Err()
}

// ImplantBonuses returns what each implant adds to attributes, nothing for
// most; types that are not known are absent.
func (s *Ref) ImplantBonuses(ctx context.Context, ids []int32) (map[int32]Attributes, error) {
	out := map[int32]Attributes{}
	err := s.byIDs(ctx, `SELECT t.id, coalesce(i.charisma, 0), coalesce(i.intelligence, 0), coalesce(i.memory, 0), coalesce(i.perception, 0), coalesce(i.willpower, 0)
		FROM ref_types t LEFT JOIN ref_implants i ON i.id = t.id WHERE t.id IN (SELECT value FROM json_each(?))`, ids, func(rows *sql.Rows) error {
		var id int32
		var a Attributes
		err := rows.Scan(&id, &a.Charisma, &a.Intelligence, &a.Memory, &a.Perception, &a.Willpower)
		out[id] = a
		return err
	})
	return out, err
}
