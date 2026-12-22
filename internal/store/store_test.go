package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenShared_OpenTwiceMigratesOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub dir", "t.db")
	for range 2 {
		s, err := OpenShared(path)
		must(t, err)
		var v int
		if err := s.db.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != 2 {
			t.Fatalf("user_version %d, %v", v, err)
		}
		var mode string
		if err := s.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
			t.Fatalf("journal_mode %q, %v", mode, err)
		}
		must(t, s.Close())
	}
}

func TestOpenShared_RefusesOldSchema(t *testing.T) {
	for v, want := range map[string]error{"1": ErrOldSchema, "99": nil} {
		path := filepath.Join(t.TempDir(), "t.db")
		s, err := OpenShared(path)
		must(t, err)
		_, err = s.db.Exec("PRAGMA user_version = " + v)
		must(t, err)
		must(t, s.Close())
		s, err = OpenShared(path)
		if err == nil {
			_ = s.Close()
			t.Fatalf("version %s was opened", v)
		}
		if want != nil && !errors.Is(err, want) {
			t.Errorf("version %s: %v", v, err)
		}
	}
}

func TestOpenUser_WrongOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "u.db")
	u, err := CreateUser(path, owner)
	must(t, err)
	must(t, u.Close())
	if u, err := OpenUser(path, "ffffffffffffffffffffffffffffffff"); err == nil {
		_ = u.Close()
		t.Error("opened as somebody else")
	}
	u, err = OpenUser(path, owner)
	must(t, err)
	must(t, u.Close())
	if u, err := CreateUser(path, owner); err == nil {
		_ = u.Close()
		t.Error("created over an existing file")
	}
	// A shared database is no user's file.
	path = filepath.Join(t.TempDir(), "s.db")
	s, err := OpenShared(path)
	must(t, err)
	must(t, s.Close())
	if u, err := OpenUser(path, owner); err == nil {
		_ = u.Close()
		t.Error("opened the shared database as a user's")
	}
}

func TestOpenUser_Missing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "u.db")
	for range 2 { // the first try must not create it
		if u, err := OpenUser(path, owner); err == nil {
			_ = u.Close()
			t.Fatal("opened a file that does not exist")
		}
	}
}

func TestLimit(t *testing.T) {
	s := newUser(t)
	addChar(t, s, 7, "Zed") // token {1, 2}
	writes := map[string]func() error{
		"upsert": func() error {
			return s.UpsertCharacter(ctx, Character{ID: 8, TokenStatus: TokenOK, RefreshTokenEnc: []byte{1}})
		},
		"delete":      func() error { return s.DeleteCharacter(ctx, 7) },
		"status":      func() error { return s.ChangeTokenStatus(ctx, 7, []byte{1, 2}, TokenOK, TokenRevoked) },
		"revoked":     func() error { _, err := s.MarkRevoked(ctx, 7, []byte{1, 2}); return err },
		"label":       func() error { return s.SetAccountLabel(ctx, 7, "x") },
		"affiliation": func() error { return s.SetAffiliation(ctx, 7, 1, 2, "x", "y") },
		"skills":      func() error { return s.ReplaceSkills(ctx, 7, SkillSet{TotalSP: 1}) },
		"attributes":  func() error { return s.SetAttributes(ctx, 7, Attributes{}) },
		"queue":       func() error { return s.ReplaceQueue(ctx, 7, nil, time.Now()) },
		"sync state":  func() error { return s.PutSyncState(ctx, SyncState{CharacterID: 7, Endpoint: "skills"}) },
		"setting":     func() error { return s.SetSetting(ctx, "k", "v") },
	}
	for _, l := range []WriteLimit{WriteTokens, WriteNothing} {
		s.Limit(l)
		for name, write := range writes {
			if err := write(); !errors.Is(err, ErrStopped) {
				t.Errorf("limit %d, %s: %v", l, name, err)
			}
		}
	}
	if _, err := s.ReplaceRefreshToken(ctx, 7, []byte{1, 2}, []byte{3}); !errors.Is(err, ErrStopped) {
		t.Errorf("token while nothing may be written: %v", err)
	}
	s.Limit(WriteTokens)
	if ok, err := s.ReplaceRefreshToken(ctx, 7, []byte{1, 2}, []byte{3}); !ok || err != nil {
		t.Errorf("token: %v %v", ok, err)
	}
	c, err := s.GetCharacter(ctx, 7) // reading still works
	if err != nil || c.TokenStatus != TokenOK || c.AccountLabel != "" {
		t.Errorf("%+v %v", c, err)
	}
	s.Limit(WriteAll)
	must(t, s.SetAccountLabel(ctx, 7, "x"))
}

func TestHide(t *testing.T) {
	s := newUser(t)
	addChar(t, s, 7, "Zed")
	addChar(t, s, 8, "Abe")
	s.Hide([]int64{7})
	if _, err := s.GetCharacter(ctx, 7); !errors.Is(err, ErrNotFound) {
		t.Errorf("get: %v", err)
	}
	if l, err := s.ListCharacters(ctx); err != nil || len(l) != 1 || l[0].ID != 8 {
		t.Errorf("list: %+v %v", l, err)
	}
	addChar(t, s, 7, "Zed") // signed in again
	if _, err := s.GetCharacter(ctx, 7); err != nil {
		t.Errorf("after signing in again: %v", err)
	}
}
