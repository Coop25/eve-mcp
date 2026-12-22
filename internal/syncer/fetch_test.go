package syncer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
)

// api answers the fixture's worker with h instead of its own answers.
func (f *fixture) api(h http.HandlerFunc) {
	srv := httptest.NewServer(h)
	f.t.Cleanup(srv.Close)
	f.w.esi = esi.NewClient(srv.URL, "ua", nil)
	f.w.esi.Now = f.clock
}

func (f *fixture) options(options ...string) store.Character {
	f.t.Helper()
	c, err := f.st.GetCharacter(ctx, 7)
	if err == nil {
		err = SetOptions(ctx, f.sp, c, options)
	}
	if err == nil {
		c, err = f.st.GetCharacter(ctx, 7)
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

type entry struct {
	ID int64     `json:"id"`
	At time.Time `json:"at"`
}

func TestHistory_AllPagesAreKept(t *testing.T) {
	f := setup(t)
	round := 0
	f.api(func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		if page == "" {
			page = "1"
			round++
		}
		w.Header().Set("X-Pages", "3")
		_, _ = fmt.Fprintf(w, `[{"id":%d%s,"at":"2026-12-22T0%s:00:00Z","secret_new_field":1}]`, round, page, page)
	})
	f.w.endpoints = []Endpoint{{Name: "journal", Scope: perms.Core[0], Kinds: []string{"journal"}, Every: time.Hour,
		Fetch: history("/characters/%d/wallet/journal", "journal", func(e entry) (int64, time.Time) { return e.ID, e.At })}}
	f.tick()
	f.advance(59 * time.Minute)
	f.tick() // not yet, though EVE's cache has expired
	if l, err := f.st.Records(ctx, 7, "journal", time.Time{}, 0); err != nil || len(l) != 3 || l[0].ID != 13 || strings.Contains(string(l[0].Body), "secret") {
		t.Fatalf("%+v %v", l, err)
	}
	f.advance(2 * time.Minute)
	f.tick()
	if l, _ := f.st.Records(ctx, 7, "journal", time.Time{}, 0); len(l) != 6 {
		t.Errorf("%d records after the second time", len(l))
	}
}

func TestPages_AFailedPageFailsAll(t *testing.T) {
	f := setup(t)
	f.api(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Pages", "3")
		if r.URL.Query().Get("page") == "2" {
			w.WriteHeader(500)
			return
		}
		_, _ = w.Write([]byte(`[{"id":1}]`))
	})
	f.w.endpoints = []Endpoint{{Name: "assets", Scope: perms.Core[0], Fetch: pagedDoc[entry]("/characters/%d/assets")}}
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "assets"); err == nil {
		t.Error("no error")
	}
	var v []entry
	if _, err := f.st.Document(ctx, 7, "assets", &v); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("half of it was stored: %v", err)
	}
}

func TestOptions_DecideWhatIsFetched(t *testing.T) {
	f := setup(t)
	asked := []string{}
	f.api(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		if strings.HasSuffix(r.URL.Path, "/roles") {
			_, _ = w.Write([]byte(`{"roles":["Accountant"]}`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	})
	corp := func(name string, roles ...string) Endpoint {
		return Endpoint{Name: name, Option: perms.Corporation, Scope: perms.Of(perms.Corporation)[0], Roles: roles, Fetch: doc[[]entry]("/corporations/%d/" + name)}
	}
	f.w.endpoints = []Endpoint{corporationEndpoints[0], corp("wallets", "Accountant", "Junior_Accountant"), corp("structures", "Station_Manager")}
	if err := f.st.UpsertCharacter(ctx, store.Character{ID: 7, Name: "Zed", Scopes: perms.Scopes(perms.Options), TokenStatus: store.TokenOK, RefreshTokenEnc: []byte{1}}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.SetAffiliation(ctx, 7, 98000001, 0, "Corp", ""); err != nil {
		t.Fatal(err)
	}
	f.tick()
	if len(asked) != 0 {
		t.Fatalf("asked for %v with the option off", asked)
	}
	f.options(perms.Corporation)
	f.tick()
	f.tick()
	if want := []string{"/characters/7/roles", "/corporations/98000001/wallets"}; !slices.Equal(asked, want) {
		t.Errorf("asked for %v, want %v", asked, want)
	}
}

func TestCall_NeedsOptionAndScope(t *testing.T) {
	f := setup(t)
	n := 0
	f.api(func(w http.ResponseWriter, r *http.Request) {
		n++
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Error("no token")
		}
		_, _ = w.Write([]byte(`{"id":5}`))
	})
	scope := perms.Of(perms.Location)[0]
	c := Call{Option: perms.Location, Scope: scope, Path: "/characters/7/location"}
	if _, err := f.w.Call(ctx, f.sp, 7, c); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("option off: %v", err)
	}
	f.options(perms.Location)
	if _, err := f.w.Call(ctx, f.sp, 7, c); !errors.Is(err, ErrNotAllowed) || n != 0 {
		t.Errorf("not granted: %v", err)
	}
	c = Call{Scope: perms.Core[0], Path: "/x", Out: new(entry)}
	if _, err := f.w.Call(ctx, f.sp, 7, c); err != nil || c.Out.(*entry).ID != 5 {
		t.Errorf("%v %v", c.Out, err)
	}
}

func TestNames_CachedAndStructures(t *testing.T) {
	f := setup(t)
	var asked []string
	f.api(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		switch r.URL.Path {
		case "/universe/names":
			_, _ = w.Write([]byte(`[{"id":5,"name":"Jita","category":"solar_system"}]`))
		case "/universe/structures/1000000000001":
			_, _ = w.Write([]byte(`{"name":"Keepstar","solar_system_id":30000142}`))
		default:
			w.WriteHeader(403)
		}
	})
	ids := []int64{5, 1000000000001, 1000000000002, 0, 5}
	for range 2 {
		got, err := f.w.Names(ctx, f.sp, 7, ids)
		if err != nil || len(got) != 3 || got[5].Category != "solar_system" || got[1000000000001].SystemID != 30000142 || got[1000000000002].Name != "" {
			t.Fatalf("%v %v", got, err)
		}
	}
	if len(asked) != 3 {
		t.Errorf("asked %v", asked)
	}
	f.advance(25 * time.Hour)
	_, _ = f.w.Names(context.Background(), f.sp, 7, ids)
	if len(asked) != 4 {
		t.Errorf("an unknown name is not tried again: %v", asked)
	}
}

