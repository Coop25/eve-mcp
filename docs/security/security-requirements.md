# eve-mcp security requirements

Each requirement is testable. Implementation plans cite these IDs, and a task that
touches the listed area isn't done until its test exists and passes. "Test" names the
test that proves it, or the manual check where automation isn't possible.

## Exposure

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-01 | Panel and MCP run on separate listeners; both bind loopback by default (`PANEL_LISTEN_ADDR` 127.0.0.1:8090, `MCP_LISTEN_ADDR` 127.0.0.1:8091) and neither accepts the other's credentials | `TestServe_TwoListeners` |
| SEC-02 | The public listener serves only `/mcp`; every other path is 404 with an empty body | `TestPublic_OnlyMCP` |
| SEC-03 | An MCP service token opens nothing on the panel and a panel session nothing at `/mcp` | `TestServe_TwoListeners` |
| SEC-04 | The panel answers only `Host` equal to the panel hostname (421 otherwise) | `TestPanel_HostCheck` |
| SEC-05 | SSO state is a 32-byte random value plus an HMAC under the panel session that asked for it, bound to an `HttpOnly`, `Secure`, `SameSite=Lax` cookie scoped to `/callback`; a mismatch, or another session, stores nothing | `TestCallback_RejectsBadState`, `TestCallback_OtherSession` |
| SEC-06 | Withdrawn: the panel has no Access application any more; SEC-08 is its only login | – |
| SEC-08 | Every panel page but the login needs a session from a Discord login by a user who is not suspended or cut off and has two-factor authentication on there; sessions are random, server-side, last 12 h, and end on the next request once the user is suspended, edited, removed or cut off | `TestLogin_*`, `TestSession_*`, `TestSessions_Expire` |
| SEC-09 | The local door is shut unless opened by command on the server, for at most 30 min; private address and LAN clients only, the admin only, SEC-08 applies, and it neither makes MCP tokens nor adds characters nor adds, edits or removes users | `TestLocalDoor`, `TestLocalDoor_Limits`, `TestLocalDoor_AdminOnly`, `TestLoad_LocalPanel` |

## Public MCP authentication

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-10 | Every public request carries a valid Cloudflare Access JWT: RS256, `aud` = `CF_ACCESS_AUD`, `iss` = `https://<CF_ACCESS_TEAM_DOMAIN>`, unexpired, `common_name` = the client ID of a user who is not suspended or cut off; else 403 | `TestAccess_*`, `TestAuth_*` |
| SEC-11 | Every MCP request carries the MCP token of the user SEC-10 named, compared in constant time; another user's is as wrong as none; else 401. Tokens are stored as SHA-256 only and shown once | `TestHandler_RequiresBearer`, `TestAuth_Pairings`, `TestToken_ShownOnce` |
| SEC-12 | A new MCP token invalidates the user's old one on the next request | `TestHandler_RotationImmediate` |
| SEC-13 | 5 failed checks in 10 min, spread over several addresses → 503 for 15 min: for everybody when no valid Access JWT came with them, for one user when their service token did. Users clear their own on the panel, the admin also the one for everybody | `TestLockout_*`, `TestUserLockouts`, `TestAuth_WhatCounts` |
| SEC-14 | These send an alert without secrets or tool results: lockout start, ban, unknown origin, wrong MCP token behind a valid Access JWT, unknown service token, panel login (accepted, or refused for a stranger), local door opened or probed, MCP token made, character added, removed, revoked or claimed twice, every action on the Admin page, ban or lockout lifted | `TestAlerts_*`, `TestAlert_WrongBearerBehindAccess`, `TestPanelActions_AlertedAndAudited`, `TestServe_LockoutAlertAndPrune`, `TestServe_AlertsAboutMembers` |
| SEC-15 | `/mcp` rejects requests with an `Origin` header (403), bodies over 1 MiB (413), and methods other than GET/POST/DELETE (405) | `TestMCP_RequestLimits` |
| SEC-16 | Every MCP call is audit-logged: time, listener, user, service token, source IP, country, tool, outcome, response bytes; arguments kept, results not; 90-day retention. Sensitive panel actions are logged first or refused | `TestAudit_*`, `TestToken_NotMadeWithoutAuditRow` |
| SEC-17 | 5 failures from one address (IPv6: /64) in 24 h ban it from both listeners until the admin lifts the ban. Failures are a missing or wrong SEC-10/11 credential, an unknown Discord account and a made-up code; not the right credentials of somebody suspended or cut off, nor a sign-in without two-factor authentication. Only a browser where the admin is already signed in still opens the panel from there | `TestBans_*`, `TestBan_FiveFailuresFromOneAddress`, `TestLogin_WhoIsRefused`, `TestAuth_WhatCounts`, `TestBannedAddress_AdminSessionPasses` |
| SEC-18 | Both listeners serve only the US: another country bans the address at once, an unknown one is refused | `TestBans_OutsideTheUS*`, `TestBan_OutsideTheUS`, `TestPublic_ForgedOriginRefused`, `TestPanel_OnlyFromTheUS` |

