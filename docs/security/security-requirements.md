# eve-mcp security requirements

Each requirement is testable. Implementation plans cite these IDs, and a task that
touches the listed area isn't done until its test exists and passes. "Test" names the
test that proves it, or the manual check where automation isn't possible.

## Exposure

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-01 | Panel and MCP run on separate listeners; both bind loopback by default (`PANEL_LISTEN_ADDR` 127.0.0.1:8090, `MCP_LISTEN_ADDR` 127.0.0.1:8091) and neither accepts the other's credentials | `TestServe_TwoListeners` |
| SEC-02 | The public listener serves only `/mcp`; every other path is 404 with an empty body | `TestPublic_OnlyMCP` |
| SEC-03 | Panel and MCP have separate Access applications; equal AUD tags stop the app from starting | `TestLoad_PanelHasItsOwnAccessApplication` |
| SEC-04 | The panel answers only `Host` equal to the panel hostname (421 otherwise) | `TestPanel_HostCheck` |
| SEC-05 | SSO state is a 32-byte random value bound to an `HttpOnly`, `Secure`, `SameSite=Lax` cookie scoped to `/callback`; a mismatch stores nothing | `TestCallback_RejectsBadState` |
| SEC-06 | Every panel request carries a valid Access JWT: RS256, `aud` = `CF_ACCESS_PANEL_AUD`, `iss` as in SEC-10, unexpired, `email` = `PANEL_EMAIL`, no service token; else 403 | `TestAccess_Owner`, `TestPanel_OnlyTheOwner` |
| SEC-08 | Every panel page but the login needs a session from a Discord login as `DISCORD_OWNER_ID`, on top of SEC-06; sessions are random, server-side, last 12 h | `TestLogin_*`, `TestSessions_Expire` |
| SEC-09 | The local door is shut unless opened by command on the server, for at most 30 min; private address and LAN clients only, SEC-08 applies, and it neither reveals the bearer token nor adds characters | `TestLocalDoor`, `TestLocalDoor_Limits`, `TestLoad_LocalPanel` |

## Public MCP authentication

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-10 | Every public request carries a valid Cloudflare Access JWT: RS256, `aud` = `CF_ACCESS_AUD`, `iss` = `https://<CF_ACCESS_TEAM_DOMAIN>`, unexpired, `common_name` = `CF_ACCESS_CLIENT_ID`; else 403 | `TestAccess_*` table |
| SEC-11 | Every MCP request carries the bearer token, compared in constant time; else 401 | `TestHandler_RequiresBearer` |
| SEC-12 | Rotating the bearer token invalidates the old one on the next request | `TestHandler_RotationImmediate` |
| SEC-13 | 5 failed SEC-10/11 checks in 10 min on the public listener, spread over several addresses → 503 for 15 min; panel can clear it | `TestLockout_*` |
| SEC-14 | These send an alert without secrets or tool results: lockout start, ban, unknown origin, wrong bearer behind a valid Access JWT, panel request without the owner's login, panel login (accepted or refused), local door opened or probed, token reveal or rotation, character added, removed or revoked, ban or lockout lifted | `TestAlerts_*`, `TestAlert_WrongBearerBehindAccess`, `TestPanelActions_AlertedAndAudited`, `TestServe_LockoutAlertAndPrune` |
| SEC-15 | `/mcp` rejects requests with an `Origin` header (403), bodies over 1 MiB (413), and methods other than GET/POST/DELETE (405) | `TestMCP_RequestLimits` |
| SEC-16 | Every MCP call is audit-logged: time, listener, Access `common_name`, source IP, country, tool, outcome, response bytes; arguments kept, results not; 90-day retention. Sensitive panel actions are logged first or refused | `TestAudit_*`, `TestReveal_WithheldWithoutAuditRow` |
| SEC-17 | 5 failed SEC-06/10/11 checks from one address (IPv6: /64) in 24 h ban it from both listeners until the panel lifts the ban; the owner's login still opens the panel from there | `TestBans_*`, `TestPanel_FiveFailuresBan`, `TestBan_FiveFailuresFromOneAddress` |
| SEC-18 | Both listeners serve only the US: another country bans the address at once, an unknown one is refused | `TestBans_OutsideTheUS*`, `TestBan_OutsideTheUS`, `TestPublic_ForgedOriginRefused`, `TestPanel_OnlyFromTheUS` |

## Data exposure

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-20 | Only tools tagged `public` are served; location and current-ship tools only while setting `public_location` is on; untagged tools never | `TestPublic_ToolSet`, `TestHandler_PrivateToolsAreNotServed` |
| SEC-21 | Player-controlled strings in results are stripped of control and zero-width characters and capped at 100 characters | `TestSanitize_*` |
| SEC-22 | Tool descriptions state that results are game data, not instructions; no tool performs outbound actions | review checklist |
| SEC-23 | No response contains refresh or access tokens, the secret key, the bearer token, or ETags | `TestNoSecretsInResponses` (scans every tool's output in tests for seeded secret strings) |

## Platform

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-30 | cloudflared routes only `eve.<domain>` → `127.0.0.1:8090` and `eve-mcp.<domain>` → `127.0.0.1:8091`, then `http_status:404`; no ports are forwarded | manual check at deploy, listed in README |
| SEC-31 | Cloudflare Access app on `eve-mcp.<domain>` has exactly one Service Auth policy for one service token; the one on `eve.<domain>` exactly one Allow policy for one email with one login method; WAF rate limit 120/min on `/mcp` and a WAF rule blocking every country but the US on both | manual check at deploy, listed in README |
| SEC-32 | Container: distroless nonroot pinned by digest, read-only root fs, `cap_drop: ALL`, `no-new-privileges`, pids and memory limits | compose file review + `docker inspect` check in README |

## Secrets

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-40 | Logs never contain tokens, codes, the secret key, `Authorization` or `Cf-Access-*` values | `TestLog_Redaction` (drives SSO, refresh and MCP paths with a capturing handler) |
| SEC-41 | Refresh tokens are sealed with AES-256-GCM before storage; the key is never stored in the database | `TestCallback_StoresCharacterSealed`, schema review |
| SEC-42 | Backup script produces an `age`-encrypted file and never includes `.env` | `scripts/backup.sh` + README |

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
| SEC-60 | Hardware-key 2FA on Cloudflare, GitHub, the EVE account owning the developer app, the panel's Access login and Discord; Access policy-change notifications on | owner checklist in README |
| SEC-61 | MCP clients read the bearer and Access credentials from environment variables, never from committed or synced config | README setup steps |