// One character's refusal and one failure must not hide names from the others.
func TestNames_RefusedAndFailed(t *testing.T) {
	f := setup(t)
	if err := f.sp.AddCharacter(ctx, store.Character{ID: 8, Name: "Alt", Scopes: perms.Core, TokenStatus: store.TokenOK, RefreshTokenEnc: []byte{1}}); err != nil {
		t.Fatal(err)
	}
	f.token = func(_ context.Context, id int64) (string, error) { return fmt.Sprint("tok", id), nil }
	asked := 0
	f.api(func(w http.ResponseWriter, r *http.Request) {
		asked++
		switch {
		case r.URL.Path == "/universe/structures/1000000000001":
			w.WriteHeader(500)
		case r.Header.Get("Authorization") == "Bearer tok7":
			w.WriteHeader(403)
		default:
			_, _ = w.Write([]byte(`{"name":"Keepstar","solar_system_id":30000142}`))
		}
	})
	ids := []int64{1000000000001, 1000000000002}
	if got, err := f.w.Names(ctx, f.sp, 7, ids[1:]); err != nil || got[ids[1]].Name != "" {
		t.Errorf("%v %v", got, err)
	}
	if _, _ = f.w.Names(ctx, f.sp, 7, ids[1:]); asked != 1 {
		t.Errorf("asked %d times for what was refused", asked)
	}
	if got, err := f.w.Names(ctx, f.sp, 8, ids); err == nil || got[ids[1]].Name != "Keepstar" {
		t.Errorf("%v %v", got, err)
	}
	if got, err := f.w.Names(ctx, f.sp, 7, ids[1:]); err != nil || got[ids[1]].Name != "Keepstar" {
		t.Errorf("not kept: %v %v", got, err)
	}
	// It stops when all fail.
	asked = 0
	f.api(func(w http.ResponseWriter, _ *http.Request) { asked++; w.WriteHeader(500) })
	_, err := f.w.Names(ctx, f.sp, 8, []int64{1000000000011, 1000000000012, 1000000000013, 1000000000014, 1000000000015})
	if err == nil || asked > 2*maxFailedNames {
		t.Errorf("%v after %d requests", err, asked)
	}
}

// Leaving a corporation takes its data along.
func TestAffiliation_NewCorporationDropsTheOldOnesData(t *testing.T) {
	f := setup(t)
	f.w.endpoints = slices.Concat(basicEndpoints, []Endpoint{{Name: "wallets", Option: perms.Corporation, Kinds: []string{"corp_journal"}}})
	f.options(perms.Corporation)
	if err := errors.Join(f.st.SetAffiliation(ctx, 7, 98000009, 0, "Old", ""), f.st.PutDocument(ctx, 7, perms.Corporation, "wallets", 1, t0)); err != nil {
		t.Fatal(err)
	}
	if err := f.w.EnsureFresh(ctx, f.sp, 7, "affiliation"); err != nil {
		t.Fatal(err)
	}
	var v int
	if _, err := f.st.Document(ctx, 7, "wallets", &v); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("still there: %v", err)
	}
}

// A corporation's 403 is about a role, so it says nothing about permissions.
func TestWorker_MissingScopesClearsDespiteAMissingRole(t *testing.T) {
	f := setup(t)
	f.w.endpoints = slices.Concat(basicEndpoints, []Endpoint{{Name: "wallets", Option: perms.Corporation, Scope: perms.Core[0]}})
	f.status = 403
	_ = f.w.EnsureFresh(ctx, f.sp, 7, "skills")
	if err := f.st.PutSyncState(ctx, store.SyncState{CharacterID: 7, Endpoint: "wallets", LastError: refused, Failures: 1}); err != nil {
		t.Fatal(err)
	}
	f.status = 0
	f.advance(time.Minute)
	_ = f.w.EnsureFresh(ctx, f.sp, 7, "skills")
	if f.status7() != store.TokenOK {
		t.Errorf("status %q", f.status7())
	}
}
