package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// SkillRow is one trained skill.
type SkillRow struct {
	SkillID                   int32
	TrainedLevel, ActiveLevel int
	SP                        int64
}

// SkillSet is everything ESI reports about a character's skills.
type SkillSet struct {
	TotalSP, UnallocatedSP int64
	Rows                   []SkillRow
	UpdatedAt              time.Time
}

// ReplaceSkills replaces a character's skills and totals in one transaction.
func (s *Store) ReplaceSkills(ctx context.Context, charID int64, set SkillSet) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM skills WHERE character_id = ?", charID); err != nil {
			return err
		}
		for _, r := range set.Rows {
			if _, err := tx.ExecContext(ctx, "INSERT INTO skills (character_id, skill_id, trained_level, active_level, sp) VALUES (?, ?, ?, ?, ?)",
				charID, r.SkillID, r.TrainedLevel, r.ActiveLevel, r.SP); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO character_skill_totals (character_id, total_sp, unallocated_sp, updated_at)
			VALUES (?, ?, ?, ?)`, charID, set.TotalSP, set.UnallocatedSP, toMillis(set.UpdatedAt))
		return err
	})
}

// Skills returns a character's skills ordered by skill ID, or ErrNotFound
// when they were never synced.
func (s *Store) Skills(ctx context.Context, charID int64) (SkillSet, error) {
	var set SkillSet
	tx, err := s.read(ctx)
	if err != nil {
		return set, err
	}
	defer func() { _ = tx.Rollback() }()
	var at int64
	err = tx.QueryRowContext(ctx, "SELECT total_sp, unallocated_sp, updated_at FROM character_skill_totals WHERE character_id = ?", charID).
		Scan(&set.TotalSP, &set.UnallocatedSP, &at)
	if err != nil {
		return set, notFound(err)
	}
	set.UpdatedAt = fromMillis(at)
	rows, err := tx.QueryContext(ctx, "SELECT skill_id, trained_level, active_level, sp FROM skills WHERE character_id = ? ORDER BY skill_id", charID)
	if err != nil {
		return set, err
	}
	defer rows.Close()
	for rows.Next() {
		var r SkillRow
		if err := rows.Scan(&r.SkillID, &r.TrainedLevel, &r.ActiveLevel, &r.SP); err != nil {
			return set, err
		}
		set.Rows = append(set.Rows, r)
	}
	return set, rows.Err()
}

// Attributes are a character's training attributes.
type Attributes struct {
	Charisma, Intelligence, Memory, Perception, Willpower int
	UpdatedAt                                             time.Time
}

// SetAttributes stores a character's attributes.
func (s *Store) SetAttributes(ctx context.Context, charID int64, a Attributes) error {
	_, err := s.exec(ctx, `INSERT OR REPLACE INTO attributes (character_id, charisma, intelligence, memory, perception, willpower, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, charID, a.Charisma, a.Intelligence, a.Memory, a.Perception, a.Willpower, toMillis(a.UpdatedAt))
	return err
}

// Attributes returns a character's attributes, or ErrNotFound.
func (s *Store) Attributes(ctx context.Context, charID int64) (Attributes, error) {
	var a Attributes
	var at int64
	err := s.db.QueryRowContext(ctx, "SELECT charisma, intelligence, memory, perception, willpower, updated_at FROM attributes WHERE character_id = ?", charID).
		Scan(&a.Charisma, &a.Intelligence, &a.Memory, &a.Perception, &a.Willpower, &at)
	a.UpdatedAt = fromMillis(at)
	return a, notFound(err)
}

// QueueEntry is one skill in the training queue. The dates are nil while
// training is paused.
type QueueEntry struct {
	Position                                  int
	SkillID                                   int32
	FinishedLevel                             int
	StartDate, FinishDate                     *time.Time
	LevelStartSP, LevelEndSP, TrainingStartSP int64
}

// ReplaceQueue replaces a character's skill queue in one transaction.
func (s *Store) ReplaceQueue(ctx context.Context, charID int64, q []QueueEntry, at time.Time) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM skill_queue WHERE character_id = ?", charID); err != nil {
			return err
		}
		for _, e := range q {
			if _, err := tx.ExecContext(ctx, `INSERT INTO skill_queue (character_id, position, skill_id, finished_level,
				start_date, finish_date, level_start_sp, level_end_sp, training_start_sp) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				charID, e.Position, e.SkillID, e.FinishedLevel, nullMillis(e.StartDate), nullMillis(e.FinishDate),
				e.LevelStartSP, e.LevelEndSP, e.TrainingStartSP); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO skill_queue_meta (character_id, updated_at) VALUES (?, ?)", charID, toMillis(at))
		return err
	})
}

// Queue returns the skill queue by position and when it was synced, or
// ErrNotFound when it never was.
func (s *Store) Queue(ctx context.Context, charID int64) ([]QueueEntry, time.Time, error) {
	tx, err := s.read(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer func() { _ = tx.Rollback() }()
	var at int64
	if err := tx.QueryRowContext(ctx, "SELECT updated_at FROM skill_queue_meta WHERE character_id = ?", charID).Scan(&at); err != nil {
		return nil, time.Time{}, notFound(err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT position, skill_id, finished_level, start_date, finish_date, level_start_sp, level_end_sp, training_start_sp
		FROM skill_queue WHERE character_id = ? ORDER BY position`, charID)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer rows.Close()
	var out []QueueEntry
	for rows.Next() {
		var e QueueEntry
		var start, finish sql.NullInt64
		if err := rows.Scan(&e.Position, &e.SkillID, &e.FinishedLevel, &start, &finish, &e.LevelStartSP, &e.LevelEndSP, &e.TrainingStartSP); err != nil {
			return nil, time.Time{}, err
		}
		e.StartDate, e.FinishDate = ptrMillis(start), ptrMillis(finish)
		out = append(out, e)
	}
	return out, fromMillis(at), rows.Err()
}

// read starts a transaction that sees one consistent snapshot.
func (s *Store) read(ctx context.Context) (*sql.Tx, error) {
	return s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func nullMillis(t *time.Time) sql.NullInt64 {
	if t == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: t.UnixMilli(), Valid: true}
}

func ptrMillis(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.UnixMilli(v.Int64).UTC()
	return &t
}
