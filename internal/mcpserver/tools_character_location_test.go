package mcpserver

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite/vfs/xts"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/accounts/accountstest"
	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/secret"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

type anyToken struct{}

func (anyToken) AccessToken(context.Context, *accounts.Space, int64) (string, error) {
	return "tok", nil
}

// live is the location tools on a real worker, a real file and a fake EVE.
// Zed (1) and Kim (3) have the option on, Abe (2) does not.
type live struct {
	*caller
	users *accountstest.Fixture
	logs  bytes.Buffer

	mu     sync.Mutex
	asked  []string
	bodies map[string]string
	status int // of everything that is not in bodies
}

func newLive(t *testing.T) *live {
	l := &live{users: accountstest.New(t), status: 404, bodies: map[string]string{
		"/characters/1/location":             `{"solar_system_id":30000142,"structure_id":1030000000001}`,
		"/characters/1/ship":                 `{"ship_item_id":1040000000009,"ship_name":"Secret\u202e Ship","ship_type_id":11987}`,
		"/characters/1/online":               `{"online":true,"last_login":"2026-12-22T10:00:00Z","last_logout":"2026-12-21T10:00:00Z","logins":5}`,
		"/characters/3/location":             `{"solar_system_id":30002187,"station_id":60003760}`,
		"/characters/3/ship":                 `{"ship_item_id":1040000000010,"ship_name":"Two","ship_type_id":11987}`,
		"/characters/3/online":               `{"online":false}`,
		"/characters/2/location":             `{"solar_system_id":30000144}`,
		"/universe/structures/1030000000001": `{"name":"Hidden Keep","owner_id":98000001,"solar_system_id":30000142}`,
		"/universe/names":                    `[{"id":60003760,"name":"Moon 4","category":"station"},{"id":1,"name":"Zed","category":"character"},{"id":900,"name":"Mate","category":"character"}]`,
		"/universe/ids":                      `{"systems":[{"id":30002187,"name":"Amarr"}]}`,
		"/route/30000142/30002187":           `{"route":[30000142,30002187]}`,
		"/characters/1/fleet":                `{"fleet_boss_id":1,"fleet_id":1050000000001,"role":"fleet_commander","squad_id":-1,"wing_id":-1}`,
		"/fleets/1050000000001/members":      `[{"character_id":1,"join_time":"2026-12-22T11:00:00Z","role":"fleet_commander","role_name":"x","ship_type_id":11987,"solar_system_id":30000142,"squad_id":-1,"takes_fleet_warp":true,"wing_id":-1},{"character_id":900,"join_time":"2026-12-22T11:30:00Z","role":"squad_member","role_name":"x","ship_type_id":587,"solar_system_id":30000142,"station_id":60003760,"squad_id":22,"takes_fleet_warp":false,"wing_id":11}]`,
		"/fleets/1050000000001/wings":        `[{"id":11,"name":"Wing\u200b A","squads":[{"id":22,"name":"Squad B"}]}]`,
	}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.asked = append(l.asked, r.URL.Path)
		if body, ok := l.bodies[r.URL.Path]; ok {
			_, _ = w.Write([]byte(body))
			return
		}
		w.WriteHeader(l.status)
	}))
	t.Cleanup(srv.Close)
	sp := l.users.Of(l.users.A)
	ref, err := store.OpenRef(filepath.Join(t.TempDir(), "r.db"))
	must(t, err)
	t.Cleanup(func() { _ = ref.Close() })
	seedRef(t, ref)
	for id, name := range map[int64]string{1: "Zed", 2: "Abe", 3: "Kim"} {
		seedChar(t, sp.Store, id, name)
		must(t, sp.Store.UpsertCharacter(ctx, store.Character{ID: id, Name: name, Scopes: perms.Scopes(perms.Options), TokenStatus: store.TokenOK, RefreshTokenEnc: []byte("sealed"), AddedAt: t0}))
		if id != 2 {
			must(t, sp.Store.SetOptions(ctx, id, []string{perms.Location}, store.Synced{}))
		}
	}
	now := func() time.Time { return t0 }
	client := esi.NewClient(srv.URL, "ua", nil)
	client.Now = now
	w := syncer.New(l.users.Registry, client, anyToken{}, now, func(f string, a ...any) { fmt.Fprintf(&l.logs, f+"\n", a...) })
	d := &deps{st: sp.Store, ref: ref, esi: boundESI{w, sp, newLimits(), time.Now}, market: &fakeMarket{}, now: now, log: security.NewLogger(&l.logs, 0)}
	l.caller = &caller{t: t, st: sp.Store, ref: ref, cs: connect(t, buildServer(d.tools(), perms.Options))}
	return l
}

