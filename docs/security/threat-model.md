# eve-mcp threat model

Status: decided 2026-12-22. Both the MCP endpoint and the panel are public through
Cloudflare Tunnel. The owner first planned a LAN-only panel, then Cloudflare Access in front
of both. When other people came in as members, one Discord login replaced all of that, for
the panel and for MCP, and every private file was encrypted. "I" is the owner, who is the
admin. Goal, in the owner's words: none of this data leaks, period.
Companion documents: `security-architecture.md` (the controls) and
`security-requirements.md` (the testable SEC-nn requirements every task cites).

## What we protect

| Asset | Where it lives | If it leaks |
| --- | --- | --- |
| EVE refresh tokens (the permissions every character gives, and those of the options its user turned on) | The user's encrypted file, sealed once more | Anyone can read every character's data until the token is revoked and, where an `act_*` option is on, act for it |
| `EVE_MCP_SECRET_KEY` | `.env` on the home server, offline backup | Opens every file and every EVE login in any copy of the data. If it is lost, so is everything |
| Live location and current ship | The user's encrypted file, MCP responses | Hunters find and kill my ships; the most dangerous leak in practice |
| Assets, wallet, journal, orders, blueprints, net worth | The user's encrypted file, MCP responses | Reveals wealth and where it is stored; makes me a target |
| Skills, clones, implants, fittings | The user's encrypted file, MCP responses | Reveals capabilities and doctrine |
| MCP login of a user (access and refresh token) | Hashes on the home server; the client's own storage: the user's computer, or OpenAI's or Anthropic's servers | Opens that user's data until it is ended |
| Members' data and trust | One encrypted file per user | They trusted me with it; the same harm as above, to somebody else |
| EVE app client secret | `.env` | Lets someone impersonate the app at SSO (no data by itself) |
| The user's name in the game: mail, contacts, fittings, fleets | EVE, through the options `act_*` | Somebody acts as the user: scams their friends, sets a hostile alliance to blue, empties a fleet |
| Audit log, people and Discord IDs | The shared encrypted file | Reveals who uses this, what they asked and when |

ESI can't move ISK, items or ships, so no attacker can do that through this system. Unless a
user turns on an `act_*` option, the token can only read, with one exception in name:
`esi-planets.manage_planets.v1`, which EVE needs for reading planets. With such an option on,
somebody who holds the token could send mail or change contacts, fittings or fleets.
So beside confidentiality there is harm done in a user's name (T28 to T31).

## Who might attack

1. **Internet scanners and opportunists.** Find the public hostname from certificate
   transparency logs and probe it.
2. **Targeted EVE players.** Want my location or assets; know the app exists if it is
   ever shown on stream or in Discord; may try social engineering.
3. **Content injected through ESI.** Character, corporation, structure, fitting and
   item names are chosen by other players and flow into tool results that an AI
   reads. They can carry prompt-injection text. So can mail, contract titles and
   notifications, which are longer and easier to send.
4. **A compromised AI client or desktop.** Malware or a tricked agent on my desktop
   holds the MCP login.
5. **A compromised dependency or build pipeline.** A malicious Go module, base image
   or GitHub Action.
6. **A member,** curious or with a taken-over Discord account or desktop. Has a working
   login, and wants what belongs to me or another member.
7. **Me, by mistake.** Committing `.env`, pasting a token into a chat, misrouting a
   tunnel, losing the key, leaving a debug log on.

## Trust boundaries

```
Internet ──► Cloudflare edge (US only, rate limit) ──► cloudflared (home server)
                                                   │
                         eve-mcp.<domain>          ├─► 127.0.0.1:8091 MCP ───┐
                         eve.<domain>              └─► 127.0.0.1:8090 panel ─┴─► encrypted SQLite
eve-mcp sync worker ──► ESI / EVE SSO / EVE Ref (outbound only)
panel ──► Discord (outbound only)
eve-mcp ──► the EVE Threat Server, if one is set: solar system IDs only (outbound only)
eve-mcp ──► api.eve-scout.com, for wormholes: nothing of anybody's (outbound only)
eve-mcp ──► discord.com, to a user's own webhook, if they set one (outbound only)
eve-mcp ──► openai.com, for ChatGPT's addresses (outbound only)
eve-mcp ──► registry.npmjs.org, for the ship data of `check_fit` and `find_modules` (outbound only)
```

Crossing into the panel requires a Discord login as a user I added. Crossing into the MCP
listener requires an access token, which only that same login and a press on **Connect** give.
Both require coming from the US. Cloudflare checks nobody's identity. The local door, while
opened by hand, needs the LAN and my own Discord login. Between two users there is a boundary
too: each request works on one user's file, chosen by who signed in and never by what the
request says.

## Threats and answers

Each row names the requirement(s) in `security-requirements.md` that close it.

