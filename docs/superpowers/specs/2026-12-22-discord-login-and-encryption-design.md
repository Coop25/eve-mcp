# One login, encrypted data: design

Status: approved by the owner on 2026-12-22, with the two additions under "Added on
approval". Changes `2026-12-22-multi-user-design.md`; what
this document doesn't mention stays as it is.

## What the owner asked for (2026-12-22)

- One login. Not Cloudflare and Discord both. No two-factor requirement.
- People log in, add their EVE characters, and connect their MCP client to their account.
  It reaches only their own characters.
- The admin can't see other users' EVE data. It is encrypted at rest.
- The admin can delete a whole account, and break MCP connections for everyone.

Agreed limit: the server syncs in the background, so it holds the keys. "Can't see" means
the app never shows it. Somebody with full control of the server could still get to it.

Not part of this: more EVE data, write actions, corporations, a button that wipes everybody.

## Added on approval

The owner also asked for a good interface, for the admin's tasks and for people to see how
healthy their data is, and for a compose file to paste into Arcane, with uniquely named
services, where only the `.env` has to be filled in.

**Health of your data.** The first page after login answers "is my data up to date?" in one
line, then lists only what needs attention with the button that fixes it, then every
character with what is fresh and what is late, in words rather than endpoint names. It also
says whether an MCP client is connected and when it was last used.

**Admin.** One page for people, one for security (bans and the audit log, which can be
filtered), and the state of the server: item list, alerts, last backup, version. It never
says whether another person's data is healthy; that is about their EVE data.

**Arcane.** `deploy/compose.yml` stands alone: no build, no file next to it but `.env`.
Services and containers are `eve-mcp-app` and `eve-mcp-tunnel`, the volume `eve-mcp-data`.
Backup and restore go through `docker exec eve-mcp-app`, so they need no compose file. A
restore is checked and laid ready by the running app and swapped in when it restarts.

## How it works for a person

1. The admin adds their name and Discord ID. Nothing else, and nothing in Cloudflare.
2. They log in on the website with Discord and add characters through EVE's login.
3. The Connect page gives them one line to paste, for Claude Code or for Codex:
   `claude mcp add --scope user --transport http --client-id eve-mcp eve https://eve-mcp.<domain>/mcp`
   or `codex mcp add eve --url https://eve-mcp.<domain>/mcp --oauth-client-id eve-mcp`
4. They log in from the client (`claude mcp login eve`, `codex mcp login eve`). The browser
   opens our site, asks for the Discord login if needed, and shows "Connect Claude Code or
   Codex on this computer to your account, <name>?" with a **Connect** button.
5. Done. No token is shown, copied or sent.

The Connect page lists their connections (when made, last used) with **Disconnect**.

## What the admin has

| Button | Effect | Undo |
| --- | --- | --- |
| Disconnect MCP (one person) | Their clients stop at the next request | They log in again |
| Disconnect MCP for everyone | The same for all, the admin included | Each logs in again |
| Suspend / Cut off everyone (exists) | Blocks website, MCP and syncing until lifted | Restore / Let everyone back in |
| Remove (exists) | Deletes the account and all its data, ends EVE access, breaks MCP, off the list | None |

Remove says that backups keep the data until they expire (30 days unless changed).

The Admin page shows name, Discord ID, status and last MCP use. The number of characters
goes: it is EVE data too. The audit page keeps showing when a member called which tool and
from where, without what they asked.

## Login for MCP

The app becomes a small OAuth server, as the MCP specification (2025-11-25) describes.
The website's host serves login, consent, token and revocation; the MCP host serves
`/mcp` and the document that says where to log in.

- **One fixed client, `eve-mcp`,** without a secret. It may only send people back to
  `http://localhost:<port>/callback` or `http://127.0.0.1:<port>/callback`, any port. So a
  website can't receive a login. No client registration: anonymous registration would be
  one more thing open to the internet.
- PKCE (S256) and the `resource` parameter are required. Codes work once, for one minute.
- The Connect button is always shown, even when logged in. Otherwise another program could
  connect itself unseen.
- Access tokens last 8 hours, refresh tokens 30 days from last use and are replaced on each
  use. A replaced one used again after 60 seconds ends the connection, since it was copied.
- All are random, carry a keyed checksum, and are stored only as hashes. The checksum
  tells a token of ours that has ended from one that was made up. Every request looks its token up, so every
  button above works on the next request.
- An expired or disconnected token gets "log in again" and never counts towards a ban, nor
  does a request without one: clients start that way. An unknown token counts, as does an
  unknown Discord account.

Gone: the Cloudflare Access application, service tokens and `CF_ACCESS_*` settings, the
MCP token, the two-factor check. Cloudflare stays as the tunnel, the US-only rule and the
rate limit. Nobody logs in to it.

Also gone: the lockout that closed MCP for everybody after failures from several addresses.
Without Cloudflare Access in front, any stranger could trigger it. The tokens can't be
guessed, and the ban per address stays.

## Encryption

- Each user's file is encrypted as a whole with AES-256, under a key of their own derived
  from `EVE_MCP_SECRET_KEY`. The shared file (people, connections, audit log, bans) has a key of
  its own as well. EVE logins stay sealed separately inside.
- Only EVE's public item and skill list is not encrypted. It moves to its own file.
- Uses `modernc.org/sqlite/vfs/xts`, part of the SQLite library already in use. Tried on
  2026-12-22: names are not readable in the file, a wrong key is refused, two programs can
  share a file.
- It protects a stolen file, disk or backup. It does not protect against somebody who also
  has `.env`, and does not notice a file that was tampered with. File sizes stay visible.
- Losing `EVE_MCP_SECRET_KEY` now loses everything, not just the EVE logins.
- The library's encryption works without SQLite's write-ahead log, so readers wait while
  something is written. At this size that is milliseconds.
- `sqlite3` can't read these files, so a new command `eve-mcp backup` makes the copies. The
  script then packs and encrypts them as before; the restore check moves into the app too.

## Approaches

| Question | Picked | Not picked |
| --- | --- | --- |
| Which login | **Discord** | Cloudflare: stops strangers before the server, but a list of emails to manage and nothing built for it |
| How MCP logs in | **Browser login** | A pasted token: smaller, but long-lived and sits in a settings file |
| How clients register | **One fixed client** | Automatic registration: no `--client-id` in the command, but open to strangers |
| Encrypting | **Whole files** | Single columns: leaves IDs, times and sizes readable, and one forgotten column leaks |

## Risks

- The MCP address is now public with only our own login in front. That is the price of
  dropping Cloudflare's.
- There are user reports of Claude Code and Codex not renewing a login by themselves. If
  it happens, people log in again after 8 hours.
- Both were tried on 2026-12-22 against a bare login (Claude Code 2.1.355, Codex 0.179.0):
  they log in, call a tool, and renew an expired login by themselves.

## Done when

- Both real clients connect with only a Discord login and see only that person's characters.
- The isolation tests pass with logins instead of tokens: one person's token never opens
  another's data, nor do codes or refresh tokens.
- Each button in the table works on the next request, during a running call as well.
- No name, ID or label a test puts in can be found in any file but the item list, backups
  included.
- Logins sent to any address but this computer are refused.
- Expired and disconnected clients are not banned.

No data moves over: nothing is live, so it starts with an empty folder.
