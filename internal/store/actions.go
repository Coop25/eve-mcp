package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// What can have become of an action. Only a waiting one can still be decided,
// and nothing ever makes one wait again.
const (
	ActionWaiting  = "waiting"
	ActionRunning  = "running"
	ActionDone     = "done"
	ActionFailed   = "failed"  // EVE did not do it
	ActionUnknown  = "unknown" // nobody knows whether EVE did it
	ActionRejected = "rejected"
	ActionVoid     = "void" // nobody answered in time
)

const (
	// ActionLife is how long an action waits for an answer.
	ActionLife = time.Hour
	// ActionRunLimit is longer than any action runs. One that seems to run for
	// longer was cut short, such as by a restart.
	ActionRunLimit = 2 * time.Minute

	maxWaiting  = 20
	directSpan  = time.Hour
	maxDirect   = 60 // in directSpan
	keepActions = 30 * 24 * time.Hour
	keepNewest  = 200
)

var (
	// ErrTooMany means that the user has too many actions already.
	ErrTooMany = errors.New("store: too many actions")
	// ErrDecided means that an action does not wait for an answer any more.
	ErrDecided = errors.New("store: the action was decided already, or is void")
)

// Action is something to do in the game for a character.
type Action struct {
	ID                   string
	CharacterID          int64
	Option, Kind         string // stored together, as option/kind
	Body                 json.RawMessage
	State, Result        string
	CreatedAt, DecidedAt time.Time
}

// stateAt is the state with the time taken into account.
func (a Action) stateAt(now time.Time) string {
	switch {
	case a.State == ActionWaiting && !a.CreatedAt.After(now.Add(-ActionLife)):
		return ActionVoid
	case a.State == ActionRunning && a.DecidedAt.Before(now.Add(-ActionRunLimit)):
		return ActionUnknown
	}
	return a.State
}

// AskAction stores an action that the user has to decide on. ErrTooMany means
// that too many are waiting.
func (s *User) AskAction(ctx context.Context, a Action, now time.Time) error {
	a.State, a.CreatedAt, a.DecidedAt = ActionWaiting, now, time.Time{}
	_, err := s.addAction(ctx, a, now, maxWaiting, "SELECT count(*) FROM actions WHERE state = 'waiting'")
	return err
}

// StartAction stores an action that runs at once; FinishAction has to follow.
// ErrTooMany means that there were too many of these in the last hour. They
// are told from approved ones by having been decided when they were made.
func (s *User) StartAction(ctx context.Context, a Action, now time.Time) (id string, err error) {
	a.State, a.CreatedAt, a.DecidedAt = ActionRunning, now, now
	return s.addAction(ctx, a, now, maxDirect, "SELECT count(*) FROM actions WHERE decided_at = created_at AND created_at > ?", toMillis(now.Add(-directSpan)))
}

