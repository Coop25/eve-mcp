# Several users on one eve-mcp

Status: draft, waiting for the owner's approval. Builds on milestone 1
(`Cooper/milestone-1`). The `docs/security` files win over this one on any conflict; the
changes to them that this design needs are listed under "Security documents".

## Intent

The owner wants friends to use the server with their own EVE characters. In the owner's
words: "I am the admin and can kill connections if needed", other Discord accounts "login
and be able to auth eve accounts that are tied to them", and "when they use the mcp it
only allows access to the data pertaining to their accounts".

**Goals**

- A user's MCP client and panel reach that user's characters and nothing else.
- The admin can cut off one user or everybody, with effect on the next request.
- The admin decides who gets in, before they can sign in.

**Non-goals:** open registration, more than one admin, sharing characters between users,
per-user choice of tools, hiding data from whoever runs the server. Expected size: up to
about 20 users.

**It has failed if** one user ever sees a name, ID, count or error that comes from
another user's characters.

## Words

- **User:** someone the admin added. The admin is a user too, with their own characters.
- **Admin:** the one user from the server's settings (`DISCORD_OWNER_ID`, `PANEL_EMAIL`,
  `CF_ACCESS_CLIENT_ID`, which keep their names). Can't be suspended or removed.
- **Member:** any other user.

## Approaches

| Approach | For | Against |
| --- | --- | --- |
| **One SQLite file per user (picked)** | Another user's data is not in the opened file, so no query can return it; existing queries stay | Backups and schema changes cover many files |
| One database, filtered by user | Most common, simple to back up | One forgotten filter leaks |
| Postgres with row-level security | The database enforces the filter | Port of the storage code, one more server to run and secure; still depends on setting the user on every request |
| One container per person | Strongest separation | No single admin page; every person is a new deployment |

The owner picked SQLite files on 2026-12-22, and adding people by Discord ID before they
can sign in over a waiting list.

## Storage

```
/data/eve-mcp.db          shared: users, character claims, audit log, bans, settings, reference data
/data/users/<user id>.db  one user: characters, EVE tokens, skills, queue, sync state, own settings
```

- A user ID is random, made by the server, and never taken from a request.
- Each user file records its user ID. Opening one that names a different user fails.
- Code that serves a user gets that user's store and read-only reference data. It has no
  way to reach the shared database's other tables or another user's file. These are
  separate Go types, so mixing them up does not compile. Only authentication, the admin
  page, the audit log and the sync scheduler know more than one user.
- EVE refresh tokens are sealed with a key per user, derived from `EVE_MCP_SECRET_KEY`
  and the user ID (HKDF-SHA256). A token copied into another user's file can't be opened.
- In-memory caches and locks are keyed by user and character, not character alone.
- **No migration.** Milestone 1 has not been deployed, so there is no data to move. A
  database with the old schema stops the start with a message saying so; nothing is
  deleted.

### One owner per character

The shared database holds a claim (character ID → user) with the character ID as its key.

- Adding a character takes the claim before anything is stored. If somebody else holds
  it, nothing is stored and the page says: "This character can't be added. Ask the
  admin." The admin gets an alert.
- Removing a character or a user frees the claim.
- If a character changes hands in EVE, its old user removes it here first.
- At startup claims are matched with the files: a claim without a character is dropped,
  and a character whose claim belongs to someone else is not synced or served, with an
  alert.

## Signing in to the panel

1. Cloudflare Access checks the email. The app verifies the login itself, as now, and
   looks the email up among the users. An unknown one is refused.
2. Discord login. The Discord account must belong to **the same user** as the email.
3. The session belongs to that user. Every request checks that the user still exists and
   is not suspended.

The EVE sign-in is tied to the session that started it, so a character can't end up with
someone who signed in to the same browser in between.

The US-only rule and address bans apply to members in full. Only the admin gets through
from a banned address.

## Connecting to MCP

1. The Access service token names the user. Each user has their own.
2. The MCP token must be **that user's**. Another user's token, though valid, is refused.
3. The user must not be suspended.
4. The request is served from that user's file. No tool has a parameter for a user.
5. The user's status is checked again just before the answer is sent.

MCP tokens are stored only as SHA-256 hashes and shown **once**, when made. This replaces
"Reveal token": **New token** makes one, shows it, and the old one stops working.

Wrong MCP tokens behind a user's own Access token count towards that user alone: five in
10 minutes over several addresses close MCP for them for 15 minutes, not for everybody.
Failures that Cloudflare Access did not vouch for lock the endpoint for all, as now.

What counts as a failed sign-in:

| Refused because | Address ban | Lockout |
| --- | --- | --- |
| No valid Access login | counts | counts, for everybody |
| Valid service token that belongs to no user, such as a removed one | counts | no |
| Wrong MCP token for that user | counts | counts, for that user |
| Right credentials, but suspended or cut off | no | no |

So a client that keeps retrying during a cut-off is not banned, and works again after it.

Whether location tools are served becomes a setting per user, off by default. No page for
it until there are location tools.

## Pages

