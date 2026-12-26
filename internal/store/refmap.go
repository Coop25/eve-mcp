package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// RefRegion is a region, which has one market.
type RefRegion struct {
	ID   int64
	Name string
}

// RefGate leads from one solar system to another.
type RefGate struct{ From, To int64 }

// RefStation is an NPC station and what it offers.
type RefStation struct {
	ID, SystemID int64
	Name         string // as the game writes it
	Market       bool
	Factory      bool // manufacturing
	Laboratory   bool // research, copying and invention
}

// RegionByName finds a region by name, ignoring case.
func (s *Ref) RegionByName(ctx context.Context, name string) (RefRegion, bool, error) {
	return s.region(ctx, "lower(name) = lower(?)", strings.TrimSpace(name))
}

// RegionByID finds a region by ID.
func (s *Ref) RegionByID(ctx context.Context, id int64) (RefRegion, bool, error) {
	return s.region(ctx, "id = ?", id)
}

func (s *Ref) region(ctx context.Context, where string, arg any) (r RefRegion, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT id, name FROM ref_regions WHERE "+where, arg).Scan(&r.ID, &r.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}

const stationQuery = "SELECT id, system_id, name, market, factory, laboratory FROM ref_stations WHERE "

func scanStation(rows *sql.Rows) (y RefStation, err error) {
	err = rows.Scan(&y.ID, &y.SystemID, &y.Name, &y.Market, &y.Factory, &y.Laboratory)
	return y, err
}

// Stations returns NPC stations by ID; unknown IDs are absent.
func (s *Ref) Stations(ctx context.Context, ids []int64) (map[int64]RefStation, error) {
	out := map[int64]RefStation{}
	err := s.byIDs(ctx, stationQuery+"id IN (SELECT value FROM json_each(?))", ids, func(rows *sql.Rows) error {
		y, err := scanStation(rows)
		out[y.ID] = y
		return err
	})
	return out, err
}

// StationsIn returns the NPC stations of solar systems, by name.
func (s *Ref) StationsIn(ctx context.Context, systems []int64) (out []RefStation, err error) {
	err = s.byIDs(ctx, stationQuery+"system_id IN (SELECT value FROM json_each(?)) ORDER BY name", systems, func(rows *sql.Rows) error {
		y, err := scanStation(rows)
		out = append(out, y)
		return err
	})
	return out, err
}

// StationsNamed finds NPC stations by name, ignoring case: the one with exactly
// that name, else at most a few that have the text in theirs.
func (s *Ref) StationsNamed(ctx context.Context, text string) (out []RefStation, err error) {
	rows, err := s.db.QueryContext(ctx, stationQuery+"instr(lower(name), lower(?)) > 0 ORDER BY lower(name) <> lower(?), name LIMIT 6", strings.TrimSpace(text), strings.TrimSpace(text))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		y, err := scanStation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, y)
	}
	if len(out) > 1 && strings.EqualFold(out[0].Name, strings.TrimSpace(text)) {
		out = out[:1]
	}
	return out, rows.Err()
}

// Gates returns, by solar system, those that its stargates lead to.
func (s *Ref) Gates(ctx context.Context) (map[int64][]int64, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT from_id, to_id FROM ref_gates")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]int64{}
	for rows.Next() {
		var g RefGate
		if err := rows.Scan(&g.From, &g.To); err != nil {
			return nil, err
		}
		out[g.From] = append(out[g.From], g.To)
	}
	return out, rows.Err()
}

// Manufactured returns, by blueprint, all that manufacture something the market
// trades.
func (s *Ref) Manufactured(ctx context.Context) (map[int32]RefBlueprint, error) {
	return s.madeWith(ctx, Manufacturing)
}

// Reacted is the same for reaction formulas.
func (s *Ref) Reacted(ctx context.Context) (map[int32]RefBlueprint, error) {
	return s.madeWith(ctx, Reaction)
}

// SystemsOf are the IDs of a region's solar systems.
func (s *Ref) SystemsOf(ctx context.Context, region int64) (ids []int64, err error) {
	err = s.byIDs(ctx, "SELECT id FROM ref_systems WHERE region_id IN (SELECT value FROM json_each(?)) ORDER BY id", []int64{region}, func(rows *sql.Rows) error {
		var id int64
		err := rows.Scan(&id)
		ids = append(ids, id)
		return err
	})
	return ids, err
}

func (s *Ref) madeWith(ctx context.Context, activity string) (map[int32]RefBlueprint, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.blueprint_id FROM ref_products p JOIN ref_types t ON t.id = p.type_id JOIN ref_types b ON b.id = p.blueprint_id
		WHERE p.activity = ? AND t.published AND t.market_group > 0 AND b.published`, activity)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int32
	for rows.Next() {
		var id int32
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return s.Blueprints(ctx, ids)
}

// StructuresIn returns the player structures in solar systems whose names are
// stored, which are those this user's characters had to do with.
func (s *User) StructuresIn(ctx context.Context, systems []int64) ([]Name, error) {
	list, err := json.Marshal(systems)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, category, system_id, updated_at FROM names
		WHERE name <> '' AND category = 'structure' AND system_id IN (SELECT value FROM json_each(?)) ORDER BY name`, string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Name
	for rows.Next() {
		var n Name
		var at int64
		if err := rows.Scan(&n.ID, &n.Name, &n.Category, &n.SystemID, &at); err != nil {
			return nil, err
		}
		n.UpdatedAt = fromMillis(at)
		out = append(out, n)
	}
	return out, rows.Err()
}
