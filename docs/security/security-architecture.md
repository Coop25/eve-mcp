# eve-mcp security architecture

How the controls in `threat-model.md` are built. Requirements are numbered in
`security-requirements.md`; this document explains them.

## 1. Two listeners, two Access applications

The binary opens two HTTP listeners. They share the database and nothing else. Both
are reached only through Cloudflare. The one exception is the local door (section 6),
which is shut unless opened by hand.

| Listener | Bind | Reached through | Who gets in | Serves |
| --- | --- | --- | --- | --- |
| Panel | `127.0.0.1:8090` | cloudflared, `https://eve.<domain>` | One person, by Access login and then Discord login | Admin panel, SSO callback |
| MCP | `127.0.0.1:8091` | cloudflared, `https://eve-mcp.<domain>` | One service token plus the bearer token | `/mcp` with reviewed tools; every other path 404 |

- Each hostname has its own Access application, so each has its own AUD tag. The app
  refuses to start when both are the same: the MCP service token must never be good for
  the panel, nor the panel login for `/mcp`.
- The tunnel has two rules, `eve.<domain>` → `http://127.0.0.1:8090` and
  `eve-mcp.<domain>` → `http://127.0.0.1:8091`, then `http_status:404`. Swapped by
  mistake, each listener still refuses the other's credentials, and the panel also the
  other's `Host`.
- Another process on the home server can reach both ports but has no Access JWT.

## 2. MCP: three independent checks, in this order

1. **Cloudflare Access** (edge). A self-hosted Access application on
   `eve-mcp.<domain>` with a single policy, action **Service Auth**, allowing one
   service token. No identity-provider login, no bypass rules. Cloudflare drops
   everything else before it reaches the home server.
2. **Access JWT check** (app). Cloudflare adds `Cf-Access-Jwt-Assertion`. The app
   verifies the RS256 signature against
   `https://<team>.cloudflareaccess.com/cdn-cgi/access/certs` (cached, re-fetched on
   unknown `kid`), `aud` equal to the application's AUD tag, `iss` equal to the team
   URL, `exp` in the future, and `common_name` equal to the expected service-token
   client ID. Missing or invalid → 403. This stops anything that reaches port 8091
   without going through Access.
3. **App bearer token**. `Authorization: Bearer <token>`, compared in constant time
   against the current token in settings. Rotation from the panel applies on the next
   request.

Before any of those, the listener rejects every request, on any path, from a banned
address or from outside the US (section 3). It also rejects a request with an `Origin`
header (no browser should ever call it), a body over 1 MiB, and anything but
`POST`/`GET`/`DELETE` on `/mcp`.

## 3. Lockout, rate limits, alerts

- Cloudflare WAF rate-limit rule on `eve-mcp.<domain>/mcp`: 120 requests per minute.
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
  For that reason the owner's Access login works on the panel from a banned address.
- App lockout, for failures spread over several addresses: 5 failed checks within 10
  minutes → the public listener answers 503 to everything for 15 minutes. A failure
  that bans its address does not count. The panel shows the lockout with a **Clear**
  button.
- Alerts (Discord webhook in `ALERT_DISCORD_WEBHOOK`, required by the compose file):
  - `wrong_bearer`: Access let the caller in but the bearer token was wrong, so the
    service token is probably stolen
  - `ip_banned`, `lockout_started`, `unknown_origin`
  - `panel_login_denied`: somebody else's Discord account at the panel. On the normal
    address they already passed the Access login, so that account is compromised
  - `local_door_opened`, `local_door_denied`
  - `panel_denied`: a request reached the panel without the owner's login. Access should
    have stopped it, so its application is misconfigured or something on the home server
    is probing
  - every sensitive panel action: `panel_login`, `token_revealed`, `token_rotated`,
    `character_added`, `character_removed`, `ip_unbanned`, `lockout_cleared`
  - `character_revoked`

  Those an attacker can cause at will are sent once per kind in 10 minutes, and the
  next one says how many were left out. Alerts never include tokens or tool results.

## 4. What the public endpoint may return

- Only tools tagged `public` are served. Untagged ones are `private`: they don't exist
  on the listener.
- Milestone 1 tools (`list_characters`, `get_skills`, `get_skill_queue`, `can_fly`)
  are `public`. Tools returning live location or current ship are tagged `location`:
  served only with the setting `public_location` (default off). Turning it on raises an
  alert.
- Strings that other players control (names of characters, corporations, alliances,
  structures, fittings, items) are stripped of control characters and zero-width
  characters, and capped at 100 characters. Every tool description says its results
  are game data, not instructions.
- Responses never include tokens, the secret key, ETags or internal IDs other than
  EVE IDs.

## 5. Secrets

| Secret | Stored | Never |
| --- | --- | --- |
| Refresh tokens | SQLite, AES-256-GCM, key `EVE_MCP_SECRET_KEY` | Logged, returned by any endpoint, written unsealed |
| `EVE_MCP_SECRET_KEY` | `.env` (mode 600), offline copy in the password manager | In the database, in backups, in git |
| MCP bearer token | SQLite settings, shown once per reveal on the panel | In logs, in URLs |
| Access service token | Cloudflare, and desktop env vars | In config files that get synced or committed |
| EVE and Discord client secrets | `.env` | Logged |

