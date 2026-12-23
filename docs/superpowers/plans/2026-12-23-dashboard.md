# Dashboard Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A panel page with money, valuable items and routes for all or one of the user's characters.

**Architecture:** `internal/mcpserver/dashboard.go` works the page's data out with the code the MCP tools already use, in as-stored mode. `internal/web/dashboard.go` renders it and takes the route form. `web.Deps` gets the first as an interface.

**Tech Stack:** Go, html/template, server-rendered SVG. No new dependencies.

**Spec:** `docs/superpowers/specs/2026-12-23-dashboard-design.md`

## Global Constraints

- CSP `default-src 'self'`: no inline style or script.
- Pages work without JavaScript.
- ISK in the largest fitting unit: "7.56 billion", never "7,559 million".
- Everything read from EVE goes through `security.Sanitize`.
- `POST /dashboard/route` is not on the local door.

## Review Focus

- A character that was never synced: the others still show, with a note (Task 1).
- 999,999,999 ISK rounds to "1 billion", not "1,000 million" (Task 2).
- Somebody else's character ID in the address or the form: as if it did not exist (Tasks 1, 2).
- One character fails and another succeeds: both are told (Task 1).
- Enter in the destination field sets that destination, not an item's (Task 2).

---

### Task 1: The data and the route

**Files:** Create `internal/mcpserver/dashboard.go`, `dashboard_test.go`. Modify `tools_money_assets.go` (`stack` gets `at int64`, left out of `searchAssets`' keys).

**Produces:**
```go
type Dashboards struct{ /* ref, esi, market, limits, now, log */ }
func NewDashboards(ref RefData, e ESI, m Market, now func() time.Time, log *slog.Logger) *Dashboards
func (x *Dashboards) Show(ctx context.Context, sp *accounts.Space, q DashboardQuery) (Dashboard, error) // store.ErrNotFound for a character that is not theirs
func (x *Dashboards) SetRoute(ctx context.Context, sp *accounts.Space, r Route) ([]RouteResult, error)
type DashboardQuery struct { Character int64; Month, Search string } // 0: all; "2006-01"
type Route struct { Characters []int64; Destination string; Place int64; Add bool } // Place wins over Destination
type RouteResult struct { Character, To, State, Problem string } // State is a store.Action… or ""
```

- [ ] Tests: `TestDashboard_All`, `_OneCharacter`, `_Months`, `_NeverSynced`, `_Search`, `_NotTheirs`; `TestRoute_Several`, `_ByPlace`, `_PartlyFails`, `_NotTheirs`, `_NeedsTheSwitch`. See them fail.
- [ ] Implement; `go test ./internal/mcpserver` passes. Commit.

### Task 2: The page

**Files:** Create `internal/web/dashboard.go`, `dashboard_test.go`, `templates/dashboard.html`. Modify `server.go`, `view.go`, `words.go`, `layout.html`, `style.css`, `cmd/eve-mcp/main.go`, and the lists of pages in the existing tests.

**Consumes:** Task 1's types. **Produces:** `web.Deps.Dashboards`; `GET /dashboard?character=&month=&q=`; `POST /dashboard/route` with `character` (repeated), `destination`, `place`, `do` = `set` or `add`; `func isk(v float64) string`.

- [ ] Tests: `TestISK`, `TestDashboard_Page`, `TestDashboard_Route`, `TestDashboard_LocalDoor`, `TestDashboard_NotTheirs`, `TestDashboard_EnterSetsWhatIsTyped`. See them fail.
- [ ] Implement; `go test ./internal/web ./cmd/eve-mcp` passes. Look at the page in light, dark and narrow. Commit.

### Task 3: Documents

- [ ] README (what it can do, switches), threat model and SEC-90/92/96 say that the panel sets routes too. Full `go vet` and `go test ./...`. Commit.