| # | Threat | Answer |
| --- | --- | --- |
| T1 | Scanner reaches the panel over the internet | Only the login pages answer; the app bans repeat offenders and serves only the US (SEC-08, SEC-17, SEC-18, SEC-31) |
| T2 | The tunnel is misrouted, or a Cloudflare rule is switched off | Neither listener takes the other's credentials; the app checks country and bans itself (SEC-01, SEC-03, SEC-18) |
| T3 | Stranger calls the public `/mcp` | Without a token of this server there is only the address of the login (SEC-02, SEC-11) |
| T4 | A website or another program gets itself a login | Logins go only to this computer or to the fixed callback of ChatGPT or Claude, need PKCE, and the person is always asked by name (SEC-80, SEC-81, SEC-83, SEC-88) |
| T5 | Stolen MCP login | A copied refresh token ends the connection once both sides have used it; the user or I can disconnect it at once (SEC-84, SEC-86) |
| T6 | Brute force or flooding of `/mcp` and the login | Tokens too long to guess, Cloudflare rate-limit rule, address bans, US only (SEC-17, SEC-18, SEC-31, SEC-85) |
| T7 | Location leak to a hunter | Live location tools are not served unless that user turns `location` on for a character, and it is never stored (SEC-20) |
| T8 | Prompt injection through player-chosen names | Strings sanitized and length-capped; tool descriptions mark results as data; what a tricked program can do by itself is harmless, see T28 (SEC-21, SEC-22, SEC-90) |
| T9 | Tokens or secrets in logs | Redacting logger; tests assert no token, code or `Authorization` value ever reaches a log line (SEC-40) |
| T10 | Data folder, disk or backup stolen | Every private file is encrypted with a key kept outside the data and outside backups; backups encrypted again with `age` (SEC-41, SEC-42, SEC-44) |
| T11 | `.env` or a token committed to git | `.gitignore`, gitleaks pre-commit hook and CI job (SEC-50, SEC-51) |
| T12 | Malicious dependency or action | `govulncheck` in CI, dependency review where available, actions pinned by SHA, base images pinned by digest, minimal dependencies (SEC-52, SEC-53) |
| T13 | Container escape or lateral movement | Distroless nonroot image, read-only root fs, all capabilities dropped, `no-new-privileges` (SEC-32) |
| T14 | CSRF, framing or DNS rebinding against the panel | Host header must equal the panel name; POSTs need a matching Origin; no page can be framed; `/mcp` rejects any request with an `Origin` header (SEC-04, SEC-15, SEC-88) |
| T15 | EVE callback abuse (forged state, code injection) | State bound to a cookie, JWT verified against EVE's JWKS, route behind the panel login and tied to the session that asked (SEC-05, SEC-08) |
| T16 | Cloudflare, GitHub or Discord account takeover | Hardware-key 2FA (YubiKey) on all of mine; every sign-in and sensitive panel action alerts (SEC-14, SEC-60) |
| T17 | Unnoticed abuse | Audit log of every MCP call with user and source IP, shown to me without members' arguments and to members for their own calls; alerts on bans, copied logins and every sensitive panel action (SEC-14, SEC-16) |
| T18 | A credential is copied into a chat, a file or a repository | Nobody ever sees one: the client gets it through the browser and keeps it itself (SEC-83, SEC-85) |
| T19 | Another process on the home server passes for the owner | It has no token and no session (SEC-08, SEC-11) |
| T20 | Attacker provokes the emergency access | Only a command on the server opens the local door, for 30 minutes, with an alert (SEC-09, SEC-14) |
| T21 | A member reaches another's data, or guesses which characters others have | One file and one key per user; the user comes from the login, never from the request; unknown and foreign look the same (SEC-70) |
| T22 | Two users sign in with one character, or one is tricked into adding a character to somebody else's account | One owner per character; the sign-in is tied to the session that started it (SEC-05, SEC-71) |
| T23 | A member turns out hostile or their login is stolen | Disconnect, suspend, remove or cut off everyone, on the next request, from the panel or the server (SEC-72, SEC-86) |
| T24 | A member uses the admin's pages or shuts the others out | Pages answer 404; bans go by address, and nothing one address does closes MCP for all (SEC-17, SEC-74) |
| T25 | A stranger's Discord account signs in | Only IDs the admin entered; strangers are banned after five tries, with an alert (SEC-08, SEC-14, SEC-17) |
| T26 | An honest client gets its owner banned by retrying | Ended and expired tokens are recognised and never count (SEC-87) |
| T27 | The admin looks into members' data | The app doesn't show it: no characters, no number of them, no arguments (SEC-73, SEC-75). See the accepted risks for what remains |
| T28 | A hostile mail or name makes the AI client act: send, delete, kick | It can only ask. The user sees the request on the panel and decides there; nothing over MCP can approve, or leads to where one can. At once run only waypoints, windows and saving a fitting, at most 60 an hour (SEC-90, SEC-91, SEC-96) |
| T29 | A request looks harmless but isn't: invisible or reversed text, a hidden end, a name like another, a link that says something else | Such text is refused; the page shows all of it, escaped, with the kind and ID of every recipient, and warns of formatting codes and groups (SEC-92, SEC-93, SEC-97) |
| T30 | An approval is used twice, late, or for something else | One claim per action in the database, void after an hour and in a restored backup, the stored body is what is sent, never tried again (SEC-92, SEC-94, SEC-95) |
| T31 | Another site, a member or somebody on the LAN approves | Session, `Origin`, own file per user; not on the local door (SEC-91, SEC-95) |
| T32 | The fitting engine or its ship data is poisoned at its source | The engine has no way out of its own memory and gets no secrets; it is built from pinned source, and CI checks that. New data has to match its checksum and work. What is left is wrong numbers (SEC-54) |

