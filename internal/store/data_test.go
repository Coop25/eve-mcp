package store

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

//go:embed testdata/user_v1.sql
var userV1 string

// A file of the first release keeps what is in it and gets what is new.
func TestOpenUser_UpgradesVersion1(t *testing.T) {
	path, key := filepath.Join(t.TempDir(), "u.db"), newKey()
	f, err := openFile(path, os.O_RDWR|os.O_CREATE, key)
	if err != nil {
		t.Fatal(err)
	}
	err = f.write(ctx, func(tx *sql.Tx) error {
		if err := create(tx, userV1, 1); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO owner (id, user_id) VALUES (1, 'u1');
			INSERT INTO characters (id, name, scopes, token_status, refresh_token, added_at) VALUES (7, 'Zed', 'a b', 'ok', x'01', 5)`)
		return err
	})
	if err != nil || f.Close() != nil {
		t.Fatal(err)
	}
	if _, err := OpenUser(path, "u2", key); err == nil {
		t.Fatal("opened for somebody else")
	}
	for range 2 {
		u, err := OpenUser(path, "u1", key)
		if err != nil {
			t.Fatal(err)
		}
		c, err := u.GetCharacter(ctx, 7)
		if err != nil || c.Name != "Zed" || len(c.Scopes) != 2 || len(c.Options) != 0 {
			t.Errorf("%+v %v", c, err)
		}
		if err := u.PutDocument(ctx, 7, "", "assets", []int{1}, t0); err != nil {
			t.Error(err)
		}
		// The same tables as in a new file.
		if got, want := schemaOf(t, u), schemaOf(t, newUser(t)); got != want {
			t.Errorf("upgraded:\n%s\nnew:\n%s", got, want)
		}
		_ = u.Close()
	}
}

func schemaOf(t *testing.T, u *User) (s string) {
	t.Helper()
	err := u.db.QueryRow(`SELECT group_concat(m.name || '.' || coalesce(c.name, '') || ' ' || coalesce(c.type, '') || ' ' || coalesce(c."notnull", ''), char(10))
		FROM (SELECT * FROM sqlite_master ORDER BY name) m LEFT JOIN pragma_table_info(m.name) c`).Scan(&s)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func addWith(t *testing.T, u *User, id int64, options ...string) {
	t.Helper()
	if err := u.UpsertCharacter(ctx, Character{ID: id, Name: "Zed", TokenStatus: TokenOK, RefreshTokenEnc: []byte{1}}); err != nil {
		t.Fatal(err)
	}
	if err := u.SetOptions(ctx, id, options, Synced{}); err != nil {
		t.Fatal(err)
	}
}

func rec(id int64, at time.Time, body string) Record {
	return Record{ID: id, At: at, Body: json.RawMessage(body)}
}

func TestRecords(t *testing.T) {
	u := newUser(t)
	addWith(t, u, 7)
	n, err := u.PutRecords(ctx, 7, "", "journal", []Record{rec(1, t0, `{"a":1}`), rec(2, t0.Add(time.Hour), `{"a":2}`)})
	if err != nil || n != 2 {
		t.Fatal(n, err)
	}
	n, err = u.PutRecords(ctx, 7, "", "journal", []Record{rec(2, t0.Add(time.Hour), `{"a":5}`), rec(3, t0.Add(2*time.Hour), `{"a":3}`)})
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	l, err := u.Records(ctx, 7, "journal", t0.Add(time.Minute), 0)
	if err != nil || len(l) != 2 || l[0].ID != 3 || string(l[1].Body) != `{"a":5}` {
		t.Errorf("%v %v", l, err)
	}
	if l, _ := u.Records(ctx, 7, "journal", time.Time{}, 1); len(l) != 1 {
		t.Errorf("limit: %v", l)
	}
	if r, err := u.Record(ctx, 7, "journal", 1); err != nil || !r.At.Equal(t0) {
		t.Errorf("%v %v", r, err)
	}
	if err := u.DeleteCharacter(ctx, 7); err != nil {
		t.Fatal(err)
	}
	if l, _ := u.Records(ctx, 7, "journal", time.Time{}, 0); len(l) != 0 {
		t.Error("records outlive their character")
	}
}

// Turning an option off deletes its data, and a fetch under way cannot bring it back.
func TestSetOptions_DeletesData(t *testing.T) {
	u := newUser(t)
	addWith(t, u, 7, "social", "location")
	put := func() error {
		_, err := u.PutRecords(ctx, 7, "social", "mail", []Record{rec(1, t0, `{}`)})
		return errors.Join(err, u.PutDocument(ctx, 7, "social", "contacts", 1, t0))
	}
	if err := errors.Join(put(), u.PutDocument(ctx, 7, "", "assets", 2, t0), u.PutSyncState(ctx, SyncState{CharacterID: 7, Endpoint: "contacts"})); err != nil {
		t.Fatal(err)
	}
	if err := u.SetOptions(ctx, 7, []string{"location"}, Synced{Endpoints: []string{"contacts"}, Kinds: []string{"mail"}}); err != nil {
		t.Fatal(err)
	}
	var v int
	if _, err := u.Document(ctx, 7, "contacts", &v); !errors.Is(err, ErrNotFound) {
		t.Errorf("contacts: %v", err)
	}
	if l, _ := u.Records(ctx, 7, "mail", time.Time{}, 0); len(l) != 0 {
		t.Error("mail is still there")
	}
	if _, ok, _ := u.GetSyncState(ctx, 7, "contacts"); ok {
		t.Error("sync state is still there")
	}
	if _, err := u.Document(ctx, 7, "assets", &v); err != nil || v != 2 {
		t.Errorf("assets: %v", err)
	}
	if err := put(); !errors.Is(err, ErrOptionOff) {
		t.Errorf("stored for an option that is off: %v", err)
	}
	if err := u.UpsertCharacter(ctx, Character{ID: 7, Name: "Zed", TokenStatus: TokenOK, RefreshTokenEnc: []byte{2}}); err != nil {
		t.Fatal(err)
	}
	if c, _ := u.GetCharacter(ctx, 7); len(c.Options) != 1 {
		t.Errorf("options after authorizing again: %v", c.Options)
	}
}

// Nobody can tell whom a name was for, so they all go.
func TestNames_GoWithOptionsAndCharacters(t *testing.T) {
	s := newUser(t)
	for what, do := range map[string]func() error{
		"options":   func() error { return s.SetOptions(ctx, 7, nil, Synced{}) },
		"character": func() error { return s.DeleteCharacter(ctx, 7) },
	} {
		must(t, s.UpsertCharacter(ctx, Character{ID: 7, Name: "Zed", TokenStatus: TokenOK, RefreshTokenEnc: []byte("x")}))
		must(t, s.PutNames(ctx, []Name{{ID: 5, Name: "Pen Pal"}}))
		must(t, do())
		if n, err := s.Names(ctx, []int64{5}); err != nil || len(n) != 0 {
			t.Errorf("%s: %v %v", what, n, err)
		}
	}
}

func TestNames(t *testing.T) {
	u := newUser(t)
	if err := u.PutNames(context.Background(), []Name{{ID: 1, Name: "A", Category: "station", UpdatedAt: t0}, {ID: 2, UpdatedAt: t0}}); err != nil {
		t.Fatal(err)
	}
	m, err := u.Names(ctx, []int64{1, 2, 3})
	if err != nil || len(m) != 2 || m[1].Name != "A" || !m[2].UpdatedAt.Equal(t0) {
		t.Errorf("%v %v", m, err)
	}
}
