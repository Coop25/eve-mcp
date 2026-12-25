# eve-mcp security architecture

How the controls in `threat-model.md` are built. Requirements are numbered in
`security-requirements.md`; this document explains them.

## 1. Two listeners

The binary opens two HTTP listeners. They share the databases and nothing else. Both
are reached only through Cloudflare. The one exception is the local door (section 6),
which is shut unless opened by hand.

| Listener | Bind | Reached through | Who gets in | Serves |
| --- | --- | --- | --- | --- |
| Panel | `127.0.0.1:8090` | cloudflared, `https://eve.<domain>` | Users the admin added, by Discord login | Each user's pages, the admin's, the EVE callback, the login for MCP clients |
| MCP | `127.0.0.1:8091` | cloudflared, `https://eve-mcp.<domain>` | An access token from that login | `/mcp` with reviewed tools, and the document that says where to log in; every other path 404 |

- There is one login, Discord. Cloudflare Access stood in front of both listeners at first.
  The owner dropped it so that people have one login and nothing to copy. Cloudflare is
  still the tunnel, the US-only rule and the rate limit.
- The tunnel has two rules, `eve.<domain>` → `http://127.0.0.1:8090` and
  `eve-mcp.<domain>` → `http://127.0.0.1:8091`, then `http_status:404`. Swapped by
  mistake, each listener still refuses the other's credentials, and the panel also the
  other's `Host`.
- Another process on the home server can reach both ports, and can fake the headers
  Cloudflare sends. It still has no token for the one and no session for the other.

## 2. MCP: login and access

The app is a small OAuth 2.1 server, as the MCP specification of 2025-11-25 describes. The
panel's host serves login, consent, token and revocation. The MCP host serves `/mcp`.

### Logging in

1. The client calls `/mcp` without a token and gets 401 with the address of a document. That
   names the panel as the place to log in.
2. The client opens the browser at `/oauth/authorize`. The request must name a known
   client, PKCE with S256, this server as `resource`, and a redirect that belongs to that
   client (table below). Anything else gets an error page, never a redirect. So no other
   website can receive a login.
3. Whoever is not signed in goes through the Discord login and comes back to the same request.
4. The page asks whether to connect the client to this account, by name, and says when it is
   ChatGPT or Claude on the web. It always
   asks. Otherwise another program on the computer could connect itself unseen.
5. **Connect** sends a code to the client. The client redeems it at `/oauth/token` from its own
   program, not the browser, with the PKCE verifier.

There are three fixed clients without a secret, and no client registration: that would be one
more thing open to strangers. The last two IDs are addresses of documents (CIMD). The server
never fetches them; it has their redirects built in.

| Client | Client ID | Its logins go only to |
| --- | --- | --- |
| Claude Code, Codex | `eve-mcp` | `http://localhost:<port>/callback`, `http://127.0.0.1:<port>/callback` |
| ChatGPT | `https://chatgpt.com/oauth/client.json` | `https://chatgpt.com/connector_platform_oauth_redirect` |
| Claude on the web and phone | `https://claude.ai/oauth/mcp-oauth-client-metadata` | `https://claude.ai/api/mcp/auth_callback` |

A code and a refresh token work only for the client they were made for: the stored hash of a
refresh token includes the client ID, except for `eve-mcp`.

| | Lasts | Used again |
| --- | --- | --- |
| Code | 1 minute, once | Ends the connection the first use began |
| Access token | 8 hours | – |
| Refresh token | 30 days from its last use, replaced at each use | Within 60 seconds it works, since a client may run twice or lose the answer. Later, the connection ends and an alert goes out: somebody has a copy |

Tokens and codes are 32 random bytes plus a checksum keyed with a key derived from
`EVE_MCP_SECRET_KEY`. The database holds SHA-256 hashes of the tokens. Codes live in memory
only. The checksum tells a token of ours that has ended from a made-up one, even after a
restored backup.

### Each request

In this order:

1. The address: banned, or outside the US → 403, on any path (section 3).
2. The shape: an `Origin` header (no browser should ever call it), a body over 1 MiB, or
   anything but `POST`/`GET`/`DELETE` is rejected.
