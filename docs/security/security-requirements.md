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
| SEC-14 | These send an alert without secrets or tool results: ban, unknown origin, panel login (accepted, or refused for a stranger), local door opened or probed, MCP client connected, copied MCP login, MCP disconnected by the admin, the admin's own character added, removed or revoked, a character claimed twice, a user's file unusable or unknown, every action on the admin's pages, ban lifted, an action in the game approved (who, and for the admin which kind) | `TestAlerts_*`, `TestPanelActions_AlertedAndAudited`, `TestLogin_UserGetsASession`, `TestLogin_WhoIsRefused`, `TestRenew_CopiedToken`, `TestBans_UnknownOriginIsRefusedNotBanned`, `TestServe_BanAlertAndPrune`, `TestServe_AlertsAboutMembers`, `TestCallback_Claimed`, `TestOpen_CharacterClaimedByAnother`, `TestOpen_Reconciles`, `TestLocalDoor`; no test covers the alert for a probed local door |
| SEC-15 | `/mcp` rejects requests with an `Origin` header (403), bodies over 1 MiB (413), several calls in one request (400), and methods other than GET/POST/DELETE (405). It reads no body before it has checked the token | `TestMCP_RequestLimits`, `TestMCP_NoBatches`, `TestMCP_StrangersBodyUnread` |
| SEC-16 | Every MCP call by a user is audit-logged: time, listener, user, source IP, country, tool, outcome, response bytes; arguments kept, results not; 90-day retention. Of tools that act, and of calls to tools that do not exist, only the size and the kind of action are kept: what is written to whom never enters the shared file. No row, no answer. So are made-up tokens and refused users; a request without a token or with an ended one is not. Sensitive panel actions are logged first or refused | `TestAudit_*`, `TestConsent_NotGivenWithoutAuditRow`, `TestPanelActions_AlertedAndAudited`, `TestServe_BanAlertAndPrune`, `TestAudit_NothingOfActionsContent` |
| SEC-17 | 5 failures from one address (IPv6: /64) in 24 h ban it from both listeners until the admin lifts the ban, except the addresses of ChatGPT and Claude (SEC-18). Failures are a made-up MCP token or login code, an unknown Discord account and a made-up Discord code. Not failures: see SEC-87. Only a browser where the admin is already signed in still opens the panel from there | `TestBans_*`, `TestBan_FiveFailuresFromOneAddress`, `TestBan_StoreFailureRefuses`, `TestLogin_WhoIsRefused`, `TestAuth_WhatCounts`, `TestTokenEndpoint_Bans`, `TestBannedAddress_AdminSessionPasses` |
| SEC-18 | Both listeners serve only the US: another country bans the address at once, an unknown one is refused. The published addresses of ChatGPT and Claude are never banned and may come from any country, but only to the MCP listener and the panel's metadata, token and revocation endpoints | `TestBans_OutsideTheUSIsBannedOnSight`, `TestBans_UnknownOriginIsRefusedNotBanned`, `TestBan_OutsideTheUS`, `TestPublic_ForgedOriginRefused`, `TestPanel_OnlyFromTheUS`, `TestBans_Clouds`, `TestClouds_*`, `TestPublic_ChatGPTFromAbroad`, `TestPanel_ChatGPTFromAbroad` |

