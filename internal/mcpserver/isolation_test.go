package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
)

// with sends another token.
func with(token string) func(*http.Request) {
	return func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+token)
	}
}

// Every tool the server lists is called with another user's names, labels and
// IDs in every one of its arguments. The answers must not tell that such a
// character exists.
func TestIsolation_Tools(t *testing.T) {
	e := newEndpoint(t)
	// Quorra, with every text about her containing "Quorra", is Bert's.
	const secretSP = 7654321
	e.users.Character(e.users.B, 900000001, "Quorra")
	b := e.users.Of(e.users.B).Store
	must(t, b.ReplaceSkills(ctx, 900000001, store.SkillSet{TotalSP: secretSP, UpdatedAt: t0, Rows: []store.SkillRow{{SkillID: gunnery, TrainedLevel: 5, ActiveLevel: 5, SP: secretSP}}}))
	if w := e.request(listCall, with(e.users.Token(e.users.B))); !strings.Contains(w.Body.String(), "Quorra corp") || !strings.Contains(w.Body.String(), "7654321") {
		t.Fatalf("Bert does not see his own character, so nothing would be tested: %s", w.Body)
	}

	// A call with these works for Anna; a new tool needs its line here.
	valid := map[string]map[string]any{
		"list_characters": {}, "daily_brief": {}, "get_skills": {"character": "Zed"}, "get_skill_queue": {"character": "Zed"}, "can_fly": {"target": "Guardian"},
	}
	maps.Copy(valid, moneyCalls)
	maps.Copy(valid, financeCalls)
	maps.Copy(valid, planningCalls)
	maps.Copy(valid, alertCalls)
	maps.Copy(valid, marketCalls)
	maps.Copy(valid, spaceCalls)
	maps.Copy(valid, characterToolCases)
	e.serve(&fakeESI{answer: staticAnswers}, func(*accounts.Space) []tool { return nil })
	maps.Copy(valid, industryCalls)
	var listed struct {
		Result struct {
			Tools []struct {
				Name        string
				InputSchema struct {
					Properties map[string]struct{ Type any }
				}
			}
		}
	}
	must(t, json.Unmarshal(e.request(rpc("tools/list", map[string]any{})).Body.Bytes(), &listed))
	if len(listed.Result.Tools) == 0 {
		t.Fatal("no tools listed")
	}
	for _, tool := range listed.Result.Tools {
		base, ok := valid[tool.Name]
		if !ok {
			t.Errorf("no isolation case for %s", tool.Name)
			continue
		}
		plain := e.request(call(tool.Name, base)).Body.String()
		if strings.Contains(plain, `"isError":true`) || strings.Contains(plain, "Quorra") || strings.Contains(plain, "7654321") {
			t.Errorf("%s: %s", tool.Name, plain)
		}
		for arg, p := range tool.InputSchema.Properties {
			switch strings.Trim(fmt.Sprint(p.Type), "[]") {
			case "integer", "number", "boolean", "null integer", "null number", "null boolean":
				continue // names nobody
			}
			if fmt.Sprint(p.Type) != "string" && fmt.Sprint(p.Type) != "[null string]" {
				t.Errorf("%s: argument %s is a %v, which this test cannot fill", tool.Name, arg, p.Type)
				continue
			}
			asking := func(v string) string {
				args := map[string]any{arg: v}
				for k, x := range base {
					if k != arg {
						args[k] = x
					}
				}
				// The answer may repeat what was asked.
				return strings.ReplaceAll(e.request(call(tool.Name, args)).Body.String(), v, "ASKED")
			}
			unknown := asking("Nobody-at-all")
			for _, v := range []string{"Quorra", "quorra", "Quorra label", "900000001", "Quorra corp"} {
				if got := asking(v); got != unknown {
					t.Errorf("%s with %s=%q\n got %s\nwant %s", tool.Name, arg, v, got, unknown)
				}
			}
		}
	}
}

func TestAuth_WhoseData(t *testing.T) {
	e := newEndpoint(t)
	e.users.Character(e.users.B, 2, "Kim")
	for _, c := range []struct{ token, sees, not string }{{e.token, "Zed", "Kim"}, {e.users.Token(e.users.B), "Kim", "Zed"}} {
		if w := e.request(listCall, with(c.token)); w.Code != 200 || !strings.Contains(w.Body.String(), c.sees) || strings.Contains(w.Body.String(), c.not) {
			t.Errorf("want %s only: %d %s", c.sees, w.Code, w.Body)
		}
	}
	if w := e.request(listCall, with(e.users.Token(e.users.Admin))); strings.Contains(w.Body.String(), "Zed") || strings.Contains(w.Body.String(), "Kim") {
		t.Errorf("the admin sees %s", w.Body)
	}
}

const loginAt = `Bearer resource_metadata="https://eve-mcp.example/.well-known/oauth-protected-resource/mcp"`

