package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/store"
)

// as makes a request on behalf of another user.
func (e *endpoint) as(u accounts.User, token string) func(*http.Request) {
	return func(r *http.Request) {
		r.Header.Set("Cf-Access-Jwt-Assertion", e.jwtOf(u.ClientID))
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
	if w := e.request(listCall, e.as(e.users.B, e.users.Token(e.users.B))); !strings.Contains(w.Body.String(), "Quorra corp") || !strings.Contains(w.Body.String(), "7654321") {
		t.Fatalf("Bert does not see his own character, so nothing would be tested: %s", w.Body)
	}

	// A call with these works for Anna; a new tool needs its line here.
	valid := map[string]map[string]any{
		"list_characters": {}, "get_skills": {"character": "Zed"}, "get_skill_queue": {"character": "Zed"}, "can_fly": {"target": "Guardian"},
	}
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
			if p.Type != "string" {
				t.Errorf("%s: argument %s is a %v, which this test cannot fill", tool.Name, arg, p.Type)
				continue
			}
			with := func(v string) string {
				args := map[string]any{arg: v}
				for k, x := range base {
					if k != arg {
						args[k] = x
					}
				}
				// The answer may repeat what was asked.
				return strings.ReplaceAll(e.request(call(tool.Name, args)).Body.String(), v, "ASKED")
			}
			unknown := with("Nobody-at-all")
			for _, v := range []string{"Quorra", "quorra", "Quorra label", "900000001", "Quorra corp"} {
				if got := with(v); got != unknown {
					t.Errorf("%s with %s=%q\n got %s\nwant %s", tool.Name, arg, v, got, unknown)
				}
			}
		}
	}
}

// Only a user's own service token and own MCP token go together.
func TestAuth_Pairings(t *testing.T) {
	e := newEndpoint(t)
	users := []accounts.User{e.users.Admin, e.users.A, e.users.B}
	tokens := map[string]string{e.users.Admin.ID: e.users.Token(e.users.Admin), e.users.A.ID: e.token, e.users.B.ID: e.users.Token(e.users.B)}
	n := 0
	for _, who := range users {
		for _, whose := range users {
			n++
			w := e.request(listCall, e.as(who, tokens[whose.ID]), header("Cf-Connecting-Ip", fmt.Sprintf("198.51.100.%d", n)))
			want := 401
			if who.ID == whose.ID {
				want = 200
			}
			if w.Code != want || (who.ID != e.users.A.ID && strings.Contains(w.Body.String(), "Zed")) {
				t.Errorf("%s's service token with %s's MCP token: %d %s", who.Name, whose.Name, w.Code, w.Body)
			}
		}
	}
}

func TestAuth_WhatCounts(t *testing.T) {
	stranger := accounts.User{ClientID: "stranger.access"}
	for name, c := range map[string]struct {
		edit                    func(e *endpoint) func(*http.Request)
		status                  int
		outcome                 string
		banned, all, onlyMyself bool
	}{
		"no Access token": {func(*endpoint) func(*http.Request) { return header("Cf-Access-Jwt-Assertion", "") }, 403, "denied_access", true, true, false},
		"unknown service": {func(e *endpoint) func(*http.Request) { return e.as(stranger, e.token) }, 403, "denied_unknown_user", true, false, false},
		"wrong MCP token": {func(*endpoint) func(*http.Request) { return header("Authorization", "Bearer x") }, 401, "denied_bearer", true, false, true},
		"suspended member": {func(e *endpoint) func(*http.Request) {
			must(e.t, e.users.Suspend(ctx, e.users.A.ID))
			return header("X", "")
		}, 403, "denied_stopped", false, false, false},
		"cut off": {func(e *endpoint) func(*http.Request) { must(e.t, e.users.CutOff(ctx, true)); return header("X", "") }, 403, "denied_stopped", false, false, false},
	} {
		undo := func(e *endpoint) {
			must(t, e.users.Restore(ctx, e.users.A.ID))
			must(t, e.users.CutOff(ctx, false))
		}
		try := func(e *endpoint, edit func(*http.Request), ip string) *httptest.ResponseRecorder {
			return e.request(listCall, edit, header("Cf-Connecting-Ip", ip))
		}
		// Five times from one address.
		e := newEndpoint(t)
		edit := c.edit(e)
		for range 5 {
			if w := try(e, edit, "198.51.100.1"); w.Code != c.status || strings.Contains(w.Body.String(), "Zed") {
				t.Errorf("%s: %d %s", name, w.Code, w.Body)
			}
		}
		if row := e.auditRows()[0]; row.Outcome != c.outcome {
			t.Errorf("%s: audited %+v", name, row)
		}
		if u := e.users.User("1002"); !u.LastMCP.IsZero() {
			t.Errorf("%s: noted as a use of MCP", name)
		}
		undo(e)
		if w := try(e, header("X", ""), "198.51.100.1"); (w.Code == 403) != c.banned {
			t.Errorf("%s: %d afterwards, banned should be %v", name, w.Code, c.banned)
		}
		if w := try(e, header("X", ""), "198.51.100.2"); w.Code != 200 {
			t.Errorf("%s: one address closed MCP for others: %d", name, w.Code)
		}
		// Five times from five addresses.
		e = newEndpoint(t)
		edit = c.edit(e)
		for i := range 5 {
			try(e, edit, fmt.Sprintf("198.51.100.%d", i))
		}
		undo(e)
		if w := try(e, header("X", ""), "198.51.100.77"); (w.Code == 503) != (c.all || c.onlyMyself) {
			t.Errorf("%s: %d for the user", name, w.Code)
		}
		if w := try(e, e.as(e.users.B, e.users.Token(e.users.B)), "198.51.100.78"); (w.Code == 503) != c.all {
			t.Errorf("%s: %d for another user", name, w.Code)
		}
	}
}

// Who loses access while a call runs does not get its answer.
func TestStopped_DuringCall(t *testing.T) {
	type none struct{}
	for name, stop := range map[string]func(*endpoint) error{
		"suspended": func(e *endpoint) error { return e.users.Suspend(ctx, e.users.A.ID) },
		"removed":   func(e *endpoint) error { return e.users.Remove(ctx, e.users.A.ID) },
		"cut off":   func(e *endpoint) error { return e.users.CutOff(ctx, true) },
		"cut off by another process": func(e *endpoint) error {
			s, err := store.OpenShared(e.dbPath)
			if err != nil {
				return err
			}
			defer s.Close()
			return s.SetCutOff(ctx, true)
		},
	} {
		e := newEndpoint(t)
		e.serve(&fakeFresher{}, func(*accounts.Space) []tool {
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

func TestLocation_PerUser(t *testing.T) {
	type none struct{}
	e := newEndpoint(t, newTool("where", "Test.", Location, func(context.Context, none) (none, error) { return none{}, nil }))
	must(t, e.users.Of(e.users.B).Store.SetSetting(ctx, publicLocationSetting, "true"))
	list := rpc("tools/list", map[string]any{})
	if w := e.request(list); strings.Contains(w.Body.String(), `"where"`) {
		t.Error("one user's setting opened location tools for another")
	}
	if w := e.request(list, e.as(e.users.B, e.users.Token(e.users.B))); !strings.Contains(w.Body.String(), `"where"`) {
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
