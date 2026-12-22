# eve-mcp security requirements

Each requirement is testable. Implementation plans cite these IDs, and a task that
touches the listed area isn't done until its test exists and passes. "Test" names the
test that proves it, or the manual check where automation isn't possible. A name
ending in `*` means every test that starts that way. Numbers are never reused: a requirement that no
longer holds stays, marked withdrawn.

## Exposure

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-01 | Panel and MCP run on separate listeners; both bind loopback by default (`PANEL_LISTEN_ADDR` 127.0.0.1:8090, `MCP_LISTEN_ADDR` 127.0.0.1:8091) and neither accepts the other's credentials | `TestServe_TwoListeners`, `TestLoad_Defaults`, `TestLoad_ListenersMustDiffer` |
| SEC-02 | The MCP listener serves only `/mcp` and the document that says where to log in for it (`/.well-known/oauth-protected-resource/mcp`); every other path is 404 with an empty body | `TestPublic_OnlyMCP`, `TestPublic_SaysWhereToLogIn` |
| SEC-03 | An MCP token opens nothing on the panel and a panel session nothing at `/mcp` | `TestServe_TwoListeners` |
| SEC-04 | The panel answers only `Host` equal to the panel hostname (421 otherwise) | `TestPanel_HostCheck` |
| SEC-05 | SSO state is a 32-byte random value plus an HMAC under the panel session that asked for it, bound to an `HttpOnly`, `Secure`, `SameSite=Lax` cookie scoped to `/callback`; a mismatch, or another session, stores nothing. A sign-in to authorize one character again also stores nothing for another | `TestAdd_StateCookie`, `TestCallback_RejectsBadState`, `TestCallback_OtherSession`, `TestAuthorize_OnlyThatCharacter` |
| SEC-06 | Withdrawn: the panel has no Access application any more; SEC-08 is its only login | – |
| SEC-08 | Every panel page but the login needs a session from a Discord login by a user who is not suspended or cut off; sessions are random, server-side, last 12 h, and end on the next request once the user is suspended, edited, removed or cut off. The metadata, token and revocation endpoints for MCP clients need no session, and give nothing without a code or token. Two-factor authentication at Discord is no longer required: the owner dropped it for a single, simple login | `TestLogin_NoSessionNoPage`, `TestLogin_UserGetsASession`, `TestLogin_Refused`, `TestLogin_WhoIsRefused`, `TestSession_*`, `TestSessions_Expire` |
| SEC-09 | The local door is shut unless opened by command on the server, for at most 30 min; private address and LAN clients only, the admin only, SEC-08 applies. It neither connects MCP clients nor adds or authorizes characters nor adds, edits or removes users | `TestLocalDoor`, `TestLocalDoor_Limits`, `TestLocalDoor_AdminOnly`, `TestOptions_LocalDoor`, `TestLoad_LocalPanel` |