## Data exposure

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-20 | Only tools tagged `public` are served; location and current-ship tools only while that user's setting `public_location` is on; untagged tools never | `TestPublic_ToolSet`, `TestLocation_PerUser`, `TestHandler_PrivateToolsAreNotServed` |
| SEC-21 | Player-controlled strings in results are stripped of control and zero-width characters and capped at 100 characters | `TestSanitize`, `TestToolOutput_Sanitized` |
| SEC-22 | Tool descriptions state that results are game data, not instructions; no tool performs outbound actions | review checklist |
| SEC-23 | No response contains refresh or access tokens, the secret key, the MCP token, or ETags | `TestNoSecretsInResponses` (scans every tool's output in tests for seeded secret strings) |

## Users

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-70 | A user reaches only their own data, on the panel, through MCP and in the sync; asking for somebody else's answers the same as for something that doesn't exist | `TestIsolation_*`, `TestServe_TwoUsers`, `TestSource_CacheIsPerUser`, `TestWorker_OtherUsersCharacter`, `TestSpace_SwappedFiles` |
| SEC-71 | A character belongs to one user at a time | `TestClaim_OneOwner`, `TestAddCharacter_*`, `TestCallback_Claimed`, `TestOpen_CharacterClaimedByAnother` |
| SEC-72 | Suspending, removing or cutting off takes effect on the next request, withholds the answer of a call under way, stops a sync within about a second, and survives a restart. `eve-mcp cut-off` works without the panel | `TestStopped_DuringCall`, `TestWorker_StopsWhenStopped`, `TestSuspend_StopsAndRestoreRevives`, `TestCallback_SuspendedMeanwhile`, `TestRemove_*`, `TestCutOff_*` |
| SEC-73 | The panel and the alerts show the admin neither members' characters nor the arguments of their calls | `TestAudit_HidesMembersArguments`, `TestAlerts_MembersWithoutCharacterNames`, `TestServe_AlertsAboutMembers` |
| SEC-74 | The admin's pages answer everybody else as if they did not exist | `TestAdmin_MembersGet404` |

## Platform

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-30 | cloudflared routes only `eve.<domain>` → `127.0.0.1:8090` and `eve-mcp.<domain>` → `127.0.0.1:8091`, then `http_status:404`; no ports are forwarded | manual check at deploy, listed in README |
| SEC-31 | Cloudflare Access app on `eve-mcp.<domain>` has exactly one Service Auth policy naming one service token per user; WAF rate limit 120/min on `/mcp` and the panel's `/login`, and a WAF rule blocking every country but the US on both hostnames | manual check at deploy, listed in README |
| SEC-32 | Container: distroless nonroot pinned by digest, read-only root fs, `cap_drop: ALL`, `no-new-privileges`, pids and memory limits | compose file review + `docker inspect` check in README |

## Secrets

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-40 | Logs never contain tokens, codes, the secret key, `Authorization` or `Cf-Access-*` values | `TestLog_Redaction` (drives SSO, refresh and MCP paths with a capturing handler) |
| SEC-41 | Refresh tokens are sealed with AES-256-GCM before storage, under a key of their user's derived from `EVE_MCP_SECRET_KEY`, which is never stored in a database | `TestCallback_StoresCharacterSealed`, `TestForUser_KeysDiffer`, schema review |
| SEC-42 | Backup script puts the shared database and every user's into one `age`-encrypted file and never includes `.env`; restoring checks the backup first and starts cut off | `scripts/restore_test.sh` |

## Repository and supply chain

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-50 | `.gitignore` excludes `.env*` (except `.env.example`), `*.db*`, `*.age` | file review |
| SEC-51 | gitleaks runs as a pre-commit hook and in CI; CI fails on findings | CI workflow |
| SEC-52 | CI runs `go vet`, `go test -race ./...`, `govulncheck ./...`, `staticcheck` on every push; actions pinned by SHA | CI workflow |
| SEC-53 | Base images pinned by digest; dependency list limited as in the architecture doc | Dockerfile review |

## Accounts

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-60 | Hardware-key 2FA on Cloudflare, GitHub, the EVE account owning the developer app, and Discord; Access policy-change notifications on | owner checklist in README |
| SEC-61 | MCP clients read the bearer and Access credentials from environment variables, never from committed or synced config | README setup steps |