3. The access token. It is looked up on every request, and it alone settles whose data the
   request is about. None, expired or ended → 401 "log in". Made up → 401, and it counts
   towards a ban.
4. The user's state: suspended or cut off → 403.
5. The call runs on that user's space (section 7).
6. The user's state and the connection are read again, so nothing leaves for somebody stopped
   or disconnected during the call.
7. The audit row is written. Without it there is no answer.

### Ending a connection

| Who | Where | Effect |
| --- | --- | --- |
| The user | Connect → **Disconnect** | That client stops at its next request |
| The client | logging out, at `/oauth/revoke` | The same |
| The admin | **Disconnect MCP**, for one person or for everyone, the admin included | All of their clients stop at the next request, and logins under way come to nothing |
| The admin | Suspend, cut off | 403 until lifted; the login stays good for afterwards |
| The admin | Remove | The connections are gone |

## 3. Bans, rate limits, alerts

- Cloudflare WAF rate-limit rule on everything that answers before a login: `/mcp`, `/login*`
  and `/oauth/*`. 120 requests per minute per address, or 20 per 10 seconds.
- Cloudflare WAF custom rule: block both hostnames for every country but the US,
  except the paths for programs: `/mcp`, `/oauth/token`, `/oauth/revoke` and `/.well-known/*`.
  The app checks the country again, on every path.
- ChatGPT and Claude on the web call from servers of their own, ChatGPT's in many countries. The
  addresses OpenAI publishes (built in, and read again every day) and Anthropic's (built in) are
  let through from any country on the MCP listener and on the panel's paths for programs. On
  every other page they need to be in the US like anybody, so they never help a person in. They
  are never banned, since many people share them. A list that is broken, or has a network wider
  than a /16 (IPv6: /32), is ignored and the last one stays.
- Bans and the country check hold for both listeners.
- Address ban: 5 failures from one address within 24 hours ban it for good. A failure is a
  made-up MCP token or login code, a Discord account that is not a user, or a made-up Discord
  code. A successful sign-in or MCP call resets the count. An IPv6 ban covers the /64.
- These never count: a request without a token (every client begins that way), a token of ours
  that expired or was ended, and the right credentials of somebody suspended or cut off. Their
  clients keep trying by themselves and are no attackers.
- That depends on `EVE_MCP_SECRET_KEY`. After a new key the server can't recognise its old
  tokens, so they count as made up. Section 11 says what to do first.
- Country ban: a request from outside the US (`Cf-IPCountry`) bans its address for
  good, whatever credentials it carries. When Cloudflare gives no address or no country
  the request is refused and alerted on, but nobody is banned: a changed Cloudflare
  setting must not ban the owner.
- Bans answer 403, survive restarts, and are lifted only by the admin on the panel's Security
  page. A browser where the admin is already signed in works on the panel from a banned
  address. Signing in from one does not: before the login nobody can tell who it is.
- There is no lockout of the whole MCP endpoint any more. Any stranger could have triggered it.
- Alerts (Discord webhook in `ALERT_DISCORD_WEBHOOK`, required by the compose file):
  - `ip_banned`, `unknown_origin`
  - `mcp_login_copied`: a replaced refresh token was used again
  - `panel_login_denied`: a Discord account that is not a user, or a made-up code
  - `character_claimed`, `character_claim_conflict`: a user signed in with a character that
    another one has
  - `user_file_unusable`, `user_file_unknown`: a user's database can't be opened, or belongs
    to nobody
  - `backup_incomplete`: a backup lacks a member whose file is damaged or gone. Names them.
  - `local_door_opened`, `local_door_denied`
  - every sensitive panel action: `panel_login`, `mcp_connected`, `mcp_disconnected`,
    `mcp_disconnected_all`, `ip_unbanned`,
    `user_added`, `user_edited`, `user_suspended`, `user_restored`, `user_removed`, `cut_off`,
    `let_back_in`, `action_approved`
  - `character_added`, `character_removed`, `character_options`, `character_revoked`, for the admin's own
    characters only

  Those an attacker can cause at will are sent once per kind in 10 minutes, and the
  next one says how many were left out. Alerts never include tokens or tool results. About
  members they name the user, never the character.