func (l *live) paths() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.asked)
}

// dump is every row of every table in the user's file.
func (l *live) dump() string {
	l.t.Helper()
	id := l.users.A.ID
	vfs, closer, err := xts.Register("", secret.Derive(l.users.Options.Key, "file user "+id))
	must(l.t, err)
	defer closer.Close()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(l.users.Options.Dir, "users", id+".db"))+"?mode=ro&vfs="+vfs)
	must(l.t, err)
	defer db.Close()
	query := func(q string) (out [][]any) {
		rows, err := db.Query(q)
		must(l.t, err)
		defer rows.Close()
		cols, err := rows.Columns()
		must(l.t, err)
		for rows.Next() {
			vals, to := make([]any, len(cols)), make([]any, len(cols))
			for i := range vals {
				to[i] = &vals[i]
			}
			must(l.t, rows.Scan(to...))
			for i, v := range vals {
				if b, ok := v.([]byte); ok {
					vals[i] = string(b)
				}
			}
			out = append(out, vals)
		}
		must(l.t, rows.Err())
		return out
	}
	var b strings.Builder
	for _, table := range query("SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name") {
		fmt.Fprintln(&b, table[0], query(fmt.Sprintf("SELECT * FROM %q", table[0])))
	}
	return b.String()
}

func TestWhereIsEveryone(t *testing.T) {
	l := newLive(t)
	out := l.ok("where_is_everyone", nil)
	got := list(out["characters"])
	if len(got) != 2 || got[0]["character"] != "Kim" || got[1]["character"] != "Zed" {
		t.Fatalf("%v", out)
	}
	if k := got[0]; k["system"] != "Amarr" || k["security"] != -0.3 || k["docked"] != "Moon 4" || k["online"] != false || k["last_login"] != nil {
		t.Errorf("Kim %v", k)
	}
	if z := got[1]; z["system"] != "Jita" || z["security"] != 0.9 || z["docked"] != "Hidden Keep" || z["ship"] != "Guardian" || z["ship_name"] != "Secret Ship" || z["online"] != true || z["last_login"] != "2026-12-22T10:00:00Z" {
		t.Errorf("Zed %v", z)
	}
	if n := notes(out); !strings.Contains(n, "Abe does not have this turned on (Location)") {
		t.Errorf("notes %s", n)
	}
}

func TestWhereIsEveryone_PartOfItFails(t *testing.T) {
	l := newLive(t)
	delete(l.bodies, "/characters/1/ship")
	delete(l.bodies, "/universe/structures/1030000000001")
	l.status = 403
	out := l.ok("where_is_everyone", map[string]any{"characters": "Zed"})
	z := list(out["characters"])[0]
	if z["system"] != "Jita" || z["ship"] != nil || z["docked"] != "a structure EVE does not name" || !strings.Contains(notes(out), "Zed has to be authorized again") {
		t.Errorf("%v", out)
	}
}

func TestWhereIsEveryone_NoReferenceData(t *testing.T) {
	l := newLive(t)
	must(t, l.ref.ReplaceRefData(ctx, "", nil, nil))
	l.bodies["/universe/names"] = `[{"id":60003760,"name":"Moon 4"},{"id":30000142,"name":"Jita"},{"id":30002187,"name":"Amarr"}]`
	k := list(l.ok("where_is_everyone", nil)["characters"])[0]
	if k["system"] != "Amarr" || k["security"] != nil || k["docked"] != "Moon 4" {
		t.Errorf("%v", k)
	}
}

