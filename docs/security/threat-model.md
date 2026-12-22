# eve-mcp threat model

Status: decided 2026-12-22. Both the MCP endpoint and the admin panel are public through
Cloudflare Tunnel and Access; the owner first planned a LAN-only panel and dropped that
the same day to need nothing but Cloudflare. Goal, in the owner's words: none of this data leaks, period.
Companion documents: `security-architecture.md` (the controls) and
`security-requirements.md` (the testable SEC-nn requirements every task cites).

## What we protect

| Asset | Where it lives | If it leaks |
| --- | --- | --- |
| EVE refresh tokens (16 read scopes per character) | SQLite, AES-GCM sealed | Anyone can read every character's data until the token is revoked |
| `EVE_MCP_SECRET_KEY` | `.env` on the home server, offline backup | Unseals every refresh token in any copy of the database |
| Live location and current ship | SQLite, MCP responses | Hunters find and kill my ships; the most dangerous leak in practice |
| Assets, wallet, journal, orders, blueprints, net worth | SQLite, MCP responses | Reveals wealth and where it is stored; makes me a target |
| Skills, clones, implants, fittings | SQLite, MCP responses | Reveals capabilities and doctrine |
| MCP bearer token, Cloudflare Access service token | Home server settings, desktop env vars | Opens the public endpoint to whoever holds both |
| EVE app client secret | `.env` | Lets someone impersonate the app at SSO (no data by itself) |
| Audit log | SQLite | Reveals what I asked and when |

ESI is read-only for every scope we request, so no attacker can move ISK, items or
ships through this system. Every threat below is a confidentiality threat.

## Who might attack

1. **Internet scanners and opportunists.** Find the public hostname from certificate
   transparency logs and probe it.
2. **Targeted EVE players.** Want my location or assets; know the app exists if it is
   ever shown on stream or in Discord; may try social engineering.
3. **Content injected through ESI.** Character, corporation, structure, fitting and
   item names are chosen by other players and flow into tool results that an AI
   reads. They can carry prompt-injection text.
4. **A compromised AI client or desktop.** Malware or a tricked agent on my desktop
   holds the MCP credentials.
5. **A compromised dependency or build pipeline.** A malicious Go module, base image
   or GitHub Action.
6. **Me, by mistake.** Committing `.env`, pasting a token into a chat, misrouting a
   tunnel, loosening an Access policy, leaving a debug log on.

## Trust boundaries

```
Internet ──► Cloudflare edge (Access + WAF) ──► cloudflared (home server)
                                                   │
                         eve-mcp.<domain>          ├─► 127.0.0.1:8091 MCP ───┐
                         eve.<domain>              └─► 127.0.0.1:8090 panel ─┴─► SQLite
eve-mcp sync worker ──► ESI / EVE SSO / EVE Ref (outbound only)
```

Crossing into the MCP listener requires: a Cloudflare Access service token, a valid
Access JWT the app verifies itself, and the app's own bearer token. Crossing into the
panel requires signing in at Cloudflare Access as the owner, which the app verifies
itself as well, and then through Discord. Both require coming from the US. The local
door, while opened by hand, needs only the LAN and the Discord login.

## Threats and answers

Each row names the requirement(s) in `security-requirements.md` that close it.

| # | Threat | Answer |
| --- | --- | --- |
| T1 | Scanner reaches the panel over the internet | Access turns away everyone but the owner; the app verifies that login itself on every request, bans repeat offenders and serves only the US (SEC-06, SEC-17, SEC-18, SEC-31) |
| T2 | Access is switched off or the tunnel is misrouted | Without the right application's JWT both listeners refuse everything and alert (SEC-01, SEC-03, SEC-06, SEC-10) |
| T3 | Request reaches the MCP listener without passing Cloudflare Access | App verifies `Cf-Access-Jwt-Assertion` signature, `aud`, `iss`, expiry and service-token identity on every request (SEC-10) |
| T4 | Stolen Access service token | Still needs the app bearer token; the first wrong bearer raises an alert, the fifth bans the address (SEC-11, SEC-14, SEC-17) |
| T5 | Stolen bearer token | Still needs the Access service token; rotate from the panel takes effect on the next request (SEC-11, SEC-12) |
| T6 | Brute force or flooding of `/mcp` | Cloudflare rate-limit rule plus address bans, US-only access and an app lockout (SEC-13, SEC-17, SEC-18, SEC-31) |
| T7 | Location leak to a hunter | Live location tools are not served unless `public_location` is switched on (SEC-20) |
| T8 | Prompt injection through player-chosen names | Strings sanitized and length-capped; tool descriptions mark results as data; no tool can send anything anywhere (SEC-21, SEC-22) |
| T9 | Tokens or secrets in logs | Redacting logger; tests assert no token, code or `Authorization` value ever reaches a log line (SEC-40) |
| T10 | Database copy or backup stolen | Refresh tokens sealed with a key kept outside the database and outside backups; backups encrypted with `age` (SEC-41, SEC-42) |
| T11 | `.env` or a token committed to git | `.gitignore`, gitleaks pre-commit hook and CI job, private GitHub repo (SEC-50, SEC-51) |
| T12 | Malicious dependency or action | `govulncheck` and dependency review in CI, actions pinned by SHA, base images pinned by digest, minimal dependencies (SEC-52, SEC-53) |
| T13 | Container escape or lateral movement | Distroless nonroot image, read-only root fs, all capabilities dropped, `no-new-privileges` (SEC-32) |
| T14 | CSRF or DNS rebinding against the panel | Host header must equal the panel name; POSTs need a matching Origin; `/mcp` rejects any request with an `Origin` header (SEC-04, SEC-15) |
| T15 | OAuth callback abuse (forged state, code injection) | State bound to a cookie, JWT verified against EVE's JWKS, route behind the owner's login (SEC-05, SEC-06) |
| T16 | Cloudflare, GitHub or panel login account takeover | Hardware-key 2FA (YubiKey) on all of them; Access policy changes and every sensitive panel action alert (SEC-14, SEC-60) |
| T17 | Unnoticed abuse | Audit log of every MCP call with Access identity and source IP, visible on the panel; alerts on bans, wrong bearers and every sensitive panel action (SEC-14, SEC-16) |
| T18 | Desktop config files hold credentials in plain text | Claude Code and Codex read both credentials from environment variables, not config files (SEC-61) |
| T19 | Another process on the home server passes for the owner | It has no Access JWT (SEC-06, SEC-10) |
| T20 | Attacker provokes the emergency access | Only a command on the server opens the local door, for 30 minutes, with an alert (SEC-09, SEC-14) |

## Accepted risks

- **The panel is on the internet.** Opening it takes both the account used for the Access
  login (or the Cloudflare account) and my Discord account. Discord sessions are a common
  target of malware.
- **No Discord, no panel.** While Discord is down I can't sign in, on the local door
  either. Syncing and the MCP endpoint go on.
- **The local door is plain HTTP.** While it is open, somebody on the LAN who can listen in
  can take over the session, though not read the bearer token.
- **Bans go by address.** Somebody holding the Access service token on a network I
  share can get that network banned; I lift it on the panel. A VPN exit in the US passes
  the country check, and still needs both credentials.
- **Home server root compromise** exposes everything: the key sits in `.env` next to
  the database. Mitigated only by keeping that box patched and single-purpose.
- **Cloudflare sees MCP and panel traffic in clear** at its edge, as with every other service
  behind Cloudflare.
- **CCP sees what the app requests,** by design of ESI.
- **The AI client sees the data it asks for.** That is the point of the system; the
  client must be one I trust (Claude Code, Codex), not a web connector mixed with
  untrusted tools.