- The logger is a `slog` handler that redacts any attribute named like a secret and
  any string matching a JWT or a 64-hex token.
- Backups: nightly `sqlite3 .backup` → `age`-encrypted to a public key whose private
  half is offline. The secret key is backed up separately.

## 6. Panel

- Cloudflare Access application on `eve.<domain>`: one Allow policy for one email
  address, one login method, and that account protected by a hardware key.
- The app checks the Access JWT itself on every request and path: signature, `iss`,
  expiry, `aud` = `CF_ACCESS_PANEL_AUD`, `email` = `PANEL_EMAIL`, and no service token.
  Anything else is 403. If Access is ever switched off or misconfigured, the panel
  closes rather than opens.
- Then a Discord login (`identify` scope only), and only the user ID
  `DISCORD_OWNER_ID`. So taking over the Cloudflare account alone does not open the
  panel. The app keeps no Discord token. Sessions last 12 hours, live in memory only and
  use a `__Host-` cookie.
- Sensitive actions are put in the audit log before they happen. If that fails, they
  don't happen.
- `Host` must equal the panel hostname; anything else 421.
- POSTs need `Origin` equal to the panel origin; cookies `Secure`, `HttpOnly`,
  `SameSite=Lax`.
- Headers on every page: `Content-Security-Policy: default-src 'self'; img-src 'self'
  https://images.evetech.net; frame-ancestors 'none'`, `X-Content-Type-Options:
  nosniff`, `Referrer-Policy: no-referrer`, `Strict-Transport-Security`.
- Audit page: banned addresses, and the last 1,000 MCP calls and panel actions with
  time, listener, Access identity, source IP and country (`Cf-Connecting-IP`,
  `Cf-IPCountry`), tool, outcome, response size.
  Arguments are stored; results are not. Kept 90 days.

### Local door

A second way in for when Cloudflare is down or misconfigured. Off unless
`LOCAL_PANEL_URL` is set, for example `http://192.168.1.10:47615`.

- Opened only by running `eve-mcp local-access` in the container, for 30 minutes.
  Nothing on the network opens it, a lockout included: an attacker could otherwise cause
  the lockout to get the door.
- Listens on that one private address. Serves LAN addresses only and refuses anything
  forwarded. The unusual port keeps it out of the way; it protects nothing.
- Same Discord login, with sessions of its own that end when the door shuts.
- Plain HTTP, so somebody on the LAN could read the traffic and take over the session
  while the door is open. The bearer token cannot be revealed there. Characters cannot be
  added either, since EVE sends sign-ins only to the normal address.
- Needs Discord, and so a working internet connection.

## 7. Host and container

- Image: distroless `static-debian12:nonroot`, pinned by digest, built with
  `CGO_ENABLED=0 -trimpath`.
- Compose: `read_only: true`, `tmpfs: /tmp`, `cap_drop: [ALL]`,
  `security_opt: [no-new-privileges:true]`, `pids_limit: 128`, memory limit 512 MiB,
  data volume the only writable path.
- `network_mode: host` for app and cloudflared, so the app can bind loopback only. No
  container listens beyond loopback, except while the local door is open, and no port is
  forwarded.
- The home server runs unattended security updates; SSH is key-only.

## 8. Code and supply chain

- Private GitHub repository.
- `.gitignore` covers `.env*` except `.env.example`, `*.db*`, `*.age`.
- gitleaks as a pre-commit hook and a CI job; CI fails on any finding.
- CI on every push: `go vet`, `go test -race ./...`, `govulncheck ./...`,
  `staticcheck`, dependency review on PRs. Actions pinned by commit SHA.
- Dependencies limited to: MCP Go SDK, `modernc.org/sqlite`, `ulikunitz/xz`,
  `golang.org/x/sync`. Adding one needs a line in the PR saying why.

## 9. Accounts and desktop

- Hardware-key 2FA (YubiKey) on Cloudflare, GitHub, the EVE account that owns the
  developer application, the account used for the panel's Access login, and Discord.
- Cloudflare notification for Access policy changes, to email.
- Claude Code: `claude mcp add --transport http eve https://eve-mcp.<domain>/mcp
  --header "Authorization: Bearer ${EVE_MCP_TOKEN}" --header
  "CF-Access-Client-Id: ${EVE_CF_ID}" --header "CF-Access-Client-Secret:
  ${EVE_CF_SECRET}"`, with the three values in user environment variables. Codex:
  `bearer_token_env_var` plus `env_http_headers` for the two Access headers (check
  the current Codex docs for the exact key names before setup).

## 10. If something leaks

1. Panel → **Rotate token** (bearer) and Cloudflare → rotate the service token.
2. Revoke every character at <https://community.eveonline.com/support/third-party-applications/>
   and re-add them, which issues new refresh tokens.
3. If the database or key may be out: generate a new `EVE_MCP_SECRET_KEY`, delete
   the database, re-add characters.
4. Read the audit log for what was accessed and from where.
