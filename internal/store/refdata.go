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
	RequiredSkills map[int32]int
}

// RefSkill is how a skill trains. The attributes are dogma attribute IDs.
type RefSkill struct {
	ID                         int32
	PrimaryAttr, SecondaryAttr int32
	Rank                       int
}

// ReplaceRefData replaces all reference data in one transaction.
func (s *Shared) ReplaceRefData(ctx context.Context, build string, types []RefType, skills []RefSkill) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		for _, q := range []string{"DELETE FROM ref_types", "DELETE FROM ref_skills"} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		ins, err := tx.PrepareContext(ctx, `INSERT INTO ref_types (id, name, group_id, group_name, category_id, published, required_skills)
			VALUES (?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer ins.Close()
		for _, t := range types {
			req := []byte("{}")
			if len(t.RequiredSkills) > 0 {
				if req, err = json.Marshal(t.RequiredSkills); err != nil {
					return err
				}
			}
			if _, err := ins.ExecContext(ctx, t.ID, t.Name, t.GroupID, t.GroupName, t.CategoryID, t.Published, string(req)); err != nil {
				return err
			}
		}
		for _, k := range skills {
			if _, err := tx.ExecContext(ctx, "INSERT INTO ref_skills (id, primary_attr, secondary_attr, rank) VALUES (?, ?, ?, ?)",
				k.ID, k.PrimaryAttr, k.SecondaryAttr, k.Rank); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO ref_meta (id, build) VALUES (1, ?)", build)
		return err
	})
}

// RefBuild is the loaded reference data's build, "" when none is loaded.
func (s *Shared) RefBuild(ctx context.Context) (string, error) {
	var b string
	err := s.db.QueryRowContext(ctx, "SELECT build FROM ref_meta WHERE id = 1").Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return b, err
}

const refTypeQuery = "SELECT id, name, group_id, group_name, category_id, published, required_skills FROM ref_types "

func (s *Shared) refType(ctx context.Context, where string, arg any) (RefType, bool, error) {
	var t RefType
	var req string
	err := s.db.QueryRowContext(ctx, refTypeQuery+where, arg).
		Scan(&t.ID, &t.Name, &t.GroupID, &t.GroupName, &t.CategoryID, &t.Published, &req)
	if errors.Is(err, sql.ErrNoRows) {
		return RefType{}, false, nil
	}
	if err != nil {
		return RefType{}, false, err
	}
	err = json.Unmarshal([]byte(req), &t.RequiredSkills)
	return t, err == nil, err
}

// TypeByName finds a type by name, ignoring case and surrounding space, and
// prefers a published one when several share the name.
func (s *Shared) TypeByName(ctx context.Context, name string) (RefType, bool, error) {
	return s.refType(ctx, "WHERE lower(name) = lower(?) ORDER BY published DESC, id LIMIT 1", strings.TrimSpace(name))
}

// TypeByID finds a type by ID.
func (s *Shared) TypeByID(ctx context.Context, id int32) (RefType, bool, error) {
	return s.refType(ctx, "WHERE id = ?", id)
}

// TypeNames maps type IDs to names; unknown IDs are absent.
func (s *Shared) TypeNames(ctx context.Context, ids []int32) (map[int32]string, error) {
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	return s.idText(ctx, "SELECT id, name FROM ref_types WHERE id IN (SELECT value FROM json_each(?))", string(list))
}

// GroupNameOfSkills maps every skill's type ID to its group name.
func (s *Shared) GroupNameOfSkills(ctx context.Context) (map[int32]string, error) {
	return s.idText(ctx, "SELECT t.id, t.group_name FROM ref_types t JOIN ref_skills k ON k.id = t.id")
}

func (s *Shared) idText(ctx context.Context, query string, args ...any) (map[int32]string, error) {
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
func (s *Shared) RefSkills(ctx context.Context) (map[int32]RefSkill, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, primary_attr, secondary_attr, rank FROM ref_skills")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int32]RefSkill{}
	for rows.Next() {
		var k RefSkill
		if err := rows.Scan(&k.ID, &k.PrimaryAttr, &k.SecondaryAttr, &k.Rank); err != nil {
			return nil, err
		}
		out[k.ID] = k
	}
	return out, rows.Err()
}