## Accepted risks

- **Discord is the only lock,** for the panel and for MCP. Whoever takes over my Discord
  account is the admin; a member's, that member. Discord sessions are a common target of
  malware. Every sign-in sends an alert. Two-factor authentication is not checked, so a
  member's weak Discord account is a way to that member's data.
- **The MCP address is public with only our own login in front.** A mistake in that code is
  open to the internet. That is the price of dropping Cloudflare's login.
- **A stolen MCP login works until it is noticed.** An access token up to 8 hours, a refresh
  token for as long as the thief alone keeps renewing it. The real client's next renewal, or
  Disconnect, ends it. A copy used within 60 seconds of the real one is not noticed.
- **Any program on the user's computer can ask to be connected,** since the client has no
  secret. The page can't tell which program asks. The person has to press **Connect**.
- **Somebody can send a member the start of their own ChatGPT or Claude login.** If the member
  presses **Connect**, only the check ChatGPT and Claude make, that the login ends in the
  browser it began in, keeps the member's data out of the other's account. The page names the
  service and warns of it. The connection shows on the Connect page and can be ended there.
- **ChatGPT's and Claude's addresses are never banned** and skip the country check on the paths
  for programs. Anybody with an account there may call from them. They still need a login, and
  Cloudflare's rate limit holds. OpenAI decides what is on its list.
- **Members trust the host.** The app doesn't show me their data, but the server holds the key,
  so I could get at it. The log and the alerts also give away a little: character IDs, and when
  a member adds or loses a character. The README tells them.
- **Encryption doesn't notice tampering,** and file sizes and times stay visible.
- **Without `EVE_MCP_SECRET_KEY` everything is lost,** backups included. I keep a copy offline.
- **A new `EVE_MCP_SECRET_KEY` makes old MCP logins look made up,** so clients that weren't
  logged out first get their address banned.
- **Restoring a backup brings back old decisions,** such as removed users and options
  that members turned off since. So it starts cut off, and I check the users first and tell
  members to check their options.
- **A removed member's data stays in backups** until those expire, 30 days by default.
- **No Discord, no panel.** While Discord is down I can't sign in, on the local door
  either, and nobody who isn't signed in already can connect an MCP client. Syncing and
  connected clients go on.
- **The local door is plain HTTP.** While it is open, somebody on the LAN who can listen in
  can take over the session, though not connect an MCP client. They can read what the dashboard
  shows of my own wealth, but not set a route (SEC-100).
- **Bans go by address.** Somebody on a network I share can get that network banned; I lift it on
  the panel. A VPN exit in the US passes the country check, and still needs a login.
- **Home server root compromise** exposes everything: the key sits in `.env` next to
  the data. The same goes for whoever can use Docker or Arcane there. Mitigated only by
  keeping that box patched and single-purpose.
- **Cloudflare sees MCP and panel traffic in clear** at its edge, as with every other service
  behind Cloudflare.
- **CCP sees what the app requests,** by design of ESI.
- **A person can approve without reading.** The page can only show what would happen. A
  program that floods it with requests, at most 20 at a time, may wear somebody down.
- **An AI that controls the user's signed-in browser can approve.** It is the user, as far as
  the server can tell. Don't give one that reads EVE data the browser as well.
- **Some things happen without approval:** a waypoint somebody else wants, a window that opens
  in the middle of a fight, the draft of a mail, which still has to be sent by hand.
- **Names that look alike** (I and l) are not told apart; the page shows the EVE ID.
- **The AI client sees the data it asks for.** That is the point of the system; the
  client must be one I trust. ChatGPT and Claude on the web also keep the login and the
  chats on their servers, and may use other connectors in the same chat, which could carry
  EVE data off. Don't mix this one with tools you don't trust.
