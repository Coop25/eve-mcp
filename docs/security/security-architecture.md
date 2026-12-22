# eve-mcp security architecture

How the controls in `threat-model.md` are built. Requirements are numbered in
`security-requirements.md`; this document explains them.

## 1. Two listeners, two front doors

The binary opens two HTTP listeners. They share the database and nothing else.

| Listener | Default bind | Reached through | Serves |
| --- | --- | --- | --- |
| Panel | `127.0.0.1:8090` | Caddy on the LAN, `https://eve.<domain>` | Admin panel, SSO callback, `/mcp` with the full tool set |
| Public MCP | `127.0.0.1:8091` | cloudflared, `https://eve-mcp.<domain>` | `/mcp` with the public tool set; every other path 404 |

- Both bind loopback. Only Caddy (LAN) and cloudflared (tunnel) reach them.
- The tunnel's ingress has one rule: `eve-mcp.<domain>` → `http://127.0.0.1:8091`,
  then `http_status:404`. It can't reach 8090 even if a hostname is mistyped.
- The panel listener refuses any request carrying `Cf-Ray` or `Cf-Connecting-IP`:
  traffic from Cloudflare must never arrive there.
- `eve.<domain>` exists only as a UniFi local DNS record. Cloudflare DNS holds no
  A/AAAA/CNAME for it, only the transient `_acme-challenge` TXT that Caddy writes.

## 2. Public MCP: three independent checks, in this order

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

Before any of those, the listener rejects: a request with an `Origin` header (no
browser should ever call it), a body over 1 MiB, and anything but `POST`/`GET`/`DELETE`
on `/mcp`.

## 3. Lockout, rate limits, alerts

- Cloudflare WAF rate-limit rule on `eve-mcp.<domain>/mcp`: 120 requests per minute.
- App lockout: 5 failed checks (step 2 or 3) within 10 minutes → the public listener
  answers 503 to everything for 15 minutes. The panel shows the lockout with a
  **Clear** button.
- Alerts (Discord webhook in `ALERT_DISCORD_WEBHOOK`, optional): lockout started,
  bearer token rotated, first public call from a country not seen before, a character
  token revoked. Alerts never include tokens or tool results.

## 4. What the public endpoint may return

- Tools are tagged `lan_only` or `public`. The public listener registers only
  `public` tools; a `lan_only` tool doesn't exist there.
- Milestone 1 tools (`list_characters`, `get_skills`, `get_skill_queue`, `can_fly`)
  are `public`. `where_is_everyone` and anything returning live location or current
  ship are `lan_only`. Later tools default to `lan_only` until reviewed.
- Settings toggle `public_location` (default off) can promote location tools. Turning
  it on raises an alert.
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
| EVE client secret | `.env` | Logged |

- The logger is a `slog` handler that redacts any attribute named like a secret and
  any string matching a JWT or a 64-hex token.
- Backups: nightly `sqlite3 .backup` → `age`-encrypted to a public key whose private
  half is offline. The secret key is backed up separately.

## 6. Panel

- Allowlisted IPs only (`ALLOWED_IPS`), with `X-Forwarded-For` trusted only from
  Caddy on loopback.
- `Host` must equal the panel hostname; anything else 421.
- POSTs need `Origin` equal to the panel origin; cookies `Secure`, `HttpOnly`,
  `SameSite=Lax`.
- Headers on every page: `Content-Security-Policy: default-src 'self'; img-src 'self'
  https://images.evetech.net; frame-ancestors 'none'`, `X-Content-Type-Options:
  nosniff`, `Referrer-Policy: no-referrer`, `Strict-Transport-Security`.
- Audit page: the last 1,000 MCP calls with time, listener, Access identity, source
  IP and country (`Cf-Connecting-IP`, `Cf-IPCountry`), tool, outcome, response size.
  Arguments are stored; results are not. Kept 90 days.

## 7. Host and container

- Image: distroless `static-debian12:nonroot`, pinned by digest, built with
  `CGO_ENABLED=0 -trimpath`.
- Compose: `read_only: true`, `tmpfs: /tmp`, `cap_drop: [ALL]`,
  `security_opt: [no-new-privileges:true]`, `pids_limit: 128`, memory limit 512 MiB,
  data volume the only writable path.
- `network_mode: host` for app, Caddy and cloudflared so peers are real addresses;
  the app binds loopback only, so host networking exposes nothing new.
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

- Hardware-key 2FA (YubiKey) on Cloudflare, GitHub and the EVE account that owns
  the developer application.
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