func (s *User) addAction(ctx context.Context, a Action, now time.Time, most int, count string, args ...any) (string, error) {
	if s.isHidden(a.CharacterID) {
		return "", ErrNotFound
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails
	a.ID = hex.EncodeToString(b)
	hourAgo := toMillis(now.Add(-ActionLife))
	return a.ID, s.write(ctx, func(tx *sql.Tx) error {
		if err := hasOption(ctx, tx, a.CharacterID, a.Option); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE actions SET state = 'void' WHERE state = 'waiting' AND created_at <= ?", hourAgo); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM actions WHERE created_at < ?
			OR (created_at < ? AND id NOT IN (SELECT id FROM actions ORDER BY created_at DESC LIMIT ?))`,
			toMillis(now.Add(-keepActions)), hourAgo, keepNewest); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, count, args...).Scan(&n); err != nil {
			return err
		}
		if n >= most {
			return ErrTooMany
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO actions (id, character_id, kind, body, state, created_at, decided_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
			a.ID, a.CharacterID, a.Option+"/"+a.Kind, []byte(a.Body), a.State, toMillis(a.CreatedAt), toMillis(a.DecidedAt))
		return err
	})
}

const actionCols = "id, character_id, kind, body, state, result, created_at, decided_at"

func scanAction(row interface{ Scan(...any) error }, now time.Time) (Action, error) {
	var a Action
	var kind string
	var body []byte
	var created, decided int64
	err := row.Scan(&a.ID, &a.CharacterID, &kind, &body, &a.State, &a.Result, &created, &decided)
	a.Option, a.Kind, _ = strings.Cut(kind, "/")
	a.Body, a.CreatedAt, a.DecidedAt = body, fromMillis(created), fromMillis(decided)
	a.State = a.stateAt(now)
	return a, err
}

// Action returns one action or ErrNotFound.
func (s *User) Action(ctx context.Context, id string, now time.Time) (Action, error) {
	return s.oneAction(s.db.QueryRowContext(ctx, "SELECT "+actionCols+" FROM actions WHERE id = ?", id), now)
}

func (s *User) oneAction(row *sql.Row, now time.Time) (Action, error) {
	a, err := scanAction(row, now)
	if errors.Is(err, sql.ErrNoRows) || err == nil && s.isHidden(a.CharacterID) {
		return Action{}, ErrNotFound
	}
	return a, err
}

// ClaimAction moves a waiting action to running, for one caller only: everybody
// else gets ErrDecided. The character still has to have the option.
func (s *User) ClaimAction(ctx context.Context, id string, now time.Time) (Action, error) {
	return s.decide(ctx, id, ActionRunning, now)
}

// RejectAction moves a waiting action to rejected.
func (s *User) RejectAction(ctx context.Context, id string, now time.Time) (Action, error) {
	return s.decide(ctx, id, ActionRejected, now)
}

func (s *User) decide(ctx context.Context, id, state string, now time.Time) (a Action, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		if a, err = s.oneAction(tx.QueryRowContext(ctx, "SELECT "+actionCols+" FROM actions WHERE id = ?", id), now); err != nil {
			return err
		}
		if a.State != ActionWaiting {
			return ErrDecided
		}
		if state == ActionRunning {
			if err := hasOption(ctx, tx, a.CharacterID, a.Option); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, "UPDATE actions SET state = ?, decided_at = ? WHERE id = ? AND state = 'waiting'", state, toMillis(now), id)
		return err
	})
	if err != nil {
		return Action{}, err
	}
	a.State, a.DecidedAt = state, now
	return a, nil
}

// VoidActions makes every waiting action void.
func (s *User) VoidActions(ctx context.Context) error {
	_, err := s.exec(ctx, "UPDATE actions SET state = 'void' WHERE state = 'waiting'")
	return err
}

// FinishAction says what became of a running action.
func (s *User) FinishAction(ctx context.Context, id, state, result string) error {
	return s.one(ctx, "UPDATE actions SET state = ?, result = ? WHERE id = ? AND state = 'running'", state, result, id)
}

// WaitingActions returns every action that waits for an answer, oldest first.
func (s *User) WaitingActions(ctx context.Context, now time.Time) ([]Action, error) {
	return s.actions(ctx, now, func(a Action) bool { return a.State == ActionWaiting },
		"WHERE state = 'waiting' ORDER BY created_at, id")
}

// PastActions returns the newest actions that do not wait, newest first.
func (s *User) PastActions(ctx context.Context, now time.Time, limit int) ([]Action, error) {
	return s.actions(ctx, now, func(a Action) bool { return a.State != ActionWaiting },
		"WHERE state <> 'waiting' OR created_at <= ? ORDER BY max(created_at, decided_at) DESC, id LIMIT ?", toMillis(now.Add(-ActionLife)), limit)
}

func (s *User) actions(ctx context.Context, now time.Time, keep func(Action) bool, where string, args ...any) ([]Action, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+actionCols+" FROM actions "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Action
	for rows.Next() {
		a, err := scanAction(rows, now)
		if err != nil {
			return nil, err
		}
		if keep(a) && !s.isHidden(a.CharacterID) {
			out = append(out, a)
		}
	}
	return out, rows.Err()
}

// forgetActions deletes a character's actions of options it does not have.
func forgetActions(ctx context.Context, tx *sql.Tx, charID int64, options []string) error {
	list, err := json.Marshal(slices.Concat([]string{""}, options))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM actions WHERE character_id = ?
		AND substr(kind, 1, instr(kind, '/') - 1) NOT IN (SELECT value FROM json_each(?))`, charID, string(list))
	return err
}
