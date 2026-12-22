package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

var (
	// ErrOptionOff is returned for data of an option the character does not have.
	ErrOptionOff = errors.New("store: this option is off for the character")
	// ErrOtherCorporation is returned for data of a corporation the character
	// is not in.
	ErrOtherCorporation = errors.New("store: the character is in another corporation")
)

// Synced names stored data: endpoints, with their documents of the same name,
// and kinds of records.
type Synced struct{ Endpoints, Kinds []string }

// SetOptions replaces a character's options and deletes the data that only
// the options turned off were for, and the actions they allowed.
func (s *User) SetOptions(ctx context.Context, charID int64, options []string, gone Synced) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE characters SET options = ? WHERE id = ?", strings.Join(options, " "), charID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return errors.Join(err, ErrNotFound)
		}
		if err := forgetActions(ctx, tx, charID, options); err != nil {
			return err
		}
		return errors.Join(forget(ctx, tx, charID, gone), forgetNames(ctx, tx))
	})
}

// forgetNames deletes every name: nothing says which character or option one
// was for. Those still needed are asked for again.
func forgetNames(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM names")
	return err
}

func forget(ctx context.Context, tx *sql.Tx, charID int64, gone Synced) error {
	for _, d := range []struct {
		query string
		names []string
	}{{"DELETE FROM sync_state WHERE character_id = ? AND endpoint = ?", gone.Endpoints},
		{"DELETE FROM documents WHERE character_id = ? AND name = ?", gone.Endpoints},
		{"DELETE FROM records WHERE character_id = ? AND kind = ?", gone.Kinds}} {
		for _, n := range d.names {
			if _, err := tx.ExecContext(ctx, d.query, charID, n); err != nil {
				return err
			}
		}
	}
	return nil
}

// hasOption fails with ErrOptionOff unless the character has the option now, so
// that a fetch under way cannot bring back what turning it off deleted. With
// ofCorp it also fails unless the character is in that corporation now.
func hasOption(ctx context.Context, tx *sql.Tx, charID int64, option string, ofCorp ...int64) error {
	var options string
	var corp int64
	err := tx.QueryRowContext(ctx, "SELECT options, corporation_id FROM characters WHERE id = ?", charID).Scan(&options, &corp)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err == nil && option != "" && !slices.Contains(strings.Fields(options), option) {
		return ErrOptionOff
	}
	if err == nil && len(ofCorp) > 0 && ofCorp[0] != corp {
		return ErrOtherCorporation
	}
	return err
}

// PutDocument stores v as the newest state of one kind of data, which belongs
// to an option ("" for none), and with ofCorp to that corporation.
func (s *User) PutDocument(ctx context.Context, charID int64, option, name string, v any, at time.Time, ofCorp ...int64) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := hasOption(ctx, tx, charID, option, ofCorp...); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO documents (character_id, name, body, updated_at) VALUES (?, ?, ?, ?)", charID, name, b, toMillis(at))
		return err
	})
}

// Document decodes one kind of data into v, or returns ErrNotFound when it was
// never fetched.
func (s *User) Document(ctx context.Context, charID int64, name string, v any) (at time.Time, err error) {
	if s.isHidden(charID) {
		return at, ErrNotFound
	}
	var b []byte
	var ms int64
	err = s.db.QueryRowContext(ctx, "SELECT body, updated_at FROM documents WHERE character_id = ? AND name = ?", charID, name).Scan(&b, &ms)
	if errors.Is(err, sql.ErrNoRows) {
		return at, ErrNotFound
	}
	if err != nil {
		return at, err
	}
	return fromMillis(ms), json.Unmarshal(b, v)
}

// Record is one thing that happened, such as a wallet entry.
type Record struct {
	ID   int64
	At   time.Time
	Body json.RawMessage
}

// PutRecords adds records, replacing those with the same ID, and returns how
// many of them are new. They belong to an option ("" for none), and with
// ofCorp to that corporation.
func (s *User) PutRecords(ctx context.Context, charID int64, option, kind string, list []Record, ofCorp ...int64) (added int, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		added = 0
		if err := hasOption(ctx, tx, charID, option, ofCorp...); err != nil {
			return err
		}
		for _, r := range list {
			var have []byte
			err := tx.QueryRowContext(ctx, "SELECT body FROM records WHERE character_id = ? AND kind = ? AND id = ?", charID, kind, r.ID).Scan(&have)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err == nil && bytes.Equal(have, r.Body) {
				continue // most of what EVE lists was there the last time
			}
			if err != nil {
				added++
			}
			if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO records (character_id, kind, id, at, body) VALUES (?, ?, ?, ?, ?)",
				charID, kind, r.ID, toMillis(r.At), []byte(r.Body)); err != nil {
				return err
			}
		}
		return nil
	})
	return added, err
}

// Record returns one record or ErrNotFound.
func (s *User) Record(ctx context.Context, charID int64, kind string, id int64) (Record, error) {
	r := Record{ID: id}
	if s.isHidden(charID) {
		return r, ErrNotFound
	}
	var at int64
	var b []byte
	err := s.db.QueryRowContext(ctx, "SELECT at, body FROM records WHERE character_id = ? AND kind = ? AND id = ?", charID, kind, id).Scan(&at, &b)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	r.At, r.Body = fromMillis(at), b
	return r, err
}

// Records returns a kind's records from since (zero: all) on, newest first, at
// most limit (0: all).
func (s *User) Records(ctx context.Context, charID int64, kind string, since time.Time, limit int) ([]Record, error) {
	if s.isHidden(charID) {
		return nil, nil
	}
	if limit <= 0 {
		limit = -1
	}
	rows, err := s.db.QueryContext(ctx, "SELECT id, at, body FROM records WHERE character_id = ? AND kind = ? AND at >= ? ORDER BY at DESC, id DESC LIMIT ?",
		charID, kind, toMillis(since), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		var r Record
		var at int64
		var b []byte
		if err := rows.Scan(&r.ID, &at, &b); err != nil {
			return nil, err
		}
		r.At, r.Body = fromMillis(at), b
		out = append(out, r)
	}
	return out, rows.Err()
}

// Name is what an ID stands for. Name is "" when EVE did not say.
type Name struct {
	ID             int64
	Name, Category string
	SystemID       int64 // of a structure
	UpdatedAt      time.Time
}

// PutNames stores names.
func (s *User) PutNames(ctx context.Context, list []Name) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		for _, n := range list {
			if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO names (id, name, category, system_id, updated_at) VALUES (?, ?, ?, ?, ?)",
				n.ID, n.Name, n.Category, n.SystemID, toMillis(n.UpdatedAt)); err != nil {
				return err
			}
		}
		return nil
	})
}

// Names returns the stored names of ids.
func (s *User) Names(ctx context.Context, ids []int64) (map[int64]Name, error) {
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT id, name, category, system_id, updated_at FROM names WHERE id IN (SELECT value FROM json_each(?))", string(list))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]Name{}
	for rows.Next() {
		var n Name
		var at int64
		if err := rows.Scan(&n.ID, &n.Name, &n.Category, &n.SystemID, &at); err != nil {
			return nil, err
		}
		n.UpdatedAt = fromMillis(at)
		out[n.ID] = n
	}
	return out, rows.Err()
}
