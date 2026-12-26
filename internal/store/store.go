// Package store keeps the server's data in SQLite: one shared file with the
// users, their MCP connections and the audit log, one file for each user's
// characters, and one with EVE's public reference data. They are separate
// types, so code holding one user's file cannot reach anything else. All but
// the reference data are encrypted as a whole (SEC-44).
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"modernc.org/sqlite" // also the database/sql driver "sqlite"
	sqlite3 "modernc.org/sqlite/lib"
	"modernc.org/sqlite/vfs/xts"
)

var (
	// ErrNotFound is returned when a row does not exist.
	ErrNotFound = errors.New("not found")
	// ErrKey means a file is not readable with the key.
	ErrKey = errors.New("the file cannot be decrypted: EVE_MCP_SECRET_KEY is not the one it was made with, or the file is damaged or from before files were encrypted")
	// ErrStopped is returned for a write to the file of a user who was
	// suspended, cut off or removed.
	ErrStopped = errors.New("store: this user is stopped")
)

const (
	sharedVersion = 3
	refVersion    = 3
	userVersion   = 2
)

var (
	//go:embed shared.sql
	sharedSchema string
	//go:embed user.sql
	userSchema string
	//go:embed user_v2.sql
	userV2 string
	//go:embed ref.sql
	refSchema string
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
	path  string
	db    *sql.DB
	crypt io.Closer // nil when not encrypted
	// writeMu serializes writers: SQLite allows one at a time.
	writeMu sync.Mutex
	limit   WriteLimit // guarded by writeMu
}

// Shared is the database all users share.
type Shared struct{ *file }

// Ref is EVE's public reference data.
type Ref struct{ *file }

// User is one user's own database.
type User struct {
	*file
	mu     sync.Mutex
	hidden map[int64]bool
}

// OpenShared opens the shared database at path, creating it (readable by this
// user only) and its directory when missing.
func OpenShared(path string, key []byte) (*Shared, error) {
	f, err := openOrCreate(path, key, sharedSchema, sharedVersion)
	if err != nil {
		return nil, fmt.Errorf("open the shared database: %w", err)
	}
	return &Shared{f}, nil
}

// OpenRef opens the reference data at path, creating it when missing. Another
// version's is thrown away: it is public, and empty data is loaded again.
func OpenRef(path string) (*Ref, error) {
	f, err := openFile(path, os.O_RDWR|os.O_CREATE, nil)
	if err == nil {
		if err = f.write(context.Background(), remakeRef); err != nil {
			_ = f.Close()
		}
	}
	if err != nil {
		return nil, fmt.Errorf("open the item list: %w", err)
	}
	return &Ref{f}, nil
}

func remakeRef(tx *sql.Tx) error {
	v, err := version(tx)
	if err != nil || v == refVersion {
		return err
	}
	var drop string
	if err := tx.QueryRow(`SELECT coalesce(group_concat('DROP TABLE "' || name || '";', ' '), '') FROM sqlite_master
		WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`).Scan(&drop); err != nil {
		return err
	}
	return create(tx, drop+refSchema, refVersion)
}

func openOrCreate(path string, key []byte, schema string, want int) (*file, error) {
	f, err := openFile(path, os.O_RDWR|os.O_CREATE, key)
	if err != nil {
		return nil, err
	}
	err = f.write(context.Background(), func(tx *sql.Tx) error {
		v, err := version(tx)
		switch {
		case err != nil || v == want:
			return err
		case v == 0:
			return create(tx, schema, want)
		}
		return fmt.Errorf("schema version %d, want %d", v, want)
	})
	if err != nil {
		_ = f.Close()
		return nil, keyError(err)
	}
	return f, nil
}

// keyError tells a file that cannot be decrypted from other problems.
func keyError(err error) error {
	var e *sqlite.Error
	if errors.As(err, &e) && e.Code()&0xff == sqlite3.SQLITE_NOTADB {
		return ErrKey
	}
	return err
}

// CreateUser makes a new file for userID; one that exists is an error.
func CreateUser(path, userID string, key []byte) (*User, error) {
	f, err := openFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, key)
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
func OpenUser(path, userID string, key []byte) (*User, error) {
	f, err := openFile(path, os.O_RDWR, key)
	if err != nil {
		return nil, err
	}
	err = f.write(context.Background(), func(tx *sql.Tx) error {
		v, err := version(tx)
		if err != nil {
			return err
		}
		if v == 1 { // together with the checks below, or not at all
			if err := create(tx, userV2, 2); err != nil {
				return fmt.Errorf("upgrade to version 2: %w", err)
			}
			v = 2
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
		return nil, fmt.Errorf("open user database: %w", keyError(err))
	}
	return &User{file: f}, nil
}

// FastForTests, set in a TestMain, does not wait for the disk after each write.
// A power cut could then damage a file, so nothing but tests may set it.
var FastForTests bool

// openFile opens a file, encrypted when there is a key. The key is of this file
// alone: under a shared one, equal blocks of two files could be told.
func openFile(path string, flags int, key []byte) (*file, error) {
	if flags&os.O_CREATE != 0 {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
	}
	// SQLite gives its journals the mode of the main file.
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	// mode=rw: SQLite must not make the file again if it was deleted by now.
	dsn := "file:" + (&url.URL{Path: filepath.ToSlash(path)}).EscapedPath() +
		"?mode=rw&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_txlock=immediate"
	if FastForTests {
		dsn += "&_pragma=synchronous(0)"
	}
	var crypt io.Closer
	if key == nil {
		dsn += "&_pragma=journal_mode(WAL)"
	} else { // which has no write-ahead log
		var name string
		if name, crypt, err = xts.Register("", key); err != nil {
			return nil, err
		}
		dsn += "&vfs=" + name
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	return &file{path: path, db: db, crypt: crypt}, nil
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
func (s *file) Close() error {
	err := s.db.Close()
	if s.crypt != nil {
		err = errors.Join(err, s.crypt.Close())
	}
	return err
}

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

// SwapSetting replaces a setting if it still is what was read, "" for not there.
// It says whether it was.
func (s *file) SwapSetting(ctx context.Context, key, was, value string) (bool, error) {
	n, err := s.exec(ctx, setSetting+" WHERE settings.value = ?", key, value, was)
	return n > 0, err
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