## 4. What the public endpoint may return

- Only tools tagged `public` are served. Untagged ones are `private`: they don't exist
  on the listener.
- Tools about mail and contacts, location, the corporation and acting in the game each need
  an option: they are served only to a user with a character that has it on, and answer only
  for such characters. All options start off. The README lists every tool.
- Strings that other players control (names of characters, corporations, alliances,
  structures, fittings, items) are stripped of control characters and zero-width
  characters, and capped at 100 characters. Every tool description says its results
  are game data, not instructions.
- Responses never include tokens, the secret key, ETags or internal IDs other than
  EVE IDs.

## 5. Secrets and encryption

| Secret | Stored | Never |
| --- | --- | --- |
| `EVE_MCP_SECRET_KEY` | `.env` (mode 600), offline copy in the password manager | In the database, in backups, in git |
| EVE refresh tokens | In the user's encrypted file, sealed once more with AES-256-GCM under a key per user | Logged, returned by any endpoint, written unsealed |
| MCP access and refresh tokens | SHA-256 on the server; the client keeps the real ones, on the user's computer or, for ChatGPT and Claude on the web, on their servers | On a page, in logs, in clear in the database |
| Panel sessions | Hash in memory; a cookie in the browser | On disk |
| EVE and Discord client secrets, tunnel token, webhook | `.env` | Logged |

### Encryption at rest

- The shared file `eve-mcp.db` (people, connections, bans, audit log) and every user's file are
  encrypted as a whole with AES-256 in XTS mode, journals included. It is
  `modernc.org/sqlite/vfs/xts`, part of the SQLite library in use.
- Each file has a key of its own, derived from `EVE_MCP_SECRET_KEY` with HKDF. The sealed EVE
  tokens and the checksum of MCP tokens use other derived keys.
- Only `eve-items.db` and the ship data in `dogma/` are not encrypted. They are public.

What it protects: a stolen disk, a copied data folder, a backup in the wrong hands. Without
the key nobody can read a name, an ID or a time in them.

What it does not protect against:

- **Whoever has the key as well.** The server syncs in the background, so it holds the key
  while it runs. Somebody with full control of the server, or with `.env` and the files, can
  read everything. That includes the person who runs it.
- **Changes.** A file that was tampered with is not noticed as such. An attacker who can write
  the files can damage them or put an older copy back.
- **What shows from outside.** The number of files, their sizes and when they change. There is
  one file per user.
- **A lost key.** There is no way back in: everything is lost, backups included.

### Logs and backups

- The logger is a `slog` handler that redacts any attribute named like a secret, and any
  string that looks like a JWT, a bearer header, a 64-digit hex key, a webhook or a secret in
  a URL.
- The log names users by random ID and characters by EVE ID, for finding faults. Whoever can
  read the container's log sees those IDs.
- Backups: `eve-mcp backup` writes a tar of the files, still encrypted. The script encrypts that
  again with `age`, to a public key whose private half is offline. The secret key is backed up
  separately.
- A member whose file is damaged is left out, with an alert, and the script then deletes no old
  backup. Without the shared file or the admin's there is no backup at all.
- A restore is checked first and laid ready by the running app, and swapped in at the next
  start, cut off and with every MCP login ended. The replaced data stays in the volume as `before-restore-<time>` until
  somebody deletes it.

## 6. Panel

- The only login is Discord (`identify` scope only). The account must be one the admin
  added, not suspended or cut off. The app keeps no Discord token, and can't see how well the
  Discord account is protected.
- Sessions last 12 hours, live in memory only and use a `__Host-` cookie. Each holds the
  user and a counter that rises when the user is suspended, edited, cut off or removed;
  user and counter are checked on every request.
- One table lists every page with who it is for. Pages for users are handed that user's
  data and nothing that leads to another's. The admin's answer 404 to members.
- A sign-in at EVE works only in the panel session that started it, so nobody can slip a
  character into somebody else's account. One that authorizes a character again is good for that
  character only.
- Each character has an options page. Only its user reaches it; unknown options are refused.
- Sensitive actions are put in the audit log before they happen. If that fails, they
  don't happen.