## MCP login (OAuth)

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-80 | There are three fixed clients, without a secret and without registration: `eve-mcp`, ChatGPT and Claude. A login of `eve-mcp` is only ever sent to `http://localhost:<port>/callback` or `http://127.0.0.1:<port>/callback`, one of the other two only to that service's one callback address. A code and a refresh token work only for the client they were made for. Any other request gets an error page and no redirect | `TestParse`, `TestParse_ClientsOnTheWeb`, `TestToken_ClientsOnTheWeb`, `TestConsent_NothingLeavesThisComputer`, `TestConsent_NamesTheWebClient`, `TestToken_WhoMayAsk` |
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
| SEC-20 | Only tools tagged `public` are served; a tool that needs an option (package `perms`: mail and contacts, location, corporation, actions) only to a user with a character that has it on, and only for such a character. All options start off; only the user can change them; turning one off deletes its data; location is never stored; an answer under way is withheld | `TestPublic_ToolSet`, `TestOption_TurnedOffDuringCall`, `TestNames_GoWithOptionsAndCharacters`, `TestOption_PerUser`, `TestHandler_PrivateToolsAreNotServed`, `TestCall_NeedsOptionAndScope`, `TestSetOptions_DeletesData`, `TestOptions_*`, `TestLocation_NeverStored` |
| SEC-21 | Player-controlled strings in results are stripped of control and zero-width characters and capped at 100 characters. Longer texts (mails, calendar events, applications) also lose their markup, show where links lead, keep their lines, are capped at 8000 characters and say who wrote them | `TestSanitize`, `TestSanitizeText*`, `TestToolOutput_Sanitized`, `TestSocial_Sanitized`, `TestCharacterTools_Sanitized` |
| SEC-22 | Tool descriptions state that results are game data, not instructions. Tools that do something in the game say to use them only for what the user asked for, and are marked as not read-only. "No tool performs outbound actions" is withdrawn: SEC-90 to SEC-97 stand in its place | `TestPublic_ToolSet`, `TestActionTools_SayNoWayToApprove` |
| SEC-23 | No MCP response contains refresh or access tokens, the secret key, or ETags. Only the token endpoint gives out tokens | `TestNoSecretsInResponses` (scans every tool's output in tests for seeded secret strings) |

## Actions in the game

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-90 | Over MCP only waypoints, opening windows and saving a fitting run at once. Everything else is only put down as waiting; nothing goes to EVE before the user approves it on the panel | `TestKinds`, `TestRequests_OnlyWait`, `TestDirectActions` |
| SEC-91 | Nothing over MCP can approve or reject, and no answer or description holds an address or ID to do it with. Deciding needs the user's panel session and the panel's own form, and does not exist on the local door | `TestActionTools_SayNoWayToApprove`, `TestRequests_OnlyWait`, `TestDecide_OnlyFromThePage`, `TestApprove_NotOnTheLocalDoor` |
| SEC-92 | The panel shows all of what will be sent, uncut and escaped: recipients by name, kind and EVE ID, the whole text, and warnings of groups, formatting codes and charges. What is shown and what is sent come from the same stored body; nothing else in the form or in EVE changes it | `TestApprovals_ShowsEverythingAsItIsSent`, `TestApprove_SendsWhatIsStored`, `TestKinds`, `TestLoad_Refuses` |
| SEC-93 | Text with invisible, control or direction-changing characters, piled-up accents or long empty stretches is refused, not cleaned, both when asked for and before it is sent | `TestText_RefusesWhatNobodySees`, `TestCheck_Refuses`, `TestRequests_Refused` |
| SEC-94 | An approved action runs once: with double clicks, several tabs, a restart or a failure. One that was cut short, or that EVE did not clearly answer, is shown as unknown and never tried again | `TestClaimAction_OnlyOneWins`, `TestApprove_OnceInParallel`, `TestApprove_NotSent`, `TestApprove_WhatEVESaid`, `TestRun_WhatBecameOfIt` |
| SEC-95 | An action is void after an hour and in a restored backup, also when it is approved from a page opened before. At approval the character still needs the option and EVE's permission; turning the option off deletes its actions. Another user's action looks like none | `TestActions_VoidAfterAnHour`, `TestRestore_NoActionWaits`, `TestActions_NeedTheOption`, `TestApprove_NotSent`, `TestDecide_ForeignLooksUnknown`, `TestIsolation_Actions`, `TestActions_OfHiddenCharacters` |
| SEC-96 | At most 20 actions wait and 60 run at once in an hour, per user. Every request and decision is audited; an approval that can't be is not carried out | `TestActions_Limits`, `TestRequests_AtMost20`, `TestDirectActions_AtMost60AnHour`, `TestApprove_NotSent`, `TestReject_OnRecord` |
| SEC-97 | Names become IDs only when they fit exactly and stand for one thing; EVE's own answer also has those with that ticker. No charge is ever agreed to | `TestRequests_Refused`, `TestKinds` |

## Users

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-70 | A user reaches only their own data, on the panel, through MCP and in the sync; asking for somebody else's answers the same as for something that doesn't exist | `TestIsolation_*`, `TestServe_TwoUsers`, `TestSource_CacheIsPerUser`, `TestWorker_OtherUsersCharacter`, `TestSpace_SwappedFiles` |
| SEC-71 | A character belongs to one user at a time | `TestClaim_OneOwner`, `TestAddCharacter_*`, `TestCallback_Claimed`, `TestOpen_CharacterClaimedByAnother` |
| SEC-72 | Suspending, removing or cutting off takes effect on the next request, withholds the answer of a call under way, stops a sync within about a second, and survives a restart. `eve-mcp cut-off` works without the panel | `TestStopped_DuringCall`, `TestWorker_StopsWhenStopped`, `TestSuspend_StopsAndRestoreRevives`, `TestCallback_SuspendedMeanwhile`, `TestRemove_*`, `TestCutOff_*` |
| SEC-73 | The panel, the alerts and the log show the admin neither members' characters, their number, their options or a lost EVE login, nor the arguments of their calls. A member's Discord account can't be changed, since the admin could put in one of their own | `TestAudit_HidesMembersArguments`, `TestAdmin_AddEditSuspendRemove`, `TestAdmin_NotToldOfMembersCharacters`, `TestAdmin_NotToldOfMembersOptions`, `TestLog_NamesNoCharacter`, `TestServe_AlertsAboutMembers` |
| SEC-74 | The admin's pages answer everybody else as if they did not exist | `TestAdmin_MembersGet404` |
| SEC-75 | The list of people shows the admin a member's name, Discord ID, status and last MCP use. It shows neither how many characters they have nor whether their data is up to date | `TestAdminPages_NothingOfMembersData`, `TestAdmin_NotToldOfMembersCharacters` |
| SEC-98 | Corporation data is only stored for, and shown to, a character that is in that corporation at that moment. When a character changes corporation, the old one's data is deleted in the same step; a fetch or an answer under way is thrown away | `TestCorporation_ChangeDuringFetch`, `TestCorp_ChangeDuringTool`, `TestSetAffiliation_OtherCorporationTakesDataAlong`, `TestAffiliation_NewCorporationDropsTheOldOnesData`, `TestCorp_IsolationOfUsers` |
| SEC-99 | One user can't use up what all share: 3 calls run at once per user and 8 in all, others wait; after 40 questions EVE refused in a minute, the user's tools ask EVE nothing more until it is over. The dashboard counts with the tools | `TestLimits_CallsAtOnce`, `TestLimits_SharedWithTheDashboard`, `TestLimits_Refusals` |
| SEC-100 | The dashboard sets routes at once, only for the signed-in user's own characters whose switch is on, by the panel's own form and not on the local door. It counts towards SEC-96's 60 an hour. It is audited before anything is sent, without where to; no alert. If one character in the form is not the user's, nobody is sent. Nor is anybody when a name is not exact: what fits is only listed. A place chosen by its ID has to be one whose name is stored; EVE is not asked about it | `TestDashboard_Route`, `TestDashboard_ChooseAPlace`, `TestDashboard_NotTheirs`, `TestDashboard_LocalDoor`, `TestDashboard_NoRecordNoRoute`, `TestRoute_*` |
| SEC-101 | The threat server and EVE-Scout get solar system IDs or nothing: no name, ID or token of a user or character. Their answers are public data and shared between users. Plain http is only for private addresses, which is checked again for the address a name stands for, and uses no proxy; redirects are not followed, answers are capped, and what does not answer or is incomplete counts as unknown | `TestLoad_Sources`, `TestPlainHTTP_PrivateOnly`, package `intel` |
| SEC-102 | Alerts are off until a user turns them on, and are made from that user's data alone. They go only to a webhook at `discord.com` or `discordapp.com` over https, without redirects and mentions. The webhook is stored encrypted, and never shown, logged or put into an error. A webhook removed while alerts are looked for gets none, and neither does a user who is stopped | `TestAlerts_Settings`, `TestAlerts_RemovedMeanwhile`, `TestSettings_AtTheSameTime`, `TestAlerts_IsolationOfUsers` |
| SEC-103 | Changing one's own goals and alerts over MCP runs at once, as it changes nothing in EVE. The audit log keeps only the size of what was sent | `TestSettings_NotAudited`, `TestPublic_ToolSet` |

## Platform

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-30 | cloudflared routes only `eve.<domain>` → the panel's port and `eve-mcp.<domain>` → the MCP port, both on 127.0.0.1, then `http_status:404`; no ports are forwarded | manual check at deploy, listed in README |
| SEC-31 | Cloudflare has a WAF rate limit of 120/min per address (or 20 per 10 s) on `/mcp`, `/login*` and `/oauth/*`, and a WAF rule blocking every country but the US on both hostnames, except on the paths for programs. It has no login of its own in front, and no bot challenge, which clients could not pass. The part about the Access application is withdrawn with SEC-10 | manual check at deploy, listed in README |
| SEC-32 | Container: distroless nonroot pinned by digest, read-only root fs, `cap_drop: ALL`, `no-new-privileges`, pids and memory limits | compose file review + `docker inspect` check in README |

## Secrets

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-40 | Logs never contain tokens, codes, the secret key or `Authorization` values | `TestLog_Redaction` (drives sign-in, refresh, MCP login and MCP calls, and searches the log), `TestLog_RedactsKeysAndValues`, `TestConnect_ThroughTheDiscordLogin` |
| SEC-41 | EVE refresh tokens are sealed with AES-256-GCM before storage, under a key of their user's derived from `EVE_MCP_SECRET_KEY`, which is never stored in a database | `TestCallback_StoresCharacterSealed`, `TestForUser_KeysDiffer`, `TestBox_*`, schema review |
| SEC-42 | A backup holds the shared database and every user's, still encrypted, in one `age`-encrypted file, and never `.env`; restoring checks the backup first and starts cut off. One member's damaged file spoils nobody else's backup | `TestBackupAndRestore_*`, `TestBackup_*`, `TestRestore_*`, `TestSwapIn_*`, `TestCopy_IsTheFile`, `scripts/restore_test.sh` |
| SEC-44 | Every file but EVE's public item list and ship data is encrypted as a whole with AES-256 (XTS), each under a key of its own derived from `EVE_MCP_SECRET_KEY`, journals included. A wrong key is refused and changes nothing | `TestFiles_NothingReadable`, `TestOpen_WrongKey`, `TestServe_TwoUsers` (searches every file after real use) |

## Repository and supply chain

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-50 | `.gitignore` excludes `.env*` (except `.env.example`), `*.db*`, `*.age` | file review |
| SEC-51 | gitleaks runs as a pre-commit hook and in CI; CI fails on findings | CI workflow |
| SEC-52 | CI runs `go vet`, `go test -race ./...`, `govulncheck ./...`, `staticcheck` on every push; actions pinned by SHA. A release image is built only after all of that passed, and only that job may write packages | CI and release workflows |
| SEC-53 | Base images pinned by digest. The tunnel follows `cloudflare/cloudflared:latest`, so that it gets fixes with every redeploy; dependency list limited as in the architecture doc | Dockerfile review |
| SEC-54 | The fitting engine runs in WebAssembly without imports, with 64 MiB and 5 seconds per calculation at most. CI builds it from pinned source and fails if it differs from the file in the repository. Its data is checked against the registry's SHA-512 and tried before use; after a failure the old data stays | `TestEngine_NoImports`, `TestUpdate_Keeps`, `TestCheck_AfterCrash`, the CI job `engine` |

## Accounts

| ID | Requirement | Test |
| --- | --- | --- |
| SEC-60 | Hardware-key 2FA on the owner's Cloudflare, GitHub, EVE (the account owning the developer app) and Discord accounts. The app can't check this. Notifications for Access policy changes are withdrawn with SEC-10 | owner checklist in README |
| SEC-61 | Withdrawn: there are no MCP or Access credentials to put into environment variables any more. The client gets its tokens from the browser login and keeps them itself | – |
