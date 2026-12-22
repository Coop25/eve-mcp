# Several users on one server: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Invited Discord users each get their own characters, MCP token and data, cut off from each other, with one admin who can stop any of them.

**Architecture:** One shared SQLite file (users, claims, audit, bans, reference data) and one file per user. A new package `accounts` is the only code that knows several users; everything that serves a user gets an `*accounts.Space`, which reaches that user's file and nothing else. State that cuts people off is read from the database on every request, so the command line and the panel work the same way.

**Tech Stack:** Go 1.26, modernc.org/sqlite, MCP Go SDK v1.9.1, standard library `crypto/hkdf`. No new dependencies.

**Spec:** `docs/superpowers/specs/2026-12-22-multi-user-design.md`

## Global Constraints

- `docs/security` wins over the spec and this plan. No real secrets in the repo; test keys are made at runtime.
- A user ID is 32 random hex characters made by the server and never read from a request.
- MCP tokens are stored as SHA-256 only and shown once.
- Error texts for a character of another user equal those for one that doesn't exist.
- No migration: a schema version 1 database stops the start and is left alone.
- US only; 5 failures in 24 h ban an address; 5 in 10 min lock for 15 min.
- Tasks 1–5 change types that packages above them use, so only the packages named in a task build and pass at its commit. The whole module is green from Task 6 on.

## Review Focus

- A user file is missing or damaged: that user gets an error, everybody else works, the server starts. (Task 2)
- `eve-mcp cut-off` runs while the server is busy: running syncs stop within about a second. (Tasks 2, 3)
- A member is suspended between EVE's sign-in page and the callback: nothing is stored and no claim stays behind. (Task 5)
- The admin edits a member to a Discord ID or client ID that is in use, or mistypes one: a clear message, nothing changed. (Tasks 2, 5)
- A member signs in again to a character they already have: works, keeps its label and data. (Task 2)

---

### Task 1: Split the storage

**Files:** modify `internal/store/*.go`; replace `schema.sql` by `shared.sql` and `user.sql`; create `internal/store/users.go`; modify `internal/secret/box.go`. Tests beside them.

**Produces:**
- `store.OpenShared(path string) (*Shared, error)`: audit, bans, reference data, settings, users, claims. `store.ErrOldSchema` for version 1; the new version is 2.
- `store.CreateUser(path, userID string) (*User, error)` fails if the file exists; `store.OpenUser(path, userID string) (*User, error)` fails if it is missing or records another ID. `*User` has the character, skill, queue, sync-state and settings methods.
- `(*User).Limit(l WriteLimit)` with `WriteAll`, `WriteTokens` (only `ReplaceRefreshToken`), `WriteNothing`; a refused write returns `ErrStopped`. It takes the write lock, so when it returns no earlier write is still running.
- `(*User).Hide(ids []int64)`: Get and List leave them out.
- `UserRow{ID, Name, DiscordID, ClientID string; Admin, Suspended, Removing bool; TokenHash []byte; Epoch int64; AddedAt, LastMCP time.Time; Characters int}`; on `*Shared`: `AddUser`, `UserBy(ctx, column UserKey, value)` with `ByID|ByDiscord|ByClient`, `ListUsers`, `EditUser`, `SetSuspended`, `SetRemoving`, `DeleteUser`, `SetTokenHash`, `TouchMCP`, `Claim(ctx, charID, userID) (added bool, err error)` (`ErrClaimed`), `Release`, `Claims(ctx, userID)`, `SetCutOff(ctx, bool)`, `CutOff(ctx)`. `ErrInUse{What string}` for a taken name, Discord ID or client ID.
- `AuditEntry.UserID`; `RecentAuditOf(ctx, userID, limit)`.
- `secret.ForUser(master [32]byte, userID string) (*Box, error)`: HKDF-SHA256, info `"eve-mcp user " + userID`.
- Suspend, edit and cut-off raise `Epoch` (cut-off: of members only).

- [ ] Tests first: `TestOpenShared_RefusesOldSchema`, `TestOpenUser_WrongOwner`, `TestOpenUser_Missing`, `TestLimit` (each mode against every writing method), `TestHide`, `TestUsers_UniqueKeys`, `TestUsers_EpochRises`, `TestClaim_OneOwner` (20 goroutines, two users, one wins), `TestCutOff_Persists`, `TestForUser_KeysDiffer` (sealed for A does not open for B). Existing tests move to the right type.
- [ ] See them fail, implement, `go test -race ./internal/store ./internal/secret` passes, commit.

### Task 2: The accounts package

**Files:** create `internal/accounts/registry.go`, `space.go`, `accountstest/accountstest.go`; tests.