func TestGetFleet_Boss(t *testing.T) {
	l := newLive(t)
	out := l.ok("get_fleet", nil)
	m := list(out["members"])
	if out["size"] != 2.0 || len(m) != 2 || len(list(out["mine"])) != 1 || list(out["mine"])[0]["boss"] != "Zed" {
		t.Fatalf("%v", out)
	}
	if m[0]["name"] != "Zed" || m[1]["name"] != "Mate" || m[1]["ship"] != "Rifter" || m[1]["system"] != "Jita" || m[1]["docked"] != "Moon 4" || m[1]["wing"] != "Wing A" || m[1]["squad"] != "Squad B" || m[0]["wing"] != nil {
		t.Errorf("%v", m)
	}
	if s := fmt.Sprint(out["systems"]); s != "[map[count:2 name:Jita]]" {
		t.Errorf("systems %s", s)
	}
	if n := notes(out); !strings.Contains(n, "Kim is in no fleet") || !strings.Contains(n, "Abe does not have") {
		t.Errorf("notes %s", n)
	}
}

func TestGetFleet_NotBoss(t *testing.T) {
	l := newLive(t)
	l.bodies["/characters/1/fleet"] = `{"fleet_boss_id":900,"fleet_id":1050000000001,"role":"squad_member","squad_id":22,"wing_id":11}`
	out := l.ok("get_fleet", map[string]any{"characters": "Zed"})
	if mine := list(out["mine"])[0]; mine["boss"] != "Mate" || mine["role"] != "squad_member" || out["members"] != nil || !strings.Contains(notes(out), "only to its boss") {
		t.Errorf("%v", out)
	}
	for _, p := range l.paths() {
		if strings.HasPrefix(p, "/fleets/") {
			t.Errorf("asked for %s", p)
		}
	}
}

// SEC-20: what the location tools learn is neither in the user's file nor in
// the log, whether EVE answers or fails, and a character without the option is
// never asked about.
func TestLocation_NeverStored(t *testing.T) {
	for name, change := range map[string]func(*live){
		"all is well": func(*live) {},
		"names fail": func(l *live) {
			l.status = 500
			for _, p := range []string{"/universe/structures/1030000000001", "/universe/names"} {
				delete(l.bodies, p)
			}
		},
		"everything fails": func(l *live) { l.status, l.bodies = 502, nil },
		"nonsense":         func(l *live) { l.bodies["/characters/1/location"] = `{"solar_system_id":"30000142"}` },
	} {
		l := newLive(t)
		change(l)
		before := l.dump()
		if !strings.Contains(before, "Kim") {
			t.Fatal("the dump shows nothing, so nothing would be tested")
		}
		for _, c := range []struct {
			tool string
			args map[string]any
		}{
			{"where_is_everyone", nil}, {"where_is_everyone", map[string]any{"characters": "Abe"}},
			{"get_fleet", nil}, {"get_fleet", map[string]any{"characters": "Abe"}},
			{"plan_route", map[string]any{"to": "Amarr", "character": "Zed"}}, {"plan_route", map[string]any{"to": "Amarr", "character": "Abe"}},
		} {
			if _, e := l.call(c.tool, c.args); strings.Contains(e, "unexpected") || strings.Contains(e, "validating") {
				t.Fatalf("%s was not run: %s", c.tool, e)
			}
		}
		if after := l.dump(); after != before {
			t.Errorf("%s: the user's file changed\nbefore %s\nafter  %s", name, before, after)
		}
		for _, secret := range []string{"30000142", "Jita", "1030000000001", "Hidden Keep", "Secret", "1050000000001", "Moon 4", "60003760", "Mate"} {
			if strings.Contains(l.logs.String(), secret) {
				t.Errorf("%s: %s is in the log: %s", name, secret, l.logs.String())
			}
		}
		zed := false
		for _, p := range l.paths() {
			zed = zed || strings.HasPrefix(p, "/characters/1/")
			if strings.HasPrefix(p, "/characters/2/") {
				t.Errorf("%s: asked %s about somebody without the option", name, p)
			}
		}
		if !zed {
			t.Errorf("%s: nothing was asked at all", name)
		}
	}
}
