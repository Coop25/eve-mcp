# eve-mcp threat model

Status: decided 2026-12-22. The MCP endpoint is public through Cloudflare; the admin
panel stays LAN-only. Goal, in the owner's words: none of this data leaks, period.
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
   tunnel, publishing a DNS record for the panel, leaving a debug log on.

## Trust boundaries

```
Internet ──► Cloudflare edge (Access + WAF) ──► cloudflared (home server)
                                                   │ 127.0.0.1:8091 only
                                                   ▼
                                          eve-mcp MCP listener ─┐
LAN desktop ──► Caddy (HTTPS, LAN-only name) ──► eve-mcp panel  │──► SQLite
                     Unix socket only             listener      │
eve-mcp sync worker ──► ESI / EVE SSO / EVE Ref (outbound only) ┘
```

Crossing into the MCP listener requires: a Cloudflare Access service token, a valid
Access JWT the app verifies itself, and the app's own bearer token. Crossing into the
panel requires being on the LAN, reaching Caddy, and having an allowlisted IP.

## Threats and answers

Each row names the requirement(s) in `security-requirements.md` that close it.

| # | Threat | Answer |
| --- | --- | --- |
| T1 | Scanner reaches the panel over the internet | Panel binds loopback behind LAN-only Caddy; the tunnel can only reach the MCP port; no public DNS record for the panel name (SEC-01, SEC-02, SEC-30) |
| T2 | Tunnel misroute exposes the panel | Separate listener on a separate port; the panel listener rejects any request carrying `Cf-Ray` or `Cf-Connecting-IP` (SEC-02, SEC-03) |
| T3 | Request reaches the MCP listener without passing Cloudflare Access | App verifies `Cf-Access-Jwt-Assertion` signature, `aud`, `iss`, expiry and service-token identity on every request (SEC-10) |
| T4 | Stolen Access service token | Still needs the app bearer token; the first wrong bearer raises an alert, the fifth bans the address (SEC-11, SEC-14, SEC-17) |
| T5 | Stolen bearer token | Still needs the Access service token; rotate from the panel takes effect on the next request (SEC-11, SEC-12) |
| T6 | Brute force or flooding of `/mcp` | Cloudflare rate-limit rule plus address bans, US-only access and an app lockout (SEC-13, SEC-17, SEC-18, SEC-31) |
| T7 | Location leak to a hunter | Live location tools are LAN-only by default; the public tool set excludes them (SEC-20) |
| T8 | Prompt injection through player-chosen names | Strings sanitized and length-capped; tool descriptions mark results as data; no tool can send anything anywhere (SEC-21, SEC-22) |
| T9 | Tokens or secrets in logs | Redacting logger; tests assert no token, code or `Authorization` value ever reaches a log line (SEC-40) |
| T10 | Database copy or backup stolen | Refresh tokens sealed with a key kept outside the database and outside backups; backups encrypted with `age` (SEC-41, SEC-42) |
| T11 | `.env` or a token committed to git | `.gitignore`, gitleaks pre-commit hook and CI job, private GitHub repo (SEC-50, SEC-51) |
| T12 | Malicious dependency or action | `govulncheck` and dependency review in CI, actions pinned by SHA, base images pinned by digest, minimal dependencies (SEC-52, SEC-53) |
| T13 | Container escape or lateral movement | Distroless nonroot image, read-only root fs, all capabilities dropped, `no-new-privileges` (SEC-32) |
| T14 | CSRF or DNS rebinding against the panel | Host header must equal the panel name; POSTs need a matching Origin; `/mcp` rejects any request with an `Origin` header (SEC-04, SEC-15) |
| T15 | OAuth callback abuse (forged state, code injection) | State bound to a cookie, JWT verified against EVE's JWKS, panel-only route (SEC-05) |
| T16 | Cloudflare or GitHub account takeover | Hardware-key 2FA (YubiKey) on both; Access policy changes alert by email (SEC-60) |
| T17 | Unnoticed abuse | Audit log of every MCP call with Access identity and source IP, visible on the panel; alerts on bans, wrong bearers and every sensitive panel action (SEC-14, SEC-16) |
| T18 | Desktop config files hold credentials in plain text | Claude Code and Codex read both credentials from environment variables, not config files (SEC-61) |
| T19 | Another process on the home server passes for the desktop | The panel is on a Unix socket only Caddy can open; every sensitive action alerts (SEC-07, SEC-14) |

## Accepted risks

- **Bans go by address.** Somebody holding the Access service token on a network I
  share can get that network banned; I lift it on the panel. A VPN exit in the US passes
  the country check, and still needs both credentials.
- **Home server root compromise** exposes everything: the key sits in `.env` next to
  the database. Mitigated only by keeping that box patched and single-purpose.
- **Cloudflare sees MCP traffic in clear** at its edge, as with every other service
  behind Cloudflare.
- **CCP sees what the app requests,** by design of ESI.
- **The AI client sees the data it asks for.** That is the point of the system; the
  client must be one I trust (Claude Code, Codex), not a web connector mixed with
  untrusted tools.