**Produces:**
- `Open(ctx, Options{Dir string; Key [32]byte; AdminDiscordID, AdminClientID string; Revoke func(ctx, refreshToken string) error; Alert func(kind string, fields map[string]string); Log *slog.Logger}) (*Registry, error)`, `Close()`, `Shared() *store.Shared`.
- `type User = store.UserRow`. `ByDiscord`, `ByClient`, `Get` → `(User, bool, error)`; a user being removed is not found. `List`.
- `MayUsePanel(ctx, u User) (bool, error)`: not suspended, and not cut off unless admin. `MayUseMCP`: not suspended and not cut off.
- `Space(ctx, userID) (*Space, error)`; `Active(ctx) ([]*Space, error)`: spaces that may sync; it also stops the spaces of users who no longer may and revives those who may again.
- `Add(ctx, NewUser{Name, DiscordID, ClientID})`, `Edit(ctx, id, NewUser)`, `Suspend`, `Restore`, `Remove`, `CutOff(ctx, on bool)`. The admin can't be suspended, removed or edited: `ErrAdmin`. Bad input: `InputError`, whose text may be shown.
- `Space`: `UserID() string`, `Store *store.User`, `Box *secret.Box`, `Bind(ctx) (context.Context, context.CancelFunc)` (ends with the caller or when the user is stopped), `AddCharacter(ctx, store.Character) error` (`store.ErrClaimed`), `RemoveCharacter(ctx, id) error`, `NewToken(ctx) (string, error)`, `Activity(ctx, limit)`.
- `accountstest.New(t) *Fixture` with `Registry`, `Admin`, `A`, `B User`, `Dir`, and `Token(u)`.

- [ ] Tests first: `TestOpen_CreatesAdminOnce`, `TestOpen_AdminSettingsChange` (same ID and characters), `TestOpen_AdminClashesWithMember`, `TestAdd_Input` (table), `TestAddCharacter_Claimed` (nothing stored; freed after removal), `TestAddCharacter_Again`, `TestAddCharacter_FailedWriteFreesClaim`, `TestSuspend_StopsAndRestoreRevives` (bound context ends, only a refresh token can be written), `TestRemove_DeletesEverything` (grants revoked, files gone, claim free), `TestRemove_FinishedAtStart`, `TestCutOff_FromAnotherProcess` (set through a second `OpenShared`; `Active` stops the spaces), `TestOpen_Reconciles` (orphan file, missing file, stray claim, stolen claim), `TestSpace_ConcurrentOpen`.
- [ ] See them fail, implement, `go test -race ./internal/accounts/...`, commit.

### Task 3: Tokens and sync per user

**Files:** modify `internal/tokens/source.go`, `internal/syncer/worker.go`, `endpoints.go`; tests.

**Produces:** `tokens.New(r Refresher, now)`, `AccessToken(ctx, sp *accounts.Space, charID)`, `Forget(userID string, charID int64)`, `OnRevoked func(sp *accounts.Space, charID int64)`. `syncer.New(users Users, c, tok, now, logf)` with `Users interface{ Active(context.Context) ([]*accounts.Space, error) }`; `SyncNow(ctx, sp, charID)`, `EnsureFresh(ctx, sp, charID, endpoint)`. Keys hold user, character and endpoint. `tick` interleaves users: first due pair of each, then the second.