// What is refused, what the client is told, and what counts towards a ban.
func TestAuth_WhatCounts(t *testing.T) {
	plain := header("X", "")
	for name, c := range map[string]struct {
		edit    func(e *endpoint) func(*http.Request)
		status  int
		login   string // WWW-Authenticate
		outcome string // audited, "" for not at all
		banned  bool
	}{
		"no token":   {func(*endpoint) func(*http.Request) { return header("Authorization", "") }, 401, loginAt, "", false},
		"made up":    {func(*endpoint) func(*http.Request) { return with("x") }, 401, loginAt + `, error="invalid_token"`, "denied_token", true},
		"empty":      {func(*endpoint) func(*http.Request) { return with("") }, 401, loginAt + `, error="invalid_token"`, "denied_token", true},
		"not Bearer": {func(e *endpoint) func(*http.Request) { return header("Authorization", "Basic "+e.token) }, 401, loginAt + `, error="invalid_token"`, "denied_token", true},
		"two tokens": {func(e *endpoint) func(*http.Request) {
			return func(r *http.Request) { r.Header.Add("Authorization", "Bearer "+e.token) }
		}, 401, loginAt + `, error="invalid_token"`, "denied_token", true},
		"refresh token": {func(e *endpoint) func(*http.Request) { return with(e.users.Login(e.users.A).Refresh) }, 401, loginAt + `, error="invalid_token"`, "denied_token", true},
		"disconnected": {func(e *endpoint) func(*http.Request) {
			old := e.users.Token(e.users.B)
			must(t, e.users.Disconnect(ctx, e.users.B.ID))
			return with(old)
		}, 401, loginAt + `, error="invalid_token"`, "", false},
		"expired": {func(e *endpoint) func(*http.Request) {
			old := e.users.Token(e.users.B)
			e.users.Advance(9 * time.Hour)
			e.token = e.users.Token(e.users.A)
			return with(old)
		}, 401, loginAt + `, error="invalid_token"`, "", false},
		"suspended member": {func(e *endpoint) func(*http.Request) {
			tok := e.users.Token(e.users.B)
			must(t, e.users.Suspend(ctx, e.users.B.ID))
			return with(tok)
		}, 403, "", "denied_stopped", false},
		"cut off": {func(e *endpoint) func(*http.Request) { must(t, e.users.CutOff(ctx, true)); return plain }, 403, "", "denied_stopped", false},
	} {
		e := newEndpoint(t)
		edit := c.edit(e)
		for range 5 {
			w := e.request(listCall, edit)
			if w.Code != c.status || w.Header().Get("WWW-Authenticate") != c.login || strings.Contains(w.Body.String(), "Zed") {
				t.Errorf("%s: %d %q %s", name, w.Code, w.Header().Get("WWW-Authenticate"), w.Body)
			}
		}
		rows := e.auditRows()
		if c.outcome == "" && len(rows) != 0 || c.outcome != "" && (len(rows) != 5 || rows[0].Outcome != c.outcome) {
			t.Errorf("%s: audited %+v", name, rows)
		}
		for _, id := range []string{"1002", "1003"} {
			if u := e.users.User(id); !u.LastMCP.IsZero() {
				t.Errorf("%s: noted as a use of MCP", name)
			}
		}
		must(t, e.users.CutOff(ctx, false))
		if w := e.request(listCall); (w.Code == 403) != c.banned {
			t.Errorf("%s: %d afterwards, banned should be %v", name, w.Code, c.banned)
		}
		if w := e.request(listCall, header("Cf-Connecting-Ip", "198.51.100.2")); w.Code != 200 {
			t.Errorf("%s: one address closed MCP for others: %d", name, w.Code)
		}
	}
}

