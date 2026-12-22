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
- **Admin:** the one user from the server's settings (`DISCORD_OWNER_ID` and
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

Discord is the only login (the owner's decision, 2026-12-22). The Cloudflare Access login
in front of the panel goes, and with it `PANEL_EMAIL` and `CF_ACCESS_PANEL_AUD`. The
tunnel, the US-only rules and the address bans stay.

1. **Discord login.** The account must belong to a user who is not suspended, and must have
   two-factor login on, which Discord reports. Everybody else is refused.
2. **The session belongs to that user.** Every request checks that the user still exists
   and is not suspended.

Without a session only the login page, its Discord callback and static files answer. This
code now faces the internet by itself, so:

- A Discord account that is not a user, or a code Discord rejects, counts as a failed
  sign-in: an alert, and the fifth in 24 hours bans the address. A visit without a session
  does not count.
- A Cloudflare rate limit covers the panel's login addresses as well as `/mcp`.
- A banned address can't sign in, the admin's included: nobody is known before the login.
  A browser where the admin is already signed in still gets through. Otherwise the admin
  uses another network or the local door to lift the ban.

**EVE sign-in.** A signed-in user adds their own characters with EVE's login, as now. The
background sync starts at once and keeps going by itself. The EVE sign-in is tied to the
session that started it, so a character can't end up with someone who signed in to the
same browser in between.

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
| MCP: no valid Access token | counts | counts, for everybody |
| Panel: Discord account that is not a user, or a rejected code | counts | no |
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
Name [        ]  Discord ID [          ]  Cloudflare client ID [          ]  [Add]
```

- **Add:** refused when the Discord ID or client ID already belongs to a user.
- **Edit:** changes the name, Discord ID or client ID, for example when a service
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

The admin's own entry follows the server's settings: changing `DISCORD_OWNER_ID`
or `CF_ACCESS_CLIENT_ID` changes the admin's sign-in and keeps their
characters. If a value belongs to a member, the server doesn't start and says why.

**From the server:** `eve-mcp cut-off` does the same as the button, for when the panel is
out of reach.

A member who opens an admin page gets a 404.

**What the admin sees of members:** name, Discord ID, client ID, number of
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

1. They send the admin their Discord ID and turn on two-factor login at Discord.
2. In Cloudflare: make a service token for them and add it to the MCP application's policy.
3. On the Admin page: add them.
4. Send them the service token's ID and secret privately. The app never stores the secret.
5. They sign in with Discord, add characters, make an MCP token and set up their client.

After removing somebody in the app, the admin also deletes their service token in
Cloudflare. The app already refuses them without that.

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
- Every pairing of service token and MCP token from different users is refused.
- Without a session, every panel route but the login answers nothing but the redirect to it.
- A Discord account that is not a user, is suspended or has no two-factor login gets no
  session.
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

To change in `docs/security` with the code: SEC-03 and SEC-06 (no Access application for
the panel), SEC-08 (the only panel login, for known users with two-factor login), SEC-09
(admin only), SEC-10 to SEC-14 (per user), SEC-16 (user on each entry), SEC-17 and SEC-18
(no exception before the login), SEC-30 and SEC-31 (new Cloudflare setup), SEC-41 (key per
user), SEC-42 (all files). New requirements: isolation between users, one
owner per character, suspend/remove/cut-off, what the admin sees. The threat model gains
the curious or compromised member as an attacker, and "members trust the host" as an
accepted risk.

## What comes after this

The owner wants everything EVE's API can do for a character, reading and writing
(2026-12-22). That is too much for one step. This design covers several users only, with
today's data and permissions. The rest follows in this order, each with its own design:

1. **All personal data:** assets, wallet, orders, industry, planets, contracts, mail,
   contacts, calendar, killmails and the rest. Takes in milestones 2 and 3.
2. **Writing:** fittings, waypoints, opening windows, contacts, mail, calendar replies,
   fleets. It needs the lists from step 1. It replaces the rule that no tool acts on the
   outside world (SEC-22) and needs its own threat model. Proposed: off until a user turns
   on a kind of write for a character; waypoints, windows and saving a fitting run
   directly; mail, contacts, fleets and deletions wait for a yes on the panel.
3. **Corporation data,** for characters whose roles in the game allow it.

EVE permissions are asked for when a step needs them, not ahead of it: a token that can
send mail before anything uses it is only a risk. So existing characters sign in at EVE
again when a later step adds permissions. EVE's API can't change the skill queue, market
orders, industry jobs or contracts, or move items or ISK (checked against its published
description on 2026-12-22).

## Left to the builder

Package and type names, how open files are managed, page layout and wording beyond the
sketch, the order of the work.