- `Host` must equal the panel hostname; anything else 421.
- POSTs need `Origin` equal to the panel origin. `/oauth/token` and `/oauth/revoke` are for
  programs and refuse any `Origin`. Cookies are `Secure`, `HttpOnly`, `SameSite=Lax`.
- Headers on every page: `Content-Security-Policy: default-src 'self'; img-src 'self'
  https://images.evetech.net; frame-ancestors 'none'`, `X-Content-Type-Options:
  nosniff`, `Referrer-Policy: no-referrer`, `Strict-Transport-Security`.

### What the pages show

- Everybody: Overview (their characters), Approvals (what waits for them, and what became of
  earlier actions), Connect (their MCP clients) and Activity (their own
  calls).
- The admin also: People, Security and Server.
  - People: name, Discord ID, status and last MCP use.
  - Security: banned addresses, and the MCP calls and panel actions of the last 90 days with time,
    listener, user, source IP and country (`Cf-Connecting-IP`, `Cf-IPCountry`), tool, outcome
    and response size, 100 to a page. Arguments are stored; results are not.
  - Server: its state and the last backup.
- The admin is not shown members' characters, how many they have, whether their data is up to
  date, or the arguments of their calls. The admin is not shown either that a member added,
  authorized or removed a character or changed its options. No alert says so.

### Actions in the game

- A program puts an action down through MCP; it is a row in the user's own file, with the exact
  body to be sent. The page Approvals shows that body, and **Approve** sends it. The form holds
  only the action's ID, and that has to be one of the signed-in user's.
- States: waiting, then running, then done, failed or unknown; or rejected; or void after an hour.
  The move to running is one write that only one request can win, and it comes before anything is
  sent. No state leads back to waiting. A row still running after 2 minutes was cut short and is
  shown as unknown.
- EVE's clear refusals count as failed. A timeout, a broken connection or a server error counts as
  unknown, since the mail may be out.
- The body is checked when it is asked for and again before it is shown and sent.
- The audit log has that a mail was asked for and approved, not to whom or what it says. That
  stays in the user's file. Each new action deletes those older than 30 days.
- Not on the local door: it is plain HTTP.

### Local door

A second way in for when Cloudflare is down or misconfigured. Off unless
`LOCAL_PANEL_URL` is set, for example `http://192.168.1.10:47615`.

- Opened only by running `eve-mcp local-access` in the container, for 30 minutes.
  Nothing on the network opens it: an attacker could otherwise provoke it.
- Listens on that one private address. Serves LAN addresses only and refuses anything
  forwarded. The unusual port keeps it out of the way; it protects nothing.
- Same Discord login, for the admin only, with sessions of its own that end when the door shuts.
- Plain HTTP, so somebody on the LAN could read the traffic and take over the session
  while the door is open. MCP clients cannot be connected there, nor users
  added, edited or removed. Characters cannot be added either, since EVE sends sign-ins only
  to the normal address.
- Needs Discord, and so a working internet connection.

## 7. Users

- One SQLite file per user under `users/`, named by a random ID, with everything about
  their characters. Users, claims, MCP connections, bans and the audit log are in the
  shared `eve-mcp.db`. A query over one user's file can't return another's rows.
- Code that serves a user gets a *space*: that file, the key for its tokens, and nothing
  else. Only the package `accounts` knows more than one user. A file says whose it is and is
  refused under another name.
- A character belongs to one user. Somebody else signing in with it gets a refusal that
  doesn't say why, and the admin an alert.
- Suspending keeps the data and stops everything. Removing revokes the EVE tokens and
  deletes the file and the MCP connections; if that is interrupted, it is finished at the next
  start.
- **Cut off everyone** suspends all members and closes MCP for the admin too. It is a flag in
  the shared database, so `eve-mcp cut-off` works while the panel doesn't.

## 8. Host and container

- Image: distroless `static-debian12:nonroot`, pinned by digest, built with
  `CGO_ENABLED=0 -trimpath`.