// Clients read this before they have anything to log in with.
func TestPublic_SaysWhereToLogIn(t *testing.T) {
	e := newEndpoint(t)
	get := func(edit ...func(*http.Request)) *httptest.ResponseRecorder {
		return e.request("", append([]func(*http.Request){header("Authorization", ""), func(r *http.Request) {
			r.Method, r.URL.Path = "GET", "/.well-known/oauth-protected-resource/mcp"
		}}, edit...)...)
	}
	if w := get(); w.Code != 200 || !strings.Contains(w.Body.String(), `"authorization_servers":["https://eve.example"]`) {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := get(header("Cf-Ipcountry", "NL")); w.Code != 403 {
		t.Errorf("from NL: %d", w.Code)
	}
}

func TestClientName(t *testing.T) {
	e := newEndpoint(t)
	for ua, want := range map[string]string{"claude-code/2.1.355 (sdk-cli)": "Claude Code", "codex-mcp-client/0.179.0": "Codex",
		"openai-mcp/1.0.0": "ChatGPT", "Claude-User": "Claude", "<b>curl": "Another MCP client", "": "Another MCP client"} {
		e.request(listCall, header("User-Agent", ua))
		if l, err := e.users.Of(e.users.A).Connections(ctx); err != nil || len(l) != 1 || l[0].Client != want {
			t.Errorf("%q: %+v %v", ua, l, err)
		}
	}
}

// Who loses access while a call runs does not get its answer.
func TestStopped_DuringCall(t *testing.T) {
	type none struct{}
	for name, stop := range map[string]func(*endpoint) error{
		"suspended":        func(e *endpoint) error { return e.users.Suspend(ctx, e.users.A.ID) },
		"removed":          func(e *endpoint) error { return e.users.Remove(ctx, e.users.A.ID) },
		"disconnected":     func(e *endpoint) error { return e.users.Disconnect(ctx, e.users.A.ID) },
		"all disconnected": func(e *endpoint) error { return e.users.DisconnectAll(ctx) },
		"this client disconnected": func(e *endpoint) error {
			_, id, err := e.users.Caller(ctx, e.token)
			if err != nil {
				return err
			}
			return e.users.Of(e.users.A).Disconnect(ctx, id)
		},
		"cut off": func(e *endpoint) error { return e.users.CutOff(ctx, true) },
		"cut off by another process": func(e *endpoint) error {
			s, err := accounts.OpenShared(e.users.Options.Dir, e.users.Options.Key)
			if err != nil {
				return err
			}
			defer s.Close()
			return s.SetCutOff(ctx, true)
		},
	} {
		e := newEndpoint(t)
		e.serve(&fakeESI{}, func(*accounts.Space) []tool {
			return []tool{newTool("slow", "Test.", Public, func(_ context.Context, _ none) (map[string]string, error) {
				return map[string]string{"name": "Zed"}, stop(e)
			})}
		})
		w := e.request(call("slow", map[string]any{}))
		if w.Code != 403 || strings.Contains(w.Body.String(), "Zed") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		if row := e.auditRows()[0]; row.Tool != "slow" || row.Outcome != "denied_stopped" {
			t.Errorf("%s: audited %+v", name, row)
		}
	}
}

func TestOption_PerUser(t *testing.T) {
	type none struct{}
	e := newEndpoint(t, newTool("where", "Test.", Public, func(context.Context, none) (none, error) { return none{}, nil }).needs(perms.Location))
	b := e.users.Of(e.users.B)
	seedChar(t, b.Store, 70, "Bertha")
	seedChar(t, e.users.Of(e.users.A).Store, 71, "Annabel")
	must(t, b.Store.SetOptions(ctx, 70, []string{perms.Location}, store.Synced{}))
	list := rpc("tools/list", map[string]any{})
	if w := e.request(list); strings.Contains(w.Body.String(), `"name":"where"`) {
		t.Error("one user's setting opened location tools for another")
	}
	if w := e.request(list, with(e.users.Token(e.users.B))); !strings.Contains(w.Body.String(), `"name":"where"`) {
		t.Errorf("not served to the user who turned it on: %s", w.Body)
	}
}

func TestLastUse(t *testing.T) {
	e := newEndpoint(t)
	e.request(listCall, header("Authorization", "Bearer x"))
	if u := e.users.User(e.users.A.DiscordID); !u.LastMCP.IsZero() {
		t.Errorf("a refused call counts as use: %v", u.LastMCP)
	}
	e.request(listCall)
	if u := e.users.User(e.users.A.DiscordID); !u.LastMCP.Equal(t0) {
		t.Errorf("last use %v", u.LastMCP)
	}
}

// With every switch on, the tools behind them don't know another user's
// character either, and goals are one user's own.
func TestIsolation_SwitchedTools(t *testing.T) {
	e := newEndpoint(t)
	e.serve(&fakeESI{answer: staticAnswers}, func(*accounts.Space) []tool { return nil })
	e.users.Character(e.users.B, 900000001, "Quorra")
	bert := with(e.users.Token(e.users.B))
	for _, c := range []struct {
		st *store.User
		id int64
	}{{e.st, 1}, {e.users.Of(e.users.B).Store, 900000001}} {
		must(t, c.st.SetOptions(ctx, c.id, perms.Options, store.Synced{}))
	}
	d := &deps{now: time.Now}
	n := 0
	for _, x := range d.tools() {
		if len(x.options) == 0 {
			continue
		}
		for _, arg := range []string{"character", "characters", "corporation"} {
			asking := func(v string) string {
				return strings.ReplaceAll(e.request(call(x.name, map[string]any{arg: v})).Body.String(), v, "ASKED")
			}
			unknown := asking("Nobody-at-all")
			if strings.Contains(unknown, "validating") {
				continue // no such argument, or it needs others: those have their own tests
			}
			n++
			for _, v := range []string{"Quorra", "Quorra label", "Quorra corp", "900000001"} {
				if got := asking(v); got != unknown {
					t.Errorf("%s of %s: %s, want %s", x.name, v, got, unknown)
				}
			}
		}
	}
	if n < 15 {
		t.Errorf("only %d tools were asked", n)
	}
	if w := e.request(call("set_goals", map[string]any{"reserve_isk": 123456789}), bert); strings.Contains(w.Body.String(), `"isError":true`) {
		t.Fatal(w.Body)
	}
	if w := e.request(call("get_goals", map[string]any{}), bert); !strings.Contains(w.Body.String(), "123456789") {
		t.Fatalf("Bert's own goal: %s", w.Body)
	}
	for _, name := range []string{"get_goals", "plan_finances", "daily_brief"} {
		if w := e.request(call(name, map[string]any{})); strings.Contains(w.Body.String(), "123456789") {
			t.Errorf("%s tells Anna Bert's goal: %s", name, w.Body)
		}
	}
}
