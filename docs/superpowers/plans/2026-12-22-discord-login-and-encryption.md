# One Login, Encrypted Data, New Interface: Implementation Plan

> **For agentic workers:** the core (Tasks 1-4) is built inline in order; Tasks 5-7 go to
> subagents with separate files; Task 8 closes. TDD throughout, one commit per task or more.

**Goal:** people log in with Discord only, connect Claude Code or Codex through a browser
login, everything is encrypted at rest, and the panel shows data health and admin tasks well.

**Architecture:** `accounts.Registry` owns MCP connections (tokens stored as hashes in the
shared database). `internal/oauth` holds the protocol: request checks, codes, the token
endpoint, metadata. `internal/web` serves login and consent; `internal/mcpserver` accepts
access tokens. `internal/store` opens every private file through the XTS VFS.

**Tech Stack:** Go 1.26, modernc.org/sqlite 1.64.0 (`vfs/xts`), MCP Go SDK 1.9.1. No new
dependencies. html/template, one CSS file and one small script, all served by the app.

**Spec:** `docs/superpowers/specs/2026-12-22-discord-login-and-encryption-design.md`

## Global Constraints

- Nothing that serves a user gets more than their `accounts.Space`.
- The admin is shown no EVE data of others: no names, counts, health or call arguments.
- Client `eve-mcp`, no secret. Redirects only `http://localhost:<port>/callback` and
  `http://127.0.0.1:<port>/callback`. PKCE S256 and `resource` required.
- Codes: once, 1 minute. Access: 8 h. Refresh: 30 days from last use, replaced on use, reuse
  after 60 s ends the connection.
- Ended tokens, expired tokens and requests without a token never count towards a ban.
- Secrets never in the repo; test keys are made at run time.
- CSP stays `default-src 'self'` plus EVE's image server: no inline script or style.
- Text for people: plain English, sentence case, no jargon.

## Review Focus

- After a restore, clients hold tokens the database doesn't know: "log in again", no ban.
- Two Claude Code windows renew at the same moment: both keep working.
- The admin changes a member's Discord ID to another person's: old clients stop.
- "Disconnect everyone" while somebody is between Connect and the code exchange: that login fails.
- A character whose EVE login was revoked: the first page says so and offers the fix.

---

### Task 1: Encrypted storage (`internal/store`, `internal/secret`)

**Produces:** `secret.Derive(master [32]byte, purpose string) []byte` (HKDF, 32 bytes);
`store.OpenShared(path string, key []byte)`, `CreateUser(path, userID string, key []byte)`,
`OpenUser(path, userID string, key []byte)`; `store.OpenRef(path string) (*store.Ref, error)`
with the reference data methods that `Shared` had; `store.ErrKey` for a wrong key.

- [ ] Tests: `TestFiles_NothingReadable` (write names, labels, IDs; look through every file in
  the directory, a journal of an open transaction included), `TestOpen_WrongKey` (ErrKey, file
  unchanged), `TestOpen_TwoProcesses` stand-in with two handles; `journal_mode` is `delete`.
- [ ] Shared schema v3: `users` loses `client_id`, `token_hash`, gains `mcp_epoch`; `ref_*` move
  to `ref.sql`; new `connections` and `tokens`; `audit_log` loses `access_name`.
- [ ] Commit.

### Task 2: Connections (`internal/store/connections.go`, `internal/accounts/connections.go`)

**Produces:**
```go
type Tokens struct { Access, Refresh string; Expires time.Duration }
func (r *Registry) Connect(ctx, u User) (Tokens, string, error)      // string: connection ID; ErrEnded if u is outdated
func (r *Registry) Renew(ctx, refresh string) (Tokens, error)        // ErrEnded, ErrForged
func (r *Registry) Caller(ctx, access string) (User, string, error)  // ErrEnded, ErrForged
func (r *Registry) Connected(ctx, connID string) (bool, error)
func (r *Registry) TouchMCP(ctx, userID, connID, client string, at time.Time) error
func (r *Registry) EndConnection(ctx, connID string) error
func (r *Registry) Disconnect(ctx, userID string) error              // the admin too
func (r *Registry) DisconnectAll(ctx) error
func (r *Registry) NewCode() string; IsOurs(kind, token string) bool
func (s *Space) Connections(ctx) ([]store.Connection, error)
func (s *Space) Disconnect(ctx, connID string) error                 // own only
```
- [ ] Tests: lifetime of each token, rotation, grace, reuse, forged against ended, another
  user's connection cannot be ended through a Space, changed Discord ID ends them, removal ends
  them, Disconnect voids a `User` read before it.
- [ ] Commit.

### Task 3: Protocol (`internal/oauth`) and MCP (`internal/mcpserver`, `internal/security`)

- [ ] `oauth.Server`: `Parse(url.Values) (Request, error)`, `Grant(User, Request) redirect string`,
  `Token(w, r)`, `Revoke(w, r)`, `Metadata`, `ResourceMetadata`; `OnForged func(*http.Request)`.
- [ ] mcpserver takes a bearer token only; 401 with `resource_metadata`; the check after a call
  covers the connection. `security.AccessVerifier`, `Lockout`, `UserLockouts` go.
- [ ] Commit.

### Task 4: Panel login, consent, wiring (`internal/web`, `internal/config`, `cmd/eve-mcp`)

- [ ] `/oauth/authorize` (GET consent, POST Connect), `/oauth/token`, `/oauth/revoke`,
  `/.well-known/oauth-authorization-server`; login returns to a pending consent; no 2FA;
  own Disconnect; admin Disconnect for one and all. Config without `CF_ACCESS_*`.
- [ ] Isolation tests use logins. `go test ./...` green. Commit.

### Task 5: Backup and restore (`cmd/eve-mcp/backup.go`, `internal/accounts/backup.go`, `scripts/`, `deploy/`)
### Task 6: Interface (`internal/web/templates`, `static`, `health.go`, page data)
### Task 7: Documents (`README.md`, `docs/security`, `.env.example`, CI)

Each is briefed in full to the subagent that builds it.

### Task 8: Close

- [ ] Real Claude Code and Codex against the real program with a stand-in Discord and EVE.
- [ ] Screenshots of every page; container run from `deploy/compose.yml`; backup, wipe, restore.
- [ ] Vet, race, staticcheck, govulncheck, gitleaks. Fresh reviews: security and whole branch.