Members see **Characters**, **Connect** and **Activity** (their own MCP calls). The admin
also sees **Admin**, and **Audit** with the bans and every user's entries.

```
Admin                                                    [Cut off everyone]

User      Characters   Last MCP use   Status
You       3            2 min ago      active
Friend1   4            1 hour ago     active      [Edit] [Suspend] [Remove]
Friend2   2            3 days ago     suspended   [Edit] [Restore] [Remove]

Add a user
Name [        ]  Discord ID [          ]  Email [            ]
Cloudflare client ID [                    ]                   [Add]
```

- **Add:** refused when the Discord ID, email or client ID already belongs to a user.
- **Edit:** changes the name, Discord ID, email or client ID, for example when a service
  token is replaced. It ends the user's sessions and keeps their data.
- **Suspend:** MCP and panel refuse them from the next request, sessions end, running
  syncs are cancelled and new ones don't start. Data stays. One write is still allowed: a
  new EVE refresh token already on its way, because the old one may be dead by then. **Restore** undoes it, but
  they sign in again.
- **Remove:** asks for the user's name as confirmation. Revokes their EVE grants (best
  effort), deletes their file, claims, token and sessions. If the server stops halfway it
  finishes at the next start; the user is cut off from the first moment.
- **Cut off everyone:** suspends all members and closes MCP for the admin too. The
  admin's panel and syncing go on. It survives a restart. **Let everyone back in** ends
  it, but not suspensions made one by one.

The admin's own entry follows the server's settings: changing `DISCORD_OWNER_ID`,
`PANEL_EMAIL` or `CF_ACCESS_CLIENT_ID` changes the admin's sign-in and keeps their
characters. If a value belongs to a member, the server doesn't start and says why.

**From the server:** `eve-mcp cut-off` does the same as the button, for when the panel is
out of reach.

A member who opens an admin page gets a 404.

**What the admin sees of members:** name, Discord ID, email, client ID, number of
characters, last use, and per MCP call the time, tool, result, address, country and size.
Not shown: character names, call arguments, game data, MCP tokens. Alerts about members
name the user, not the character. This limits the panel only: whoever runs the server
holds the keys and could read everything, and the README tells members so.

**Local door:** the admin only. It can suspend, restore and cut off everyone. It can't
add or remove users, make tokens or add characters, because it is plain HTTP.

## Sync

One worker serves all users and takes turns between them, so a user with many characters
can't hold up the others. When ESI limits the server, everybody pauses, as now.

## Cloudflare and onboarding

Adding a person takes these steps, which the README will list:

1. They send the admin their Discord ID and the email of their Cloudflare login.
2. In Cloudflare: make a service token for them, add it to the MCP application's policy,
   and add their email to the panel application's members policy.
3. On the Admin page: add them.
4. Send them the service token's ID and secret privately. The app never stores the secret.
5. They sign in, add characters, make an MCP token and set up their client.

The panel application gets two Allow policies: one for the admin's email that requires the
YubiKey-backed login method, one for members' emails. Members may use GitHub or Google,
with two-factor login on. The emailed one-time PIN stays off. After removing somebody in the app,
the admin also deletes their service token and email in Cloudflare. The app already
refuses them without that.

## Backups

The script backs up the shared database and every user file into one encrypted archive;
restoring puts all of them back. A backup also holds old decisions: removed users,
suspensions lifted or not yet made, replaced MCP tokens. So the restore steps run
`eve-mcp cut-off` before the server starts, and the admin checks the users before letting
everyone back in. A user file without a user in the shared database is
reported at startup, not opened and not deleted. A removed user's data stays in backups
until they expire (30 days by default).

## Tests that decide whether it is done

Two members and the admin, several characters each, with recognisable values in every
field:

- Every MCP tool and every panel route, called as one user with the other's character
  names, labels and IDs: the answer contains none of the other's values and is the same
  as for a character that doesn't exist. The list of tools and routes comes from the
  server, so a new one is covered or the test fails.
- Every pairing of Access login, Discord account, service token and MCP token from
  different users is refused.
- Suspend, remove and cut-off during a running MCP call and a running sync: no data comes
  out and nothing is written afterwards, except the refresh token above on a suspend or
  cut-off.
- Two users claiming one character at the same moment: one gets it.
- A swapped or renamed user file is refused; a sealed token moved between users can't be
  opened.
- Cut-off and a half-finished removal survive a restart.
- Backup and restore with several users.

As before: tests first, each control checked by breaking it on a copy, and the existing
suite stays green.

## Security documents

To change in `docs/security` with the code: SEC-06 (known users instead of one email),
SEC-08 (same user as the Access login), SEC-09 (admin only), SEC-10 to SEC-14 (per user),
SEC-16 (user on each entry), SEC-17 (exception for the admin only), SEC-31 (new policies),
SEC-41 (key per user), SEC-42 (all files). New requirements: isolation between users, one
owner per character, suspend/remove/cut-off, what the admin sees. The threat model gains
the curious or compromised member as an attacker, and "members trust the host" as an
accepted risk.

## Left to the builder

Package and type names, how open files are managed, page layout and wording beyond the
sketch, the order of the work.
