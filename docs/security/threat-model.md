# eve-mcp threat model

Status: decided 2026-12-22. Both the MCP endpoint and the admin panel are public through
Cloudflare Tunnel and Access; the owner first planned a LAN-only panel and dropped that
the same day to need nothing but Cloudflare. Later that day other people came in as
members, and Discord became the panel's only login. "I" is the owner, who is the admin. Goal, in the owner's words: none of this data leaks, period.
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
| MCP token and Access service token of a user | Hash on the home server; users' desktop env vars | Both together open that user's data |
| Members' data and trust | SQLite, one file per user | They trusted me with it; the same harm as above, to somebody else |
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
6. **A member,** curious or with a taken-over Discord account or desktop. Has a working
   login and credentials, and wants what belongs to me or another member.
7. **Me, by mistake.** Committing `.env`, pasting a token into a chat, misrouting a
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
Access JWT the app verifies itself, and the MCP token of the same user. Crossing into the
panel requires a Discord login, with two-factor authentication, as a user I added. Both
require coming from the US. The local door, while opened by hand, needs the LAN and my own
Discord login. Between two users there is a boundary too: each request works on one user's
file, chosen by who signed in and never by what the request says.

## Threats and answers

Each row names the requirement(s) in `security-requirements.md` that close it.

| # | Threat | Answer |
| --- | --- | --- |
| T1 | Scanner reaches the panel over the internet | Only the login page answers; the app bans repeat offenders and serves only the US (SEC-08, SEC-17, SEC-18, SEC-31) |
| T2 | Access is switched off or the tunnel is misrouted | Without a valid JWT the MCP listener refuses everything; neither listener takes the other's credentials (SEC-01, SEC-03, SEC-10) |
| T3 | Request reaches the MCP listener without passing Cloudflare Access | App verifies `Cf-Access-Jwt-Assertion` signature, `aud`, `iss`, expiry and service-token identity on every request (SEC-10) |
| T4 | Stolen Access service token | Still needs the same user's MCP token; the first wrong one raises an alert, the fifth bans the address (SEC-11, SEC-14, SEC-17) |
| T5 | Stolen MCP token | Still needs the same user's service token; a new one from the panel takes effect on the next request (SEC-11, SEC-12) |
| T6 | Brute force or flooding of `/mcp` | Cloudflare rate-limit rule plus address bans, US-only access and an app lockout (SEC-13, SEC-17, SEC-18, SEC-31) |
| T7 | Location leak to a hunter | Live location tools are not served unless that user switches `public_location` on (SEC-20) |
| T8 | Prompt injection through player-chosen names | Strings sanitized and length-capped; tool descriptions mark results as data; no tool can send anything anywhere (SEC-21, SEC-22) |
| T9 | Tokens or secrets in logs | Redacting logger; tests assert no token, code or `Authorization` value ever reaches a log line (SEC-40) |
| T10 | Database copy or backup stolen | Refresh tokens sealed with a key kept outside the database and outside backups; backups encrypted with `age` (SEC-41, SEC-42) |
| T11 | `.env` or a token committed to git | `.gitignore`, gitleaks pre-commit hook and CI job, private GitHub repo (SEC-50, SEC-51) |
| T12 | Malicious dependency or action | `govulncheck` and dependency review in CI, actions pinned by SHA, base images pinned by digest, minimal dependencies (SEC-52, SEC-53) |
| T13 | Container escape or lateral movement | Distroless nonroot image, read-only root fs, all capabilities dropped, `no-new-privileges` (SEC-32) |
| T14 | CSRF or DNS rebinding against the panel | Host header must equal the panel name; POSTs need a matching Origin; `/mcp` rejects any request with an `Origin` header (SEC-04, SEC-15) |
| T15 | OAuth callback abuse (forged state, code injection) | State bound to a cookie, JWT verified against EVE's JWKS, route behind the panel login and tied to the session that asked (SEC-05, SEC-08) |
| T16 | Cloudflare, GitHub or Discord account takeover | Hardware-key 2FA (YubiKey) on all of mine, two-factor authentication required of members; Access policy changes and every sensitive panel action alert (SEC-14, SEC-60) |
| T17 | Unnoticed abuse | Audit log of every MCP call with Access identity and source IP, visible on the panel, to members for their own calls; alerts on bans, wrong bearers and every sensitive panel action (SEC-14, SEC-16) |
| T18 | Desktop config files hold credentials in plain text | Claude Code and Codex read both credentials from environment variables, not config files (SEC-61) |
| T19 | Another process on the home server passes for the owner | It has no Access JWT and no session (SEC-08, SEC-10) |
| T20 | Attacker provokes the emergency access | Only a command on the server opens the local door, for 30 minutes, with an alert (SEC-09, SEC-14) |
| T21 | A member reaches another's data, or guesses which characters others have | One file and one key per user; the user comes from the credentials, never from the request; unknown and foreign look the same (SEC-70) |
| T22 | Two users sign in with one character, or one is tricked into adding a character to somebody else's account | One owner per character; the sign-in is tied to the session that started it (SEC-05, SEC-71) |
| T23 | A member turns out hostile or their credentials are stolen | Suspend, remove or cut off everyone, on the next request, from the panel or the server (SEC-72) |
| T24 | A member uses the admin's pages or locks the others out | Pages answer 404; lockouts by a user's service token hit only that user (SEC-13, SEC-74) |
| T25 | A stranger's Discord account signs in | Only IDs the admin entered; strangers are banned after five tries, with an alert (SEC-08, SEC-14, SEC-17) |

## Accepted risks

- **The panel is on the internet, behind Discord alone.** Whoever takes over my Discord
  account is the admin; a member's, that member. Discord sessions are a common target of
  malware. Every sign-in sends an alert.
- **Members trust the host.** The panel doesn't show me their data, but I hold the keys and
  could read it. The README tells them.
- **Restoring a backup brings back old decisions,** such as removed users. So it starts cut
  off, and I check the users first.
- **A removed member's data stays in backups** until those expire, 30 days by default.
- **No Discord, no panel.** While Discord is down I can't sign in, on the local door
  either. Syncing and the MCP endpoint go on.
- **The local door is plain HTTP.** While it is open, somebody on the LAN who can listen in
  can take over the session, though not get an MCP token.
- **Bans go by address.** Somebody on a network I share can get that network banned; I lift it on the panel. A VPN exit in the US passes
  the country check, and still needs both credentials.
- **Home server root compromise** exposes everything: the key sits in `.env` next to
  the database. Mitigated only by keeping that box patched and single-purpose.
- **Cloudflare sees MCP and panel traffic in clear** at its edge, as with every other service
  behind Cloudflare.
- **CCP sees what the app requests,** by design of ESI.
- **The AI client sees the data it asks for.** That is the point of the system; the
  client must be one I trust (Claude Code, Codex), not a web connector mixed with
  untrusted tools.
