# eve-mcp security architecture

How the controls in `threat-model.md` are built. Requirements are numbered in
`security-requirements.md`; this document explains them.

## 1. Two listeners

The binary opens two HTTP listeners. They share the databases and nothing else. Both
are reached only through Cloudflare. The one exception is the local door (section 6),
which is shut unless opened by hand.

| Listener | Bind | Reached through | Who gets in | Serves |
| --- | --- | --- | --- | --- |
| Panel | `127.0.0.1:8090` | cloudflared, `https://eve.<domain>` | Users the admin added, by Discord login | Each user's pages, the admin's, SSO callback |
| MCP | `127.0.0.1:8091` | cloudflared, `https://eve-mcp.<domain>` | A user's service token plus the same user's MCP token | `/mcp` with reviewed tools; every other path 404 |

- Only the MCP hostname has an Access application. The panel had one too; the owner dropped
  it for the Discord login alone when members came in.
- The tunnel has two rules, `eve.<domain>` → `http://127.0.0.1:8090` and
  `eve-mcp.<domain>` → `http://127.0.0.1:8091`, then `http_status:404`. Swapped by
  mistake, each listener still refuses the other's credentials, and the panel also the
  other's `Host`.
- Another process on the home server can reach both ports but has no Access JWT for the
  one and no session for the other.

## 2. MCP: three independent checks, in this order

1. **Cloudflare Access** (edge). A self-hosted Access application on
   `eve-mcp.<domain>` with a single policy, action **Service Auth**, naming one service
   token per user. No identity-provider login, no bypass rules. Cloudflare drops
   everything else before it reaches the home server.
2. **Access JWT check** (app). Cloudflare adds `Cf-Access-Jwt-Assertion`. The app
   verifies the RS256 signature against
   `https://<team>.cloudflareaccess.com/cdn-cgi/access/certs` (cached, re-fetched on
   unknown `kid`), `aud` equal to the application's AUD tag, `iss` equal to the team
   URL, `exp` in the future, and `common_name`, which must be the client ID of a user. That
   settles whose data the request can be about; nothing in the request itself can. Missing or invalid → 403. This stops anything that reaches port 8091
   without going through Access.
3. **App bearer token**. `Authorization: Bearer <token>`, its SHA-256 compared in
   constant time with that user's. Another user's token is as wrong as none. A new token
   made on the panel applies on the next request.

Then the user's state decides: suspended or cut off means 403. It is read again after the
tool has run, so nothing leaves for somebody stopped during the call.

Before any of those, the listener rejects every request, on any path, from a banned
address or from outside the US (section 3). It also rejects a request with an `Origin`
header (no browser should ever call it), a body over 1 MiB, and anything but
`POST`/`GET`/`DELETE` on `/mcp`.

## 3. Lockout, rate limits, alerts

- Cloudflare WAF rate-limit rule on `eve-mcp.<domain>/mcp`: 120 requests per minute, and
  the same on the panel's `/login`.
- Cloudflare WAF custom rule: block both hostnames for every country but the US.
  The app checks the same thing again.
- Bans and the country check hold for both listeners.
- Address ban: 5 failed checks (step 2 or 3, or the panel login) from one address
  within 24 hours ban it for good. A successful sign-in resets its count. An IPv6 ban covers the /64.
- Country ban: a request from outside the US (`Cf-IPCountry`) bans its address for
  good, whatever credentials it carries. When Cloudflare gives no address or no country
  the request is refused and alerted on, but nobody is banned: a changed Cloudflare
  setting must not ban the owner.
- Bans answer 403, survive restarts, and are lifted only on the panel's Audit page.
  A browser where the admin is already signed in works on the panel from a banned
  address. Signing in from one does not: before the login nobody can tell who it is.
- Right credentials of somebody suspended or cut off never count, so their client is not
  banned for retrying.
- App lockout, for failures spread over several addresses: 5 failed checks within 10
  minutes → 503 for 15 minutes. Without a valid Access JWT that is for everybody; with
  one, only for the user it names, so a member can't lock out the others. A failure
  that bans its address does not count. The panel shows the lockout with a **Clear**
  button.