- [ ] Tests first: `TestSource_RefreshSurvivesSuspend` (new token stored) and `TestSource_NothingAfterRemove`; `TestWorker_TakesTurns` (user with 30 due pairs, user with 1: the second's request is among the first two), `TestWorker_StopsWhenSuspended` (suspend while ESI answers: no data and no sync state written), `TestWorker_OtherUsersCharacter` (`EnsureFresh` with a foreign ID: `store.ErrNotFound`, no request).
- [ ] See them fail, implement, `go test -race ./internal/tokens ./internal/syncer`, commit.

### Task 4: MCP per user

**Files:** modify `internal/security/access.go`, `lockout.go`, `audit.go`; `internal/mcpserver/*`; tests; create `internal/mcpserver/isolation_test.go`.

**Produces:** `security.NewAccessVerifier(teamDomain, aud, hc, now)`: any service token of that application, `Name` is its client ID, people are refused. `security.NewUserLockouts(now, onStart func(userID string))` with `Fail`, `Locked`, `Clear` by user ID. `mcpserver.Security` gains `Users *accounts.Registry`, `UserLockouts`. `mcpserver.Handler(ref RefData, f Fresher, sec)`; the tools are built for the space of each request.

Checks in order: lockout, request limits, Access JWT, user of the client ID, that user's lockout, token hash, `MayUseMCP`, the call, `MayUseMCP` again, audit, answer. Outcomes: `denied_access`, `denied_unknown_user`, `denied_bearer`, `denied_stopped`. Counting as in the spec's table. The per-user `public_location` setting is read per request.

- [ ] Tests first: `TestIsolation_Tools` (every tool the server lists, called as A with B's names, labels and IDs in every string argument; the answer has none of B's marked values and equals the one for an unknown name; fails for a tool without a case), `TestAuth_Pairings` (all service token × token pairs), `TestAuth_WhatCounts` (the spec's table), `TestStopped_DuringCall` (suspend, remove, cut-off while a tool runs: no data), `TestLockout_OneUserOnly`. Existing tests adapted.
- [ ] See them fail, implement, `go test -race ./internal/security ./internal/mcpserver`, commit.

### Task 5: Panel

**Files:** modify `internal/discord`, `internal/config`, `internal/web/*`; create `internal/web/admin.go`, `templates/admin.html`, `templates/activity.html`, `isolation_test.go`.

**Produces:** `discord.Identify(ctx, code, redirect) (User{ID string; MFA bool}, error)`, `ErrRejected` for a refused code. Config loses `CFAccessPanelAUD` and `PanelEmail`. `web.Deps` gains `Users *accounts.Registry`, `UserLockouts`; loses `Store`, `Box`, `Access`, `DiscordOwner`.

- Order: host → address (`Bans.Admit`; a signed-in admin passes from a banned US address) or LAN → origin → session.
- Routes come from one table with `for: anyone|user|admin` and `local: bool`. Handlers for users take `*accounts.Space` and have no registry. Admin routes answer a member 404.
- Sessions hold user ID and epoch and end when either no longer matches. The EVE state carries an HMAC under the session value.
- New: `GET /activity`, `POST /connect/token` (replaces reveal and rotate), `GET /admin`, `POST /admin/users`, `/admin/users/{id}/edit|suspend|restore|remove`, `POST /admin/cut-off`, `/admin/let-in`. Local door: admin only, without add, edit, remove, token, characters/add, callback.
- Audit page: arguments only of the admin's own rows and rows without a user.
- Copy: "This character can't be added. Ask the admin."; "Turn on two-factor authentication in Discord, then sign in again."; "This account is suspended."; "This Discord account may not use the panel."

- [ ] Tests first: `TestIsolation_Routes` (every route in the table as A with B's character IDs: no marked value, same as an unknown ID, B unchanged), `TestAdmin_MembersGet404`, `TestLogin_Refused` (unknown, no 2FA, suspended, rejected code, outage; which of them count), `TestLogin_NoSessionNoPage`, `TestSession_EndsOnSuspendEditCutOff`, `TestCallback_OtherSession`, `TestCallback_Claimed`, `TestCallback_SuspendedMeanwhile`, `TestAdmin_AddEditSuspendRemove`, `TestAdmin_InputErrors`, `TestAudit_HidesMembersArguments`, `TestAlerts_MembersWithoutCharacterNames`, `TestBannedAddress_AdminSessionPasses`, `TestLocalDoor_AdminOnly`, `TestToken_ShownOnce`. Existing tests adapted.
- [ ] See them fail, implement, `go test -race ./internal/discord ./internal/config ./internal/web`, commit.

### Task 6: Wire it up

**Files:** modify `cmd/eve-mcp/main.go`, `door.go`; create `cutoff.go`; tests.

**Produces:** `eve-mcp cut-off` (sets the flag; prints how to undo it). `serve` opens the registry instead of the store.

- [ ] Tests first: `TestServe_TwoUsers` (Discord login to MCP answer for admin and one member over real listeners with a fake ESI; each sees their own character only), `TestCutOff_WhileServing`, `TestCutOff_BeforeStart`; existing tests adapted, `TestLog_Redaction` with two users.
- [ ] See them fail, implement, full gate (vet, race tests, staticcheck, govulncheck, tidy, gofmt), commit.

### Task 7: Backup, deployment, documents

**Files:** `scripts/backup.sh`, `deploy/compose.yml`, `.env.example`, `README.md`, `docs/security/*`, the first design's note.

- [ ] Backup writes one `.tar.age` with the shared file and `users/*.db`; test by backing up, wiping and restoring two users in a container, then starting with a cut-off.
- [ ] README: Cloudflare setup without the panel application, rate limit on the login addresses, adding and removing a person, what the host can see, cut-off, restore.
- [ ] Security documents as listed in the spec, each requirement naming its test.
- [ ] Image builds, container smoke test, commit.

### Task 8: Prove it

- [ ] Mutants on a copy, each caught by a test: skip the second `MayUseMCP`; compare with any user's token; ignore the epoch; ignore 2FA; let members on admin routes; skip the claim; write in `WriteTokens` mode; one key for all users; count a suspended retry; skip the owner check on opening a file; show members' arguments.
- [ ] One fresh whole-branch review of this change; Critical and Important findings fixed test-first; gitleaks on the history.