## MCP authentication and abuse

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-10 | Withdrawn: there is no Cloudflare Access application or service token any more. The owner wanted one login, not two; SEC-11 stands alone | – |
| SEC-11 | Every MCP request carries an access token of this server that has not expired or been ended. The token alone decides whose data is served, nothing else in the request. Without one: 401, and where to log in | `TestAuth_WhoseData`, `TestAuth_WhatCounts`, `TestHandler_NeedsEveryCheck`, `TestLogin_WhoseTokenItIs` |
| SEC-12 | Withdrawn: nobody makes or copies an MCP token by hand any more. SEC-84 and SEC-86 say how tokens are replaced and ended | – |
| SEC-13 | Withdrawn: the lockout closed MCP after failures from several addresses. Without Access in front, any stranger could have closed it for everybody. Tokens can't be guessed, and SEC-17 stays | – |
| SEC-14 | These send an alert without secrets or tool results: ban, unknown origin, panel login (accepted, or refused for a stranger), local door opened or probed, MCP client connected, copied MCP login, MCP disconnected by the admin, the admin's own character added, removed or revoked, a character claimed twice, a user's file unusable or unknown, every action on the admin's pages, ban lifted | `TestAlerts_*`, `TestPanelActions_AlertedAndAudited`, `TestLogin_UserGetsASession`, `TestLogin_WhoIsRefused`, `TestRenew_CopiedToken`, `TestBans_UnknownOriginIsRefusedNotBanned`, `TestServe_BanAlertAndPrune`, `TestServe_AlertsAboutMembers`, `TestCallback_Claimed`, `TestOpen_CharacterClaimedByAnother`, `TestOpen_Reconciles`, `TestLocalDoor`; no test covers the alert for a probed local door |
| SEC-15 | `/mcp` rejects requests with an `Origin` header (403), bodies over 1 MiB (413), several calls in one request (400), and methods other than GET/POST/DELETE (405). It reads no body before it has checked the token | `TestMCP_RequestLimits`, `TestMCP_NoBatches`, `TestMCP_StrangersBodyUnread` |
| SEC-16 | Every MCP call by a user is audit-logged: time, listener, user, source IP, country, tool, outcome, response bytes; arguments kept, results not; 90-day retention. No row, no answer. So are made-up tokens and refused users; a request without a token or with an ended one is not. Sensitive panel actions are logged first or refused | `TestAudit_*`, `TestConsent_NotGivenWithoutAuditRow`, `TestPanelActions_AlertedAndAudited`, `TestServe_BanAlertAndPrune` |
| SEC-17 | 5 failures from one address (IPv6: /64) in 24 h ban it from both listeners until the admin lifts the ban. Failures are a made-up MCP token or login code, an unknown Discord account and a made-up Discord code. Not failures: see SEC-87. Only a browser where the admin is already signed in still opens the panel from there | `TestBans_*`, `TestBan_FiveFailuresFromOneAddress`, `TestBan_StoreFailureRefuses`, `TestLogin_WhoIsRefused`, `TestAuth_WhatCounts`, `TestTokenEndpoint_Bans`, `TestBannedAddress_AdminSessionPasses` |
| SEC-18 | Both listeners serve only the US: another country bans the address at once, an unknown one is refused | `TestBans_OutsideTheUSIsBannedOnSight`, `TestBans_UnknownOriginIsRefusedNotBanned`, `TestBan_OutsideTheUS`, `TestPublic_ForgedOriginRefused`, `TestPanel_OnlyFromTheUS` |

## MCP login (OAuth)

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-80 | There is one client, `eve-mcp`, without a secret and without registration. A login is only ever sent to `http://localhost:<port>/callback` or `http://127.0.0.1:<port>/callback`. Any other request gets an error page and no redirect | `TestParse`, `TestConsent_NothingLeavesThisComputer`, `TestToken_WhoMayAsk` |
| SEC-81 | PKCE with S256 and the `resource` of this server are required, when asking and when redeeming the code | `TestParse`, `TestToken_BadCode` |
| SEC-82 | A code works once, within one minute, for the request it was made for. Using it a second time ends the connection the first use began | `TestToken_BadCode`, `TestToken_CodeUsedTwiceEndsTheConnection` |
| SEC-83 | The person is always asked, by name, before a client is connected, also when already signed in; only **Connect** connects. A Discord login on the way leads back to that question and nowhere else | `TestConnect_ThroughTheDiscordLogin`, `TestConsent_Cancel`, `TestLogin_NextStaysHere` |
| SEC-84 | Access tokens last 8 h. Refresh tokens last 30 days from their last use and are replaced at each use. A replaced one used again after 60 s ends the connection and alerts | `TestLogin_Lifetimes`, `TestToken_CodeAndRenewal`, `TestRenew_TwoWindowsAtOnce`, `TestRenew_CopiedToken` |
| SEC-85 | Tokens and codes are 32 random bytes plus a keyed checksum. Tokens are stored as SHA-256 only, codes in memory only, and none is shown on a page | `TestServe_TwoUsers` (searches the files), `TestLogin_WhoseTokenItIs`, `TestConnectPage`; schema review of `shared.sql` |
| SEC-86 | Disconnecting, by the user or the admin, for one or for all, works on the next request, withholds the answer of a call under way, and voids a login that was agreed to but not finished. So does another `DISCORD_OWNER_ID` | `TestDisconnect`, `TestAdmin_Disconnect`, `TestStopped_DuringCall`, `TestToken_DisconnectedMeanwhile`, `TestRename_KeepsLogins_OtherAdminEndsThem`, `TestRevoke` |
| SEC-87 | What never counts towards a ban: a request without a token, an expired, ended or replaced token of this server, one from after a restored backup, and the right credentials of somebody suspended or cut off. This holds as long as `EVE_MCP_SECRET_KEY` stays the same | `TestAuth_WhatCounts`, `TestTokenEndpoint_Bans`, `TestLogin_FromAfterTheBackup`, `TestLogin_StoppedUser` |
| SEC-88 | A POST to the panel needs `Origin` equal to the panel's. The token and revocation endpoints are for programs and refuse any `Origin` instead. No other site can show the panel in a frame | `TestPost_CrossOriginRejected`, `TestToken_WhoMayAsk`, `TestPanel_SecurityHeaders` |

