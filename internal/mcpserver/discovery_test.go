package mcpserver

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Coop25/eve-mcp/internal/intel"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
)

var update = flag.Bool("update", false, "write testdata/tools.txt anew")

func answerOf(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var got struct{ Result map[string]any }
	must(t, json.Unmarshal(body, &got))
	if got.Result == nil {
		t.Fatalf("no result: %s", body)
	}
	return got.Result
}

// The server promises only what it does: it never tells when tools change, and
// one user's list is not for others.
func TestDiscovery_Promises(t *testing.T) {
	e := newEndpoint(t)
	init := answerOf(t, e.request(rpc("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}})).Body.Bytes())
	if c := init["capabilities"].(map[string]any); c["tools"] == nil || dig(c, "tools", "listChanged") == true || len(c) != 1 {
		t.Errorf("capabilities %v", c)
	}
	const version = "2026-07-28"
	meta := map[string]any{"io.modelcontextprotocol/protocolVersion": version, "io.modelcontextprotocol/clientInfo": map[string]any{"name": "t", "version": "1"}, "io.modelcontextprotocol/clientCapabilities": map[string]any{}}
	for _, m := range []string{"server/discover", "tools/list"} {
		r := answerOf(t, e.request(rpc(m, map[string]any{"_meta": meta}), header("Mcp-Protocol-Version", version), header("Mcp-Method", m)).Body.Bytes())
		if r["cacheScope"] != "private" || r["ttlMs"] != 0.0 {
			t.Errorf("%s: scope %v, ttl %v", m, r["cacheScope"], r["ttlMs"])
		}
	}
}

// Every tool with its arguments. A line that goes away or an argument that
// becomes required breaks clients that keep an old list; new ones don't.
func TestDiscovery_Schemas(t *testing.T) {
	c := setup(t)
	res, err := c.cs.ListTools(ctx, nil)
	must(t, err)
	var got strings.Builder
	for _, tool := range res.Tools {
		in, out := tool.InputSchema.(map[string]any), tool.OutputSchema.(map[string]any)
		if in["additionalProperties"] == nil {
			t.Errorf("%s takes arguments it doesn't know without a word", tool.Name)
		}
		if closed(out) {
			t.Errorf("%s: a new field in its answer would break clients with an old list", tool.Name)
		}
		if len(tool.Description) < 40 || len(tool.Description) > 1024 {
			t.Errorf("%s: description of %d characters", tool.Name, len(tool.Description))
		}
		props, _ := in["properties"].(map[string]any)
		required, _ := in["required"].([]any)
		fmt.Fprintf(&got, "%s\n", tool.Name)
		for _, name := range slices.Sorted(maps.Keys(props)) {
			p := props[name].(map[string]any)
			if p["description"] == nil {
				t.Errorf("%s: %s is not described", tool.Name, name)
			}
			fmt.Fprintf(&got, "  %s %v", name, p["type"])
			if slices.Contains(required, any(name)) {
				got.WriteString(" required")
			}
			got.WriteString("\n")
		}
	}
	const file = "testdata/tools.txt"
	if *update {
		must(t, os.MkdirAll("testdata", 0o755))
		must(t, os.WriteFile(file, []byte(got.String()), 0o644))
	}
	want, err := os.ReadFile(file)
	must(t, err)
	if got.String() != strings.ReplaceAll(string(want), "\r\n", "\n") {
		t.Errorf("the tools differ from %s; if that is meant, run this test with -update and look at the difference:\n%s", file, got.String())
	}
}

// closed tells whether a schema refuses fields it doesn't name.
func closed(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		if a, ok := v["additionalProperties"]; ok {
			if m, isMap := a.(map[string]any); a == false || isMap && m["not"] != nil {
				return true
			}
		}
		for _, x := range v {
			if closed(x) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(v, closed)
	}
	return false
}

// What a client that kept the list of v0.2.2 sends still works.
func TestDiscovery_OldCalls(t *testing.T) {
	c := characterSetup(t)
	c.m.averages = map[int32]float64{rifter: 1}
	for tool, args := range map[string]map[string]any{
		"get_prices": {"items": "Rifter"}, "plan_route": {"from": "Jita", "to": "Amarr", "prefer": "safer"}, "daily_brief": {}, "list_characters": {}, "get_net_worth": {},
	} {
		if _, e := c.call(tool, args); e != "" {
			t.Errorf("%s: %s", tool, e)
		}
	}
	if _, e := c.call("get_prices", map[string]any{"items": "Rifter", "location": "Dodixie"}); !strings.Contains(e, "location") {
		t.Errorf("an unknown argument: %q", e)
	}
}

// The tools tell what is offered to whom, so that a client with an old list can
// be found out.
func TestDiagnostics(t *testing.T) {
	e := newEndpoint(t)
	ask := func(tool string) map[string]any {
		return answerOf(t, e.request(call(tool, map[string]any{})).Body.Bytes())["structuredContent"].(map[string]any)
	}
	names := func() (out []any) {
		for _, x := range answerOf(t, e.request(rpc("tools/list", map[string]any{})).Body.Bytes())["tools"].([]any) {
			out = append(out, x.(map[string]any)["name"])
		}
		return out
	}
	check := func() map[string]any {
		t.Helper()
		s, listed := ask("check_data_sources")["server"].(map[string]any), names()
		if fmt.Sprint(s["tools"]) != fmt.Sprint(listed) || s["tools_offered"] != float64(len(listed)) || dig(ask("list_characters"), "server", "tools_offered") != float64(len(listed)) {
			t.Errorf("listed %v, told %v", listed, s)
		}
		return s
	}
	s := check()
	if s["version"] == "" || s["started_at"] == "" || s["eve_reference_data"] == "not loaded" {
		t.Errorf("%v", s)
	}
	off := s["tools_of_options_that_are_off"].(map[string]any)
	if len(off[perms.Social].([]any)) == 0 || len(off[perms.Corporation].([]any)) == 0 {
		t.Errorf("off %v", off)
	}
	must(t, e.st.SetOptions(ctx, 1, []string{perms.Social}, store.Synced{}))
	if after := check(); after["tools_offered"].(float64) <= s["tools_offered"].(float64) || dig(after, "tools_of_options_that_are_off", perms.Social) != nil {
		t.Errorf("with the option %v", after)
	}
	// Another user's options change nothing here, and nothing private is told.
	e.users.Character(e.users.B, 2, "Kim")
	must(t, e.users.Of(e.users.B).Store.SetOptions(ctx, 2, []string{perms.Corporation}, store.Synced{}))
	b, _ := json.Marshal(check())
	for _, secret := range []string{"Zed", "Kim", e.token, "http", "eve.example", e.users.Options.Dir} {
		if strings.Contains(string(b), secret) {
			t.Errorf("tells %q: %s", secret, b)
		}
	}
	if dig(check(), "tools_of_options_that_are_off", perms.Corporation) == nil {
		t.Error("Bert's option switched Anna's tools on")
	}
}

func basis(t *testing.T, out map[string]any) (threat, eve map[string]any) {
	t.Helper()
	l := list(out["intelligence"])
	if len(l) != 2 || l[0]["provider"] != intel.ThreatServer || l[1]["provider"] != intel.ESIActivity {
		t.Fatalf("intelligence %v", out["intelligence"])
	}
	return l[0], l[1]
}

// Every answer about danger names who told it and how fresh it is, also when
// nobody did.
func TestIntelligence_Provider(t *testing.T) {
	calls := map[string]map[string]any{"check_threats": {"systems": "Alpha, Bravo, Delta"}, "compare_routes": {"from": "Alpha", "to": "Delta"}, "plan_route": {"from": "Alpha", "to": "Delta", "prefer": "safer"}}
	until := t0.Add(-3 * time.Minute)
	for name, x := range map[string]struct {
		set        func(*fakeIntel)
		state, eve string
		until      any
	}{
		"ok": {func(*fakeIntel) {}, "ok", "ok", rfc3339(until)},
		"gaps": {func(f *fakeIntel) {
			y := f.threats[bravo]
			y.Complete = false
			f.threats[bravo] = y
		}, "gaps", "ok", rfc3339(until)},
		"one without a time": {func(f *fakeIntel) {
			y := f.threats[bravo]
			y.Live, y.CaughtUpAt = false, nil
			f.threats[bravo] = y
		}, "gaps", "ok", nil},
		"one missing":        {func(f *fakeIntel) { delete(f.threats, delta) }, "gaps", "ok", rfc3339(until)},
		"down":               {func(f *fakeIntel) { f.threats, f.err = nil, errors.New("status 503") }, "failing", "ok", nil},
		"off":                {func(f *fakeIntel) { f.threats = nil }, "not_configured", "ok", nil},
		"EVE's count is old": {func(f *fakeIntel) { f.old = true }, "ok", "gaps", rfc3339(until)},
		"all down":           {func(f *fakeIntel) { f.threats, f.err, f.noKills = nil, errors.New("status 503"), true }, "failing", "failing", nil},
	} {
		c := skies(t)
		for id, y := range c.i.threats {
			y.CaughtUpAt = &until
			c.i.threats[id] = y
		}
		x.set(c.i)
		c.f.answer = func(string, string, any) (string, error) {
			return fmt.Sprintf("{\"route\":[%d,%d,%d]}", alpha, bravo, delta), nil
		}
		for tool, args := range calls {
			out := c.ok(tool, args)
			if server, eve := basis(t, out); server["state"] != x.state || eve["state"] != x.eve || server["data_until"] != x.until {
				t.Errorf("%s, %s: %v %v", name, tool, server, eve)
			}
			if !strings.Contains(notes(out), "no system is ever safe") {
				t.Errorf("%s, %s: %v", name, tool, out["notes"])
			}
		}
	}
}

// plan_route says that kills didn't choose the way, and what they tell of it.
func TestPlanRoute_Danger(t *testing.T) {
	c := skies(t)
	c.i.threats[bravo] = threat(3, 9, 30)
	delete(c.i.threats, delta)
	c.f.answer = func(string, string, any) (string, error) {
		return fmt.Sprintf("{\"route\":[%d,%d,%d]}", alpha, bravo, delta), nil
	}
	out := c.ok("plan_route", map[string]any{"from": "Alpha", "to": "Delta", "prefer": "safer"})
	if !strings.Contains(fmt.Sprint(out["dangerous_systems"]), "[Bravo (high, ") || out["systems_with_unknown_danger"] != 1.0 {
		t.Errorf("%v", out)
	}
	if !strings.Contains(out["chosen_by"].(string), "security status") || !strings.Contains(notes(out), "not by kills; compare_routes") {
		t.Errorf("%v", out)
	}
}

// deployedCalls only read, and work for everybody.
var deployedCalls = []struct {
	tool string
	args map[string]any
}{
	{"check_data_sources", nil}, {"get_prices", map[string]any{"items": "Tritanium 1000000"}}, {"get_prices", map[string]any{"items": "Tritanium 1000000", "market_hub": "Dodixie"}},
	{"compare_markets", map[string]any{"items": "Tritanium", "markets": "Jita, Amarr, Dodixie, Rens, Hek"}}, {"plan_route", map[string]any{"from": "Fricoure", "to": "Dodixie", "prefer": "safer"}},
	{"compare_routes", map[string]any{"from": "Fricoure", "to": "Dodixie"}}, {"check_threats", map[string]any{"systems": "Dodixie"}}, {"find_wormholes", nil},
	// The first failed in v0.2.6 when EVE was slow.
	{"find_opportunities", map[string]any{"activities": "manufacturing", "system": "Fricoure", "limit": 3}}, {"find_opportunities", map[string]any{"activities": "trading"}},
	{"find_opportunities", map[string]any{"activities": "mining"}}, {"find_opportunities", map[string]any{"activities": "selling"}}, {"find_opportunities", nil},
}

// Their arguments are right, which would otherwise only show against a server.
func TestDeployed_Arguments(t *testing.T) {
	c := skies(t)
	for _, x := range deployedCalls {
		if _, e := c.call(x.tool, x.args); strings.Contains(e, "validating") {
			t.Errorf("%s %v: %s", x.tool, x.args, e)
		}
	}
}

// Against a deployed server, with EVE_MCP_E2E_URL and an access token in
// EVE_MCP_E2E_TOKEN. It only reads, and prints nothing of the characters.
func TestDeployed(t *testing.T) {
	url, token := os.Getenv("EVE_MCP_E2E_URL"), os.Getenv("EVE_MCP_E2E_TOKEN")
	if url == "" || token == "" {
		t.Skip("EVE_MCP_E2E_URL and EVE_MCP_E2E_TOKEN are not set")
	}
	hc := &http.Client{Timeout: time.Minute, Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+token)
		return http.DefaultTransport.RoundTrip(r)
	})}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: hc}, nil)
	must(t, err)
	defer cs.Close()
	res, err := cs.ListTools(ctx, nil)
	must(t, err)
	t.Logf("%s %s offers %d tools", cs.InitializeResult().ServerInfo.Name, cs.InitializeResult().ServerInfo.Version, len(res.Tools))
	have := map[string]bool{}
	for _, tool := range res.Tools {
		have[tool.Name] = true
	}
	d := &deps{now: time.Now}
	for _, tool := range d.tools() {
		if tool.exposure == Public && len(tool.options) == 0 && !have[tool.name] {
			t.Errorf("%s is not offered", tool.name)
		}
	}
	for _, x := range deployedCalls {
		began := time.Now()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: x.tool, Arguments: x.args})
		must(t, err)
		if res.IsError {
			t.Errorf("%s %v: %s", x.tool, x.args, res.Content[0].(*mcp.TextContent).Text)
		}
		t.Logf("%s: %d ms", x.tool, time.Since(began).Milliseconds())
	}
}
