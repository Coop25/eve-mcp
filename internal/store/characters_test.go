package store

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

var ctx = context.Background()

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func addChar(t *testing.T, s *Store, id int64, name string) {
	t.Helper()
	err := s.UpsertCharacter(ctx, Character{ID: id, Name: name, Scopes: []string{"a", "b"}, TokenStatus: TokenOK,
		RefreshTokenEnc: []byte{1, 2}, AddedAt: time.Unix(1000, 0).UTC()})
	if err != nil {
		t.Fatal(err)
	}
}

func TestStore_OpenTwiceMigratesOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub dir", "t.db")
	for range 2 {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var v int
		if err := s.db.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != 1 {
			t.Fatalf("user_version %d, %v", v, err)
		}
		var mode string
		if err := s.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
			t.Fatalf("journal_mode %q, %v", mode, err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStore_RefusesNewerSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if s, err := Open(path); err == nil {
		_ = s.Close()
		t.Fatal("opened a database from a newer version")
	}
}

func TestUpsertCharacter_InsertAndGet(t *testing.T) {
	s := newStore(t)
	addChar(t, s, 7, "Zed")
	addChar(t, s, 8, "abe")
	if err := s.SetAffiliation(ctx, 7, 10, 20, "Corp", "Alli"); err != nil {
		t.Fatal(err)
	}
	c, err := s.GetCharacter(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "Zed" || !slices.Equal(c.Scopes, []string{"a", "b"}) || c.TokenStatus != TokenOK ||
		!slices.Equal(c.RefreshTokenEnc, []byte{1, 2}) || !c.AddedAt.Equal(time.Unix(1000, 0)) ||
		c.CorporationID != 10 || c.AllianceID != 20 || c.CorporationName != "Corp" || c.AllianceName != "Alli" {
		t.Errorf("got %+v", c)
	}
	if _, err := s.GetCharacter(ctx, 99); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing character: %v", err)
	}
	l, err := s.ListCharacters(ctx)
	if err != nil || len(l) != 2 || l[0].Name != "abe" || l[1].Name != "Zed" {
		t.Errorf("list %+v, %v", l, err)
	}
	if err := s.SetAccountLabel(ctx, 99, "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("label on missing character: %v", err)
	}
}

func TestUpsertCharacter_ReauthKeepsLabelAndClearsRevoked(t *testing.T) {
	s := newStore(t)
	addChar(t, s, 7, "Zed")
	must(t, s.SetAccountLabel(ctx, 7, "Main"))
	must(t, s.SetAffiliation(ctx, 7, 10, 0, "Corp", ""))
	must(t, s.ChangeTokenStatus(ctx, 7, []byte{1, 2}, TokenOK, TokenRevoked))
	_, err := s.db.Exec("INSERT INTO sync_state (character_id, endpoint) VALUES (7, 'skills')")
	must(t, err)
	must(t, s.UpsertCharacter(ctx, Character{ID: 7, Name: "Zed II", Scopes: []string{"c"}, TokenStatus: TokenOK, RefreshTokenEnc: []byte{9}, AddedAt: time.Unix(5000, 0)}))
	c, err := s.GetCharacter(ctx, 7)
	must(t, err)
	if c.AccountLabel != "Main" || c.TokenStatus != TokenOK || c.Name != "Zed II" || !slices.Equal(c.Scopes, []string{"c"}) ||
		!slices.Equal(c.RefreshTokenEnc, []byte{9}) || c.CorporationName != "Corp" || !c.AddedAt.Equal(time.Unix(1000, 0)) {
		t.Errorf("got %+v", c)
	}
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM sync_state").Scan(&n); err != nil || n != 1 {
		t.Errorf("synced data lost on re-auth: %d %v", n, err)
	}
}

func TestDeleteCharacter_Cascades(t *testing.T) {
	s := newStore(t)
	addChar(t, s, 7, "Zed")
	tables := []string{"skills", "character_skill_totals", "attributes", "skill_queue", "sync_state"}
	for _, q := range []string{
		"INSERT INTO skills (character_id, skill_id, trained_level, active_level, sp) VALUES (7, 1, 1, 1, 1)",
		"INSERT INTO character_skill_totals (character_id, total_sp, unallocated_sp, updated_at) VALUES (7, 1, 1, 1)",
		"INSERT INTO attributes (character_id, charisma, intelligence, memory, perception, willpower, updated_at) VALUES (7,1,1,1,1,1,1)",
		"INSERT INTO skill_queue (character_id, position, skill_id, finished_level) VALUES (7, 0, 1, 1)",
		"INSERT INTO sync_state (character_id, endpoint) VALUES (7, 'skills')",
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	must(t, s.DeleteCharacter(ctx, 7))
	for _, tbl := range tables {
		var n int
		if err := s.db.QueryRow("SELECT count(*) FROM " + tbl).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: %d rows left, %v", tbl, n, err)
		}
	}
	if err := s.DeleteCharacter(ctx, 7); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
}

func TestReplaceRefreshToken_OnlyWhenUnchanged(t *testing.T) {
	s := newStore(t)
	addChar(t, s, 7, "Zed") // token {1, 2}
	if ok, err := s.ReplaceRefreshToken(ctx, 7, []byte{1, 2}, []byte{3}); err != nil || !ok {
		t.Fatalf("matching: %v %v", ok, err)
	}
	if ok, err := s.ReplaceRefreshToken(ctx, 7, []byte{1, 2}, []byte{4}); err != nil || ok {
		t.Fatalf("stale: %v %v", ok, err)
	}
	if ok, err := s.MarkRevoked(ctx, 7, []byte{1, 2}); err != nil || ok {
		t.Fatalf("stale revoke: %v %v", ok, err)
	}
	c, _ := s.GetCharacter(ctx, 7)
	if !slices.Equal(c.RefreshTokenEnc, []byte{3}) || c.TokenStatus != TokenOK {
		t.Fatalf("got %+v", c)
	}
	if ok, err := s.MarkRevoked(ctx, 7, []byte{3}); err != nil || !ok {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	if c, _ := s.GetCharacter(ctx, 7); c.TokenStatus != TokenRevoked {
		t.Fatalf("status %q", c.TokenStatus)
	}
}

func TestSettings_RoundTrip(t *testing.T) {
	s := newStore(t)
	if _, ok, err := s.GetSetting(ctx, "k"); ok || err != nil {
		t.Fatalf("missing key: %v %v", ok, err)
	}
	must(t, s.SetSetting(ctx, "k", "1"))
	must(t, s.SetSetting(ctx, "k", "2"))
	if v, ok, err := s.GetSetting(ctx, "k"); v != "2" || !ok || err != nil {
		t.Fatalf("got %q %v %v", v, ok, err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
