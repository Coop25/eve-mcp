# eve-mcp

A self-hosted server that keeps EVE Online characters' data synced from ESI and serves it
to Claude Code and Codex as an MCP server. It has one admin and any number of members the
admin adds. Each signs in to the panel with Discord, adds their own characters and gets
their own MCP token, which reaches those characters and no others. Everything is reached
through Cloudflare Tunnel, and everything it asks ESI for is read-only.

MCP tools so far: `list_characters`, `get_skills`, `get_skill_queue`, `can_fly`.

## Security model

Read these before changing anything; they win over every other document:
[threat model](docs/security/threat-model.md),
[architecture](docs/security/security-architecture.md),
[requirements](docs/security/security-requirements.md) (the SEC-nn numbers below).

| Listener | Bind | Address | Who gets in |
| --- | --- | --- | --- |
| Panel | `127.0.0.1:8090` | `https://eve.<domain>` | users the admin added, by Discord login with two-factor authentication |
| MCP | `127.0.0.1:8091` | `https://eve-mcp.<domain>/mcp` | a user's Access service token plus the same user's MCP token |

The app checks Cloudflare's signature on every MCP request itself, so that endpoint
stays closed if Access is ever misconfigured. The panel has no Access login in front of
it: Discord is its only lock, so protect that account well. Everything must come from
the US: any other country bans the address on sight. Five failed sign-ins from one
address in a day ban it too. Bans last until the admin lifts them on the Audit page. A
browser where the admin is already signed in can open it from a banned address; signing
in from one doesn't work, so use another network or the local door then. Five failures
in 10 minutes spread over several addresses lock the MCP endpoint for 15 minutes: for
one user if their service token was used, otherwise for everybody.

After making a new MCP token, update `EVE_MCP_TOKEN` and restart the clients before
using them, or the old token gets your own address banned.

