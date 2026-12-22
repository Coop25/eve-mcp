package store

import (
	"bytes"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestCopy_IsTheFile(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenShared(filepath.Join(dir, "s.db"), testKey)
	must(t, err)
	defer s.Close()
	must(t, s.AddUser(ctx, UserRow{ID: owner, Name: "Annabel", DiscordID: "100200300"}))
	u, err := CreateUser(filepath.Join(dir, "u.db"), owner, testKey)
	must(t, err)
	defer u.Close()
	var shared, user bytes.Buffer
	users, err := s.Copy(ctx, &shared)
	must(t, err)
	if len(users) != 1 || users[0].ID != owner {
		t.Errorf("users: %+v", users)
	}
	must(t, u.Copy(ctx, &user))
	for name, got := range map[string][]byte{"s.db": shared.Bytes(), "u.db": user.Bytes()} {
		if want, err := os.ReadFile(filepath.Join(dir, name)); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: %d bytes, want %d, %v", name, len(got), len(want), err)
		}
	}
	// Nothing stays locked, also after a failure.
	if err := u.Copy(ctx, failing{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("failed writer: %v", err)
	}
	must(t, u.SetSetting(ctx, "a", "b"))
}

type failing struct{}

func (failing) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestCheck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "u.db")
	u, err := CreateUser(path, owner, testKey)
	must(t, err)
	must(t, u.write(ctx, func(tx *sql.Tx) error {
		for range 500 {
			if _, err := tx.Exec("INSERT INTO settings (key, value) VALUES (hex(randomblob(16)), hex(randomblob(16)))"); err != nil {
				return err
			}
		}
		return nil
	}))
	must(t, u.Check(ctx))
	must(t, u.Close())
	b, err := os.ReadFile(path)
	must(t, err)
	clear(b[len(b)-8192:])
	must(t, os.WriteFile(path, b, 0o600))
	u, err = OpenUser(path, owner, testKey)
	must(t, err)
	defer u.Close()
	if err := u.Check(ctx); !errors.Is(err, ErrDamaged) {
		t.Errorf("a damaged file: %v", err)
	}
}

// Another program may delete the file at any moment. Opening must not make an
// empty one in its place.
func TestOpen_FileGoneMeanwhile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "u.db")
	f, err := openFile(path, os.O_RDWR|os.O_CREATE, testKey)
	must(t, err)
	defer f.Close()
	must(t, os.Remove(path))
	if err := f.db.Ping(); err == nil {
		t.Error("opened")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("made again: %v", err)
	}
}