- Alerts (Discord webhook in `ALERT_DISCORD_WEBHOOK`, required by the compose file):
  - `wrong_bearer`: Access let the caller in but the bearer token was wrong, so the
    service token is probably stolen
  - `ip_banned`, `lockout_started`, `unknown_origin`
  - `unknown_service_token`: Access let in a service token that belongs to no user, so its
    policy is too wide or somebody removed still has theirs
  - `user_lockout_started`: one user's MCP is locked
  - `panel_login_denied`: a Discord account that is not a user, or a made-up code
  - `character_claimed`, `character_claim_conflict`: a user signed in with a character that
    another one has
  - `user_file_unusable`, `user_file_unknown`: a user's database can't be opened, or belongs
    to nobody
  - `local_door_opened`, `local_door_denied`
  - every sensitive panel action: `panel_login`, `token_created`,
    `character_added`, `character_removed`, `ip_unbanned`, `lockout_cleared`, `user_added`,
    `user_edited`, `user_suspended`, `user_restored`, `user_removed`, `cut_off`,
    `let_back_in`
  - `character_revoked`

  Those an attacker can cause at will are sent once per kind in 10 minutes, and the
  next one says how many were left out. Alerts never include tokens or tool results. About
  members they name the user, never the character.

## 4. What the public endpoint may return

- Only tools tagged `public` are served. Untagged ones are `private`: they don't exist
  on the listener.
- Milestone 1 tools (`list_characters`, `get_skills`, `get_skill_queue`, `can_fly`)
  are `public`. Tools returning live location or current ship are tagged `location`:
  served only with the user's own setting `public_location`. It is off, and nothing in the app
  turns it on yet.
- Strings that other players control (names of characters, corporations, alliances,
  structures, fittings, items) are stripped of control characters and zero-width
  characters, and capped at 100 characters. Every tool description says its results
  are game data, not instructions.
- Responses never include tokens, the secret key, ETags or internal IDs other than
  EVE IDs.

## 5. Secrets

| Secret | Stored | Never |
| --- | --- | --- |
| Refresh tokens | SQLite, AES-256-GCM, a key per user derived from `EVE_MCP_SECRET_KEY` (HKDF) | Logged, returned by any endpoint, written unsealed |
| `EVE_MCP_SECRET_KEY` | `.env` (mode 600), offline copy in the password manager | In the database, in backups, in git |
| MCP tokens | SHA-256 only, shown once when made | In logs, in URLs, in clear in the database |
| Access service tokens | Cloudflare, and each user's desktop env vars; the app knows only the client ID | In config files that get synced or committed |
| EVE and Discord client secrets | `.env` | Logged |

- The logger is a `slog` handler that redacts any attribute named like a secret and
  any string matching a JWT or a 64-hex token.
- Backups: nightly `sqlite3 .backup` of every database → one archive, `age`-encrypted to a public key whose private
  half is offline. The secret key is backed up separately.

## 6. Panel

- The only login is Discord (`identify` scope only). The account must be one the admin
  added, not suspended or cut off, and have two-factor authentication on. The app keeps no
  Discord token.
- Sessions last 12 hours, live in memory only and use a `__Host-` cookie. Each holds the
  user and a counter that rises when the user is suspended, edited, cut off or removed;
  user and counter are checked on every request.
- One table lists every page with who it is for. Pages for users are handed that user's
  data and nothing that leads to another's. The admin's answer 404 to members.
- A sign-in at EVE works only in the panel session that started it, so nobody can slip a
  character into somebody else's account.
- Sensitive actions are put in the audit log before they happen. If that fails, they
  don't happen.
- `Host` must equal the panel hostname; anything else 421.
- POSTs need `Origin` equal to the panel origin; cookies `Secure`, `HttpOnly`,
  `SameSite=Lax`.
- Headers on every page: `Content-Security-Policy: default-src 'self'; img-src 'self'
  https://images.evetech.net; frame-ancestors 'none'`, `X-Content-Type-Options:
  nosniff`, `Referrer-Policy: no-referrer`, `Strict-Transport-Security`.
- Audit page: banned addresses, and the last 1,000 MCP calls and panel actions with
  time, listener, user, service token, source IP and country (`Cf-Connecting-IP`,
  `Cf-IPCountry`), tool, outcome, response size.
  Arguments are stored; results are not. Kept 90 days. The admin alone sees this page,
  without the arguments of members' calls. Everybody sees their own calls under Activity.

