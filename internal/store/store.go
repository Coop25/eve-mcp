// Package store keeps the server's data in SQLite: one shared file with the
// users, the audit log and reference data, and one file for each user's
// characters. The two are separate types, so code holding one user's file
// cannot reach anything else.
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite" // database/sql driver "sqlite"
)

var (
	// ErrNotFound is returned when a row does not exist.
	ErrNotFound = errors.New("not found")
	// ErrOldSchema means the database is from before there were users.
	ErrOldSchema = errors.New("this database is from a version for a single user and cannot be converted; move it away to start fresh")
	// ErrStopped is returned for a write to the file of a user who was
	// suspended, cut off or removed.
	ErrStopped = errors.New("store: this user is stopped")
)

const (
	sharedVersion = 2
	userVersion   = 1
)

var (
	//go:embed shared.sql
	sharedSchema string
	//go:embed user.sql
	userSchema string
)

// WriteLimit is what may still be written to a user's file.
type WriteLimit int

// From everything to nothing.
const (
	WriteAll    WriteLimit = iota
	WriteTokens            // only a refresh token EVE has already replaced
	WriteNothing
)

// file is one database file. Safe for concurrent use.
type file struct {
	db *sql.DB
	// writeMu serializes writers: SQLite allows one at a time.
	writeMu sync.Mutex
	limit   WriteLimit // guarded by writeMu
}

// Shared is the database all users share.
type Shared struct{ *file }

// User is one user's own database.
type User struct {
	*file
	mu     sync.Mutex
	hidden map[int64]bool
}

// OpenShared opens the shared database at path, creating it (readable by this
// user only) and its directory when missing.
func OpenShared(path string) (*Shared, error) {
	f, err := openFile(path, os.O_RDWR|os.O_CREATE)
	if err != nil {
		return nil, err
	}
	err = f.write(context.Background(), func(tx *sql.Tx) error {
		v, err := version(tx)
		switch {
		case err != nil || v == sharedVersion:
			return err
		case v == 0:
			return create(tx, sharedSchema, sharedVersion)
		case v < sharedVersion:
			return ErrOldSchema
		}
		return fmt.Errorf("schema version %d is newer than this program (%d)", v, sharedVersion)
	})
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("open database: %w", err)
	}
	return &Shared{f}, nil
}

// CreateUser makes a new file for userID; one that exists is an error.
func CreateUser(path, userID string) (*User, error) {
	f, err := openFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return nil, err
	}
	err = f.write(context.Background(), func(tx *sql.Tx) error {
		if err := create(tx, userSchema, userVersion); err != nil {
			return err
		}
		_, err := tx.Exec("INSERT INTO owner (id, user_id) VALUES (1, ?)", userID)
		return err
	})
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("create user database: %w", err)
	}
	return &User{file: f}, nil
}

// OpenUser opens the file of userID. It fails when the file is missing or
// belongs to somebody else.
func OpenUser(path, userID string) (*User, error) {
	f, err := openFile(path, os.O_RDWR)
	if err != nil {
		return nil, err
	}
	err = f.write(context.Background(), func(tx *sql.Tx) error {
		v, err := version(tx)
		if err != nil {
			return err
		}
		if v != userVersion {
			return fmt.Errorf("schema version %d, want %d", v, userVersion)
		}
		var got string
		if err := tx.QueryRow("SELECT user_id FROM owner WHERE id = 1").Scan(&got); err != nil {
			return errors.New("not a user's database")
		}
		if got != userID {
			return errors.New("the file belongs to another user")
		}
		return nil
	})
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("open user database: %w", err)
	}
	return &User{file: f}, nil
}

func openFile(path string, flags int) (*file, error) {
	if flags&os.O_CREATE != 0 {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
	}
	// SQLite gives its -wal and -shm files the mode of the main file.
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	dsn := "file:" + (&url.URL{Path: filepath.ToSlash(path)}).EscapedPath() +
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	return &file{db: db}, nil
}

func version(tx *sql.Tx) (v int, err error) {
	err = tx.QueryRow("PRAGMA user_version").Scan(&v)
	return v, err
}

func create(tx *sql.Tx, schema string, version int) error {
	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	_, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", version))
	return err
}

// Limit sets what may be written from now on. When it returns, no write that
// was allowed before is still running.
func (u *User) Limit(l WriteLimit) {
	u.writeMu.Lock()
	defer u.writeMu.Unlock()
	u.limit = l
}

// Hide keeps characters out of every lookup until they sign in again.
func (u *User) Hide(ids []int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.hidden = map[int64]bool{}
	for _, id := range ids {
		u.hidden[id] = true
	}
}

func (u *User) isHidden(id int64) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hidden[id]
}

// Close closes the database.
func (s *file) Close() error { return s.db.Close() }

// write runs fn in one write transaction.
func (s *file) write(ctx context.Context, fn func(*sql.Tx) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.limit != WriteAll {
		return ErrStopped
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// exec runs one write statement and returns how many rows it changed.
func (s *file) exec(ctx context.Context, query string, args ...any) (int64, error) {
	return s.execIf(ctx, WriteAll, query, args...)
}

// execIf is exec for a write that is allowed up to the limit most.
func (s *file) execIf(ctx context.Context, most WriteLimit, query string, args ...any) (int64, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.limit > most {
		return 0, ErrStopped
	}
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// GetSetting returns a setting; ok is false when it was never set.
func (s *file) GetSetting(ctx context.Context, key string) (value string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return value, err == nil, err
}

const setSetting = "INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value"

// SetSetting creates or replaces a setting.
func (s *file) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.exec(ctx, setSetting, key, value)
	return err
}

func toMillis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func fromMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}
