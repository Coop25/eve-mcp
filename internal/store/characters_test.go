package store

import (
	"context"
	"crypto/rand"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

var ctx = context.Background()

var testKey = newKey()

func newKey() []byte {
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	return k
}

const owner = "0123456789abcdef0123456789abcdef"

func newUser(t *testing.T) *User {
	t.Helper()
	s, err := CreateUser(filepath.Join(t.TempDir(), "users", owner+".db"), owner, testKey)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func newShared(t *testing.T) *Shared {
	t.Helper()
	s, err := OpenShared(filepath.Join(t.TempDir(), "t.db"), testKey)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func newRef(t *testing.T) *Ref {
	t.Helper()
	s, err := OpenRef(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func addChar(t *testing.T, s *User, id int64, name string) {
	t.Helper()
	err := s.UpsertCharacter(ctx, Character{ID: id, Name: name, Scopes: []string{"a", "b"}, TokenStatus: TokenOK,
		RefreshTokenEnc: []byte{1, 2}, AddedAt: time.Unix(1000, 0).UTC()})
	if err != nil {
		t.Fatal(err)
	}
}

func TestUpsertCharacter_InsertAndGet(t *testing.T) {
	s := newUser(t)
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
	s := newUser(t)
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
	s := newUser(t)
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
	s := newUser(t)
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
	s := newUser(t)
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

// Whoever has just authorized a character again must not wait for the end of a
// pause that was only for the old permission.
func TestUpsertCharacter_ReauthEndsTheWait(t *testing.T) {
	s := newUser(t)
	addChar(t, s, 7, "Zed")
	addChar(t, s, 8, "Abe")
	later, ok := time.Unix(9000, 0), time.Unix(500, 0)
	failed := func(id int64) SyncState {
		return SyncState{CharacterID: id, Endpoint: "skills", ETag: "e", ExpiresAt: later, LastOK: ok, LastError: "esi: HTTP 403", Failures: 8}
	}
	good := SyncState{CharacterID: 7, Endpoint: "attributes", ETag: "a", ExpiresAt: later, LastOK: ok}
	for _, st := range []SyncState{failed(7), failed(8), good} {
		must(t, s.PutSyncState(ctx, st))
	}
	must(t, s.UpsertCharacter(ctx, Character{ID: 7, Name: "Zed", TokenStatus: TokenOK, RefreshTokenEnc: []byte{3}, AddedAt: time.Unix(2000, 0)}))
	due := failed(7)
	due.ExpiresAt, due.LastError, due.Failures = time.Unix(2000, 0), "", 0
	for _, want := range []SyncState{due, good, failed(8)} { // EVE's own expiry stays
		got, _, err := s.GetSyncState(ctx, want.CharacterID, want.Endpoint)
		if err != nil || !got.ExpiresAt.Equal(want.ExpiresAt) || !got.LastOK.Equal(want.LastOK) || got.LastError != want.LastError || got.Failures != want.Failures || got.ETag != want.ETag {
			t.Errorf("%d %s: %+v, want %+v, %v", want.CharacterID, want.Endpoint, got, want, err)
		}
	}
}

func TestSetAffiliation_OtherCorporationTakesDataAlong(t *testing.T) {
	s := newUser(t)
	addWith(t, s, 7, "corporation")
	gone := Synced{Endpoints: []string{"corp_x"}, Kinds: []string{"corp_y"}}
	has := func() bool {
		_, err := s.Document(ctx, 7, "corp_x", new(int))
		l, err2 := s.Records(ctx, 7, "corp_y", time.Time{}, 0)
		_, ok, err3 := s.GetSyncState(ctx, 7, "corp_x")
		must(t, errors.Join(err2, err3))
		if (err == nil) != (len(l) == 1) || (err == nil) != ok {
			t.Fatalf("only a part is there: %v %v %v", err, l, ok)
		}
		return err == nil
	}
	put := func(corp int64) error {
		_, err := s.PutRecords(ctx, 7, "corporation", "corp_y", []Record{{ID: 1, Body: []byte("1")}}, corp)
		return errors.Join(err, s.PutDocument(ctx, 7, "corporation", "corp_x", 1, t0, corp), s.PutSyncStateOf(ctx, SyncState{CharacterID: 7, Endpoint: "corp_x"}, "corporation", corp))
	}
	must(t, s.SetAffiliation(ctx, 7, 10, 0, "A", "", gone))
	must(t, put(10))
	must(t, s.SetAffiliation(ctx, 7, 10, 5, "A", "Alliance", gone))
	if !has() {
		t.Error("gone though the corporation is the same")
	}
	must(t, s.SetAffiliation(ctx, 7, 11, 0, "B", "", gone))
	if has() {
		t.Error("another corporation has the data")
	}
	if err := put(10); !errors.Is(err, ErrOtherCorporation) || has() {
		t.Errorf("stored for the corporation it left: %v", err)
	}
	if err := s.SetAffiliation(ctx, 8, 10, 0, "A", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown character: %v", err)
	}
}
