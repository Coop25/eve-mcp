package store

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
)

// ErrDamaged means SQLite finds a file inconsistent.
var ErrDamaged = errors.New("the file is damaged")

// Copy writes the shared file to w as it is on the disk, encrypted, and returns
// the users in that copy. See copyTo.
func (s *Shared) Copy(ctx context.Context, w io.Writer) (users []UserRow, err error) {
	err = s.copyTo(ctx, w, func(tx *sql.Tx) error {
		users, err = listUsers(ctx, tx)
		return err
	})
	return users, err
}

// Copy writes the user's file to w as it is on the disk, encrypted. See copyTo.
func (u *User) Copy(ctx context.Context, w io.Writer) error {
	return u.copyTo(ctx, w, func(tx *sql.Tx) error {
		_, err := version(tx)
		return err
	})
}

// copyTo copies the file while a read transaction keeps every writer, in any
// process, from changing it. The transaction begins with read, since only
// reading takes the lock, and first undoes what a writer that died left behind.
//
// It is for a program that uses the file for nothing else: on Linux, closing a
// file drops all the locks the process has on it. So it is opened before the
// lock is taken and closed after it is given up.
func (s *file) copyTo(ctx context.Context, w io.Writer, read func(*sql.Tx) error) error {
	f, err := os.Open(s.path)
	if err != nil {
		return err
	}
	defer f.Close()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := read(tx); err != nil {
		return err
	}
	if _, err := io.Copy(w, f); err != nil {
		return err
	}
	return tx.Commit() // fails if the lock was lost because ctx ended
}

// Check reads the whole file and returns ErrDamaged if it is not sound.
func (s *file) Check(ctx context.Context) error {
	var result string
	err := s.db.QueryRowContext(ctx, "PRAGMA integrity_check(1)").Scan(&result)
	if err != nil {
		return err
	}
	if result != "ok" {
		return ErrDamaged
	}
	return nil
}