## Data exposure

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-20 | Only tools tagged `public` are served; a tool that needs an option (package `perms`: mail and contacts, location, corporation, actions) only to a user with a character that has it on, and only for such a character. All options start off; only the user can change them; turning one off deletes its data; location is never stored | `TestPublic_ToolSet`, `TestOption_PerUser`, `TestHandler_PrivateToolsAreNotServed`, `TestCall_NeedsOptionAndScope`, `TestSetOptions_DeletesData`, `TestOptions_*`, `TestLocation_NeverStored` |
| SEC-21 | Player-controlled strings in results are stripped of control and zero-width characters and capped at 100 characters. Longer texts (mails, calendar events, applications) also lose their markup, show where links lead, keep their lines, are capped at 8000 characters and say who wrote them | `TestSanitize`, `TestSanitizeText*`, `TestToolOutput_Sanitized`, `TestSocial_Sanitized`, `TestCharacterTools_Sanitized` |
| SEC-22 | Tool descriptions state that results are game data, not instructions; no tool performs outbound actions | review checklist |
| SEC-23 | No MCP response contains refresh or access tokens, the secret key, or ETags. Only the token endpoint gives out tokens | `TestNoSecretsInResponses` (scans every tool's output in tests for seeded secret strings) |

## Users

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-70 | A user reaches only their own data, on the panel, through MCP and in the sync; asking for somebody else's answers the same as for something that doesn't exist | `TestIsolation_*`, `TestServe_TwoUsers`, `TestSource_CacheIsPerUser`, `TestWorker_OtherUsersCharacter`, `TestSpace_SwappedFiles` |
| SEC-71 | A character belongs to one user at a time | `TestClaim_OneOwner`, `TestAddCharacter_*`, `TestCallback_Claimed`, `TestOpen_CharacterClaimedByAnother` |
| SEC-72 | Suspending, removing or cutting off takes effect on the next request, withholds the answer of a call under way, stops a sync within about a second, and survives a restart. `eve-mcp cut-off` works without the panel | `TestStopped_DuringCall`, `TestWorker_StopsWhenStopped`, `TestSuspend_StopsAndRestoreRevives`, `TestCallback_SuspendedMeanwhile`, `TestRemove_*`, `TestCutOff_*` |
| SEC-73 | The panel, the alerts and the log show the admin neither members' characters, their number, their options or a lost EVE login, nor the arguments of their calls. A member's Discord account can't be changed, since the admin could put in one of their own | `TestAudit_HidesMembersArguments`, `TestAdmin_AddEditSuspendRemove`, `TestAdmin_NotToldOfMembersCharacters`, `TestAdmin_NotToldOfMembersOptions`, `TestLog_NamesNoCharacter`, `TestServe_AlertsAboutMembers` |
| SEC-74 | The admin's pages answer everybody else as if they did not exist | `TestAdmin_MembersGet404` |
| SEC-75 | The list of people shows the admin a member's name, Discord ID, status and last MCP use. It shows neither how many characters they have nor whether their data is up to date | `TestAdminPages_NothingOfMembersData`, `TestAdmin_NotToldOfMembersCharacters` |

## Platform

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-30 | cloudflared routes only `eve.<domain>` → the panel's port and `eve-mcp.<domain>` → the MCP port, both on 127.0.0.1, then `http_status:404`; no ports are forwarded | manual check at deploy, listed in README |
| SEC-31 | Cloudflare has a WAF rate limit of 120/min per address (or 20 per 10 s) on `/mcp`, `/login*` and `/oauth/*`, and a WAF rule blocking every country but the US on both hostnames. It has no login of its own in front, and no bot challenge, which clients could not pass. The part about the Access application is withdrawn with SEC-10 | manual check at deploy, listed in README |
| SEC-32 | Container: distroless nonroot pinned by digest, read-only root fs, `cap_drop: ALL`, `no-new-privileges`, pids and memory limits | compose file review + `docker inspect` check in README |

## Secrets

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-40 | Logs never contain tokens, codes, the secret key or `Authorization` values | `TestLog_Redaction` (drives sign-in, refresh, MCP login and MCP calls, and searches the log), `TestLog_RedactsKeysAndValues`, `TestConnect_ThroughTheDiscordLogin` |
| SEC-41 | EVE refresh tokens are sealed with AES-256-GCM before storage, under a key of their user's derived from `EVE_MCP_SECRET_KEY`, which is never stored in a database | `TestCallback_StoresCharacterSealed`, `TestForUser_KeysDiffer`, `TestBox_*`, schema review |
| SEC-42 | A backup holds the shared database and every user's, still encrypted, in one `age`-encrypted file, and never `.env`; restoring checks the backup first and starts cut off. One member's damaged file spoils nobody else's backup | `TestBackupAndRestore_*`, `TestBackup_*`, `TestRestore_*`, `TestSwapIn_*`, `TestCopy_IsTheFile`, `scripts/restore_test.sh` |
| SEC-44 | Every file but EVE's public item list is encrypted as a whole with AES-256 (XTS), each under a key of its own derived from `EVE_MCP_SECRET_KEY`, journals included. A wrong key is refused and changes nothing | `TestFiles_NothingReadable`, `TestOpen_WrongKey`, `TestServe_TwoUsers` (searches every file after real use) |

## Repository and supply chain

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-50 | `.gitignore` excludes `.env*` (except `.env.example`), `*.db*`, `*.age` | file review |
| SEC-51 | gitleaks runs as a pre-commit hook and in CI; CI fails on findings | CI workflow |
| SEC-52 | CI runs `go vet`, `go test -race ./...`, `govulncheck ./...`, `staticcheck` on every push; actions pinned by SHA. A release image is built only after all of that passed, and only that job may write packages | CI and release workflows |
| SEC-53 | Base images pinned by digest. The tunnel follows `cloudflare/cloudflared:latest`, so that it gets fixes with every redeploy; dependency list limited as in the architecture doc | Dockerfile review |

## Accounts

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-60 | Hardware-key 2FA on the owner's Cloudflare, GitHub, EVE (the account owning the developer app) and Discord accounts. The app can't check this. Notifications for Access policy changes are withdrawn with SEC-10 | owner checklist in README |
| SEC-61 | Withdrawn: there are no MCP or Access credentials to put into environment variables any more. The client gets its tokens from the browser login and keeps them itself | – |