Security alerts go to Discord; the
[architecture](docs/security/security-architecture.md#3-lockout-rate-limits-alerts)
lists them. An alert for something you didn't do on the panel means someone else is in.

## Deploy

### 1. EVE developer application

At <https://developers.eveonline.com/applications> create an application:

- Connection type: **Authentication & API Access**
- Callback URL: `https://eve.<domain>/callback`
- Scopes, exactly these 16:

```
esi-skills.read_skills.v1 esi-skills.read_skillqueue.v1 esi-clones.read_clones.v1
esi-clones.read_implants.v1 esi-assets.read_assets.v1 esi-universe.read_structures.v1
esi-wallet.read_character_wallet.v1 esi-markets.read_character_orders.v1
esi-industry.read_character_jobs.v1 esi-characters.read_blueprints.v1
esi-planets.manage_planets.v1 esi-location.read_location.v1
esi-location.read_ship_type.v1 esi-location.read_online.v1
esi-fittings.read_fittings.v1 esi-characters.read_loyalty.v1
```

### 2. Cloudflare

Create the Access application *before* the tunnel, so the MCP hostname is never reachable
without it.

1. **Service token** (Access > Service credentials) for yourself. Keep the client ID and
   secret; the secret is shown once. The client ID goes into `CF_ACCESS_CLIENT_ID`.
2. **MCP application**, self-hosted, on `eve-mcp.<domain>`, with exactly one policy:
   action **Service Auth**, include that service token and later one per member, each by
   name. Never "any service token". No login methods, no bypass. Its AUD tag goes into
   `CF_ACCESS_AUD`.
3. **Tunnel** with two public hostnames: `eve.<domain>` → `http://127.0.0.1:8090` and
   `eve-mcp.<domain>` → `http://127.0.0.1:8091`. The catch-all stays `http_status:404`.
   Copy the tunnel token.
4. **WAF rate limit** on the MCP endpoint and the panel's sign-in: requests where
   `http.request.uri.path eq "/mcp" or starts_with(http.request.uri.path, "/login")`,
   block above 120 per minute per IP. Plans that only offer 10-second periods: 20 per 10
   seconds.
5. **WAF custom rule**, action Block:
   `(http.host in {"eve.<domain>" "eve-mcp.<domain>"} and ip.src.country ne "US")`. The
   app bans those addresses itself; this stops them before they reach the house. Keep
   **Network > IP Geolocation** on: without the country header the app refuses everyone.

Never forward ports 80 or 443 to the home server; the tunnel only connects outwards.

### 3. Discord

1. At <https://discord.com/developers/applications> create an application. Its client ID
   and secret (OAuth2 page) go into `DISCORD_CLIENT_ID` and `DISCORD_CLIENT_SECRET`.
2. On the same page add the redirects `https://eve.<domain>/login/callback` and, for the
   local door, `http://<server LAN IP>:47615/login/callback`. They must match exactly.
3. `DISCORD_OWNER_ID`: turn on Settings > Advanced > Developer Mode in Discord,
   right-click your name, **Copy User ID**.
4. A webhook in a private channel for `ALERT_DISCORD_WEBHOOK`.

### 4. Start it

```sh
cp .env.example .env && chmod 600 .env   # then fill it in
openssl rand -hex 32                     # EVE_MCP_SECRET_KEY
docker compose --env-file .env -f deploy/compose.yml up -d --build
docker compose --env-file .env -f deploy/compose.yml logs app
```

Put an offline copy of `EVE_MCP_SECRET_KEY` in the password manager. Then open
`https://eve.<domain>`, sign in and add the characters.

### 5. Check it (every time the deployment changes)

- [ ] SEC-30: the tunnel has the two hostnames above, then 404. The router forwards no
      ports.
- [ ] SEC-31: the Access application has its one policy. In a private window
      `https://eve.<domain>` shows the panel's Discord sign-in, and a Discord account
      that is not a user is refused.
      `curl -i https://eve-mcp.<domain>/mcp` without headers is refused by Cloudflare.
      Both WAF rules are on.
- [ ] SEC-32: `docker inspect -f '{{.Config.User}} {{.HostConfig.ReadonlyRootfs}} {{.HostConfig.CapDrop}} {{.HostConfig.SecurityOpt}} {{.HostConfig.PidsLimit}} {{.HostConfig.Memory}}' eve-mcp-app-1`
      prints `65532:65532 true [ALL] [no-new-privileges:true] 128 536870912`.
- [ ] `sudo ss -ltnp` on the home server shows 8090, 8091 and 20241 (cloudflared metrics)
      on 127.0.0.1 only, and nothing on 47615.
- [ ] Make a token on the panel: a `token_created` alert arrives in Discord.
- [ ] With a second user: neither sees the other's characters on the panel or through MCP.

### Accounts (SEC-60, SEC-61)

- [ ] Hardware-key 2FA (YubiKey) on Cloudflare, GitHub, the EVE account that owns the
      developer application, and Discord. Discord is the panel's only login.
- [ ] Cloudflare notification for Access policy changes, by email.
- [ ] MCP credentials only in environment variables on the desktop, as below.

## If Cloudflare is down: the local door

Set `LOCAL_PANEL_URL=http://<server LAN IP>:47615` once (any unusual port will do; give
the server a fixed address). When you need it, on the home server:

```sh
docker compose --env-file .env -f deploy/compose.yml exec app /eve-mcp local-access       # open for 30 minutes
docker compose --env-file .env -f deploy/compose.yml exec app /eve-mcp local-access off   # shut it now
```

Then open that address from the LAN and sign in with Discord. Only the admin can. The
connection is not encrypted, so making a token, adding characters and adding, editing or
removing users work only at the normal address.
A lockout is no reason to use it: that closes the MCP endpoint, not the panel. If the
server runs a firewall, allow the port from the LAN only.

## Connect Claude Code and Codex

Set three user environment variables on the desktop: `EVE_MCP_TOKEN` (panel >
Connect > New token, shown once), `EVE_CF_ID` and `EVE_CF_SECRET` (your
Access service token; members get theirs from the admin).
The Connect page has these snippets with the real URLs filled in.

Claude Code. Keep the **single** quotes: in double quotes the shell replaces the
variables and the secrets themselves end up in Claude's config file.

```sh
claude mcp add --scope user --transport http eve https://eve-mcp.<domain>/mcp --header 'Authorization: Bearer ${EVE_MCP_TOKEN}' --header 'CF-Access-Client-Id: ${EVE_CF_ID}' --header 'CF-Access-Client-Secret: ${EVE_CF_SECRET}'
```

Afterwards check that `~/.claude.json` contains `${EVE_MCP_TOKEN}` and not the token.

Codex, in `~/.codex/config.toml`:

```toml
[mcp_servers.eve]
url = "https://eve-mcp.<domain>/mcp"
bearer_token_env_var = "EVE_MCP_TOKEN"
env_http_headers = { "CF-Access-Client-Id" = "EVE_CF_ID", "CF-Access-Client-Secret" = "EVE_CF_SECRET" }
```

## Users

To add somebody:

1. They send you their Discord ID (Settings > Advanced > Developer Mode, right-click their
   own name, **Copy User ID**) and turn on two-factor authentication in Discord.
2. In Cloudflare make a service token for them and add it to the MCP application's policy.
3. On the panel's Admin page add them: name, Discord ID, the token's client ID.
4. Send them the token's ID and secret privately. The app never stores the secret.
5. They sign in at `https://eve.<domain>`, add their characters, make an MCP token and set
   up their client as above.

What you can do about a user, on the Admin page:

- **Suspend** stops their panel, MCP and syncing at the next request and keeps their data.
- **Remove** deletes their data and revokes their EVE tokens. Afterwards delete their
  service token in Cloudflare too. Backups keep their data until they expire.
- **Cut off everyone** stops all members, and MCP for you as well. If the panel is out of
  reach, run it on the server:
  `docker compose --env-file .env -f deploy/compose.yml exec app /eve-mcp cut-off`

Members should know: the panel doesn't show you their characters or what they ask, but
whoever runs the server holds the keys and could read all of it.

## Backups

`scripts/backup.sh` writes one `age`-encrypted archive with all users' data and never
touches `.env` (SEC-42). It needs `sqlite3` and `age` on the home server. Create the key pair
with `age-keygen` on another machine, keep the private key offline, and run it nightly
as root:

```
15 4 * * * root BACKUP_AGE_RECIPIENT=age1... /opt/eve-mcp/scripts/backup.sh
```

To restore, on the home server as root, from the repository root:

```sh
new=$(mktemp -d) old=$(mktemp -d)
age -d -i key.txt <file>.tar.age | tar -x -C "$new"
ls "$new"                                # eve-mcp.db and users; if not, stop here
compose="docker compose --env-file .env -f deploy/compose.yml"
$compose stop app
dir=$(docker volume inspect -f '{{.Mountpoint}}' eve-mcp_eve-mcp-data)
mv "$dir"/* "$old"/                      # all of it: -wal files belong to their database
cp -R "$new"/. "$dir"/ && chown -R 65532:65532 "$dir" && chmod -R go= "$dir"
$compose run --rm app cut-off            # nobody gets in before you looked
$compose start app
```

A backup brings back old decisions: people you removed since, suspensions you made since,
MCP tokens that were replaced. So sign in, put the users right on the Admin page, and only
then choose **Let everyone back in**. Then delete `$new` and `$old`.

`EVE_MCP_SECRET_KEY` must be the one the backup was made with. Take the private key
off the server again afterwards.

If something leaked, follow
[section 11 of the architecture](docs/security/security-architecture.md#11-if-something-leaks).

## Development

Go 1.26; the right toolchain downloads itself.

```sh
pipx install pre-commit && pre-commit install          # secret scan on every commit
go vet ./... && go test -race ./...
```

Tests generate every key at run time. Never put a real secret in the repository, not
even in a test. New MCP tools are not served until they are tagged `Public` after a
review (SEC-20).
