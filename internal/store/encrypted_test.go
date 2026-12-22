package store

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// inFiles returns the files under dir that contain any of the texts.
func inFiles(t *testing.T, dir string, texts ...string) (found []string) {
	t.Helper()
	files := 0
	must(t, filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		for _, x := range texts {
			if bytes.Contains(b, []byte(x)) {
				found = append(found, filepath.Base(path)+": "+x)
			}
		}
		return nil
	}))
	if files == 0 {
		t.Fatal("no files")
	}
	return found
}

func TestFiles_NothingReadable(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenShared(filepath.Join(dir, "s.db"), newKey())
	must(t, err)
	defer s.Close()
	u, err := CreateUser(filepath.Join(dir, "u.db"), owner, newKey())
	must(t, err)
	defer u.Close()
	addChar(t, u, 90123456, "Zed Zebra")
	must(t, u.SetAccountLabel(ctx, 90123456, "Labelled"))
	must(t, s.AddUser(ctx, UserRow{ID: owner, Name: "Annabel", DiscordID: "100200300"}))
	must(t, s.AddAudit(ctx, AuditEntry{At: time.Unix(1, 0), UserID: owner, Tool: "can_fly_it", Outcome: "ok", Args: "Guardian"}))
	secrets := []string{"Zed Zebra", "Labelled", "Annabel", "100200300", "can_fly_it", "Guardian", owner, "CREATE TABLE", "SQLite format"}
	if f := inFiles(t, dir, secrets...); len(f) > 0 {
		t.Errorf("readable: %v", f)
	}
	// The journal holds the old pages while a transaction is open.
	must(t, u.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("PRAGMA cache_spill = 1; PRAGMA cache_size = 1"); err != nil {
			return err
		}
		for i := range 2000 {
			if _, err := tx.Exec("INSERT INTO settings (key, value) VALUES (?, 'Labelled')", strconv.Itoa(i)); err != nil {
				return err
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "u.db-journal")); err != nil {
			t.Error("no journal to look at")
		}
		if f := inFiles(t, dir, secrets...); len(f) > 0 {
			t.Errorf("readable during a write: %v", f)
		}
		return nil
	}))
}

func TestOpen_WrongKey(t *testing.T) {
	dir := t.TempDir()
	shared, user, plain := filepath.Join(dir, "s.db"), filepath.Join(dir, "u.db"), filepath.Join(dir, "p.db")
	s, err := OpenShared(shared, testKey)
	must(t, err)
	must(t, s.Close())
	u, err := CreateUser(user, owner, testKey)
	must(t, err)
	must(t, u.Close())
	r, err := OpenRef(plain)
	must(t, err)
	must(t, r.Close())
	before, err := os.ReadFile(shared)
	must(t, err)
	other := newKey()
	_, e1 := OpenShared(shared, other)
	_, e2 := OpenUser(user, owner, other)
	_, e3 := OpenShared(plain, testKey) // as from before files were encrypted
	for i, err := range []error{e1, e2, e3} {
		if !errors.Is(err, ErrKey) {
			t.Errorf("%d: %v", i, err)
		}
	}
	if after, err := os.ReadFile(shared); err != nil || !bytes.Equal(before, after) {
		t.Errorf("the file was changed: %v", err)
	}
	s, err = OpenShared(shared, testKey)
	must(t, err)
	must(t, s.Close())
}

// The commands open the file next to the running server.
func TestOpenShared_TwoAtOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	a, err := OpenShared(path, testKey)
	must(t, err)
	defer a.Close()
	b, err := OpenShared(path, testKey)
	must(t, err)
	defer b.Close()
	done := make(chan error, 2)
	for _, s := range []*Shared{a, b} {
		go func() {
			for i := range 25 {
				if err := s.SetSetting(ctx, rand.Text(), strconv.Itoa(i)); err != nil {
					done <- err
					return
				}
				if _, err := s.CutOff(ctx); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
	}
	must(t, <-done)
	must(t, <-done)
	var n int
	if err := a.db.QueryRow("SELECT count(*) FROM settings").Scan(&n); err != nil || n != 50 {
		t.Errorf("%d rows, %v", n, err)
	}
}
