package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// SyncState is the schedule of one (character, endpoint) pair. ExpiresAt is
// the earliest next request: ESI's Expires, or the end of a backoff.
type SyncState struct {
	CharacterID       int64
	Endpoint, ETag    string
	ExpiresAt, LastOK time.Time
	LastError         string
	Failures          int
}

const syncStateCols = "character_id, endpoint, etag, expires_at, last_ok, last_error, failures"

func scanSyncState(row interface{ Scan(...any) error }) (SyncState, error) {
	var st SyncState
	var exp, ok int64
	err := row.Scan(&st.CharacterID, &st.Endpoint, &st.ETag, &exp, &ok, &st.LastError, &st.Failures)
	st.ExpiresAt, st.LastOK = fromMillis(exp), fromMillis(ok)
	return st, err
}

// GetSyncState returns one pair's state; ok is false when it never synced.
func (s *User) GetSyncState(ctx context.Context, charID int64, endpoint string) (st SyncState, ok bool, err error) {
	st, err = scanSyncState(s.db.QueryRowContext(ctx, "SELECT "+syncStateCols+" FROM sync_state WHERE character_id = ? AND endpoint = ?", charID, endpoint))
	if errors.Is(err, sql.ErrNoRows) {
		return SyncState{}, false, nil
	}
	return st, err == nil, err
}

// PutSyncState creates or replaces one pair's state.
func (s *User) PutSyncState(ctx context.Context, st SyncState) error {
	return s.write(ctx, func(tx *sql.Tx) error { return putSyncState(ctx, tx, st) })
}

func putSyncState(ctx context.Context, tx *sql.Tx, st SyncState) error {
	_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO sync_state ("+syncStateCols+") VALUES (?, ?, ?, ?, ?, ?, ?)",
		st.CharacterID, st.Endpoint, st.ETag, toMillis(st.ExpiresAt), toMillis(st.LastOK), st.LastError, st.Failures)
	return err
}

// PutSyncStateOf is PutSyncState for data that belongs to an option ("" for
// none), and with ofCorp to that corporation. Without this, a fetch under way
// could leave the state behind of data that is deleted.
func (s *User) PutSyncStateOf(ctx context.Context, st SyncState, option string, ofCorp ...int64) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := hasOption(ctx, tx, st.CharacterID, option, ofCorp...); err != nil {
			return err
		}
		return putSyncState(ctx, tx, st)
	})
}

// ListSyncState returns every state of a character, by endpoint name.
func (s *User) ListSyncState(ctx context.Context, charID int64) ([]SyncState, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+syncStateCols+" FROM sync_state WHERE character_id = ? ORDER BY endpoint", charID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SyncState
	for rows.Next() {
		st, err := scanSyncState(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}