### Local door

A second way in for when Cloudflare is down or misconfigured. Off unless
`LOCAL_PANEL_URL` is set, for example `http://192.168.1.10:47615`.

- Opened only by running `eve-mcp local-access` in the container, for 30 minutes.
  Nothing on the network opens it, a lockout included: an attacker could otherwise cause
  the lockout to get the door.
- Listens on that one private address. Serves LAN addresses only and refuses anything
  forwarded. The unusual port keeps it out of the way; it protects nothing.
- Same Discord login, for the admin only, with sessions of its own that end when the door shuts.
- Plain HTTP, so somebody on the LAN could read the traffic and take over the session
  while the door is open. MCP tokens cannot be made there, nor users
  added, edited or removed. Characters cannot be added either, since EVE sends sign-ins only to the normal address.
- Needs Discord, and so a working internet connection.

## 7. Users

- One SQLite file per user under `users/`, named by a random ID, with everything about
  their characters. Users, claims, bans, audit log and EVE's reference data are in the
  shared `eve-mcp.db`. A query over one user's file can't return another's rows.
- Code that serves a user gets a *space*: that file, the key for its tokens, and nothing
  else. Only the package `accounts` knows more than one user. A file says whose it is and is
  refused under another name.
- A character belongs to one user. Somebody else signing in with it gets a refusal that
  doesn't say why, and the admin an alert.
- Suspending keeps the data and stops everything. Removing revokes the EVE tokens and
  deletes the file; if that is interrupted, it is finished at the next start.
- **Cut off everyone** suspends all members and closes MCP for the admin too. It is a flag in
  the shared database, so `eve-mcp cut-off` works while the panel doesn't, and before a
  restored backup is started.

## 8. Host and container

- Image: distroless `static-debian12:nonroot`, pinned by digest, built with
  `CGO_ENABLED=0 -trimpath`.
- Compose: `read_only: true`, `tmpfs: /tmp`, `cap_drop: [ALL]`,
  `security_opt: [no-new-privileges:true]`, `pids_limit: 128`, memory limit 512 MiB,
  data volume the only writable path.
- `network_mode: host` for app and cloudflared, so the app can bind loopback only. No
  container listens beyond loopback, except while the local door is open, and no port is
  forwarded.
- The home server runs unattended security updates; SSH is key-only.

## 9. Code and supply chain

- Private GitHub repository.
- `.gitignore` covers `.env*` except `.env.example`, `*.db*`, `*.age`.
- gitleaks as a pre-commit hook and a CI job; CI fails on any finding.
- CI on every push: `go vet`, `go test -race ./...`, `govulncheck ./...`,
  `staticcheck`, dependency review on PRs. Actions pinned by commit SHA.
- Dependencies limited to: MCP Go SDK, `modernc.org/sqlite`, `ulikunitz/xz`,
  `golang.org/x/sync`. Adding one needs a line in the PR saying why.

## 10. Accounts and desktop

- Hardware-key 2FA (YubiKey) on Cloudflare, GitHub, the EVE account that owns the
  developer application, and Discord. Members need Discord's two-factor authentication;
  the panel refuses them without.
- Cloudflare notification for Access policy changes, to email.
- Claude Code: `claude mcp add --transport http eve https://eve-mcp.<domain>/mcp
  --header "Authorization: Bearer ${EVE_MCP_TOKEN}" --header
  "CF-Access-Client-Id: ${EVE_CF_ID}" --header "CF-Access-Client-Secret:
  ${EVE_CF_SECRET}"`, with the three values in user environment variables. Codex:
  `bearer_token_env_var` plus `env_http_headers` for the two Access headers (check
  the current Codex docs for the exact key names before setup).

## 11. If something leaks

0. Not sure what is going on: **Cut off everyone** on the Admin page, or `eve-mcp cut-off`
   on the server.
1. The user it is about: Connect → **New token**, and Cloudflare → a new service token for
   them, whose client ID goes on the Admin page.
2. Revoke every character at <https://community.eveonline.com/support/third-party-applications/>
   and re-add them, which issues new refresh tokens.
3. If the database or key may be out: generate a new `EVE_MCP_SECRET_KEY`, delete
   the databases, add the users and characters again.
4. Read the audit log for what was accessed and from where.