- Compose: `read_only: true`, `tmpfs: /tmp`, `cap_drop: [ALL]`,
  `security_opt: [no-new-privileges:true]`, `pids_limit: 128`, memory limit 512 MiB,
  data volume the only writable path.
- `network_mode: host` for `eve-mcp-app` and `eve-mcp-tunnel`, so the app can bind loopback
  only. No container listens beyond loopback, except while the local door is open, and no port
  is forwarded.
- Whoever can use Docker on the server, Arcane included, can read `.env` and the key. Protect
  that login like the server itself.
- The home server runs unattended security updates; SSH is key-only.

## 9. Code and supply chain

- The GitHub repository is public, so nothing in it may be secret.
- `.gitignore` covers `.env*` except `.env.example`, `*.db*`, `*.age`.
- gitleaks as a pre-commit hook and a CI job; CI fails on any finding.
- CI on every push: `go vet`, `go test -race ./...`, `govulncheck ./...`,
  `staticcheck`, dependency review on PRs. Actions pinned by commit SHA.
- A version tag builds the image after the same checks and pushes it to
  `ghcr.io/coop25/eve-mcp`, with a record of how it was built (provenance). Only that job may
  write packages.
- Dependencies limited to: MCP Go SDK, `modernc.org/sqlite`, `ulikunitz/xz`,
  `golang.org/x/sync`, `tetratelabs/wazero` (runs the fitting engine). Adding one needs a line in the PR saying why.

- The fitting engine (`check_fit`, `find_modules`) is other people's Rust code: `esf-dogma-engine`, `esf-data` and
  `esf-format`, pinned with everything they need in `engine/Cargo.lock`. It runs as WebAssembly
  without imports, so it can neither read files or secrets nor reach the network, whatever is in
  it. It gets fits, skill levels and implants, and no names of characters. `engine.wasm` is in the
  repository; CI builds it again and fails if it differs.
- Its ship data comes from npm (`@eveshipfit/sde`) daily, is checked against the SHA-512 the
  registry gives and tried before use, and is kept in `/data/dogma`. It is public, like EVE's item
  list, so it is neither encrypted nor in a backup. Wrong data could at worst give wrong numbers.

## 10. Accounts and desktop

- Hardware-key 2FA (YubiKey) on the owner's Cloudflare, GitHub, EVE (the account that owns the
  developer application) and Discord accounts. Members are asked to protect their Discord
  account; the panel can't check it.
- Claude Code and Codex get their tokens through the browser and keep them on the computer.
  ChatGPT and Claude on the web keep theirs on OpenAI's and Anthropic's servers.
  Nothing is copied, and no secret goes into their configuration.
- Malware on that computer can take those tokens. They open that one user's data until
  somebody disconnects them.

## 11. If something leaks

0. Not sure what is going on: **Cut off everyone** on the People page, or
   `docker exec eve-mcp-app /eve-mcp cut-off` on the server.
1. **An MCP login or a computer:** the user presses Disconnect on the Connect page, or the admin
   Disconnect MCP. Then log in again from a clean computer.
2. **A Discord account:** suspend that member and disconnect their MCP clients. Restore them once
   they have the account back. If it is the admin's, stop the server with
   `docker stop eve-mcp-app` until the account is yours again: whoever has it could undo a
   cut-off. Stopping also ends every panel session. Afterwards disconnect MCP for everyone.
3. **EVE tokens:** revoke every character at
   <https://community.eveonline.com/support/third-party-applications/>
   and re-add them, which issues new refresh tokens.
4. **A backup or the data folder, without the key:** nothing can be read. Find out how it got
   out.
5. **`EVE_MCP_SECRET_KEY` or `.env`:** treat every EVE login as leaked, so do step 3. A new key
   can't open the old files. First have everybody log their clients out (`claude mcp logout eve`,
   `codex mcp logout eve`): under a new key their old tokens count as made up, and five tries ban
   their address. Then stop the server, delete the volume `eve-mcp-data`, set a new key, and add
   the users and characters again. Old backups stay readable for whoever has the old key: delete them. Replace the EVE and
   Discord client secrets, the tunnel token and the webhook too.
6. Read the audit log for what was accessed and from where. Do that before deleting anything.
