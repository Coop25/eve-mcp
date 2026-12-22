# eve-mcp

A self-hosted server that keeps my EVE Online characters' data synced from ESI and
serves it to Claude Code and Codex as an MCP server. Characters are signed in on an
admin panel. Panel and MCP endpoint are both reached through Cloudflare Tunnel, behind
Cloudflare Access. Everything it asks ESI for is read-only.

MCP tools so far: `list_characters`, `get_skills`, `get_skill_queue`, `can_fly`.

## Security model

Read these before changing anything; they win over every other document:
[threat model](docs/security/threat-model.md),
[architecture](docs/security/security-architecture.md),
[requirements](docs/security/security-requirements.md) (the SEC-nn numbers below).

| Listener | Bind | Address | Who gets in |
| --- | --- | --- | --- |
| Panel | `127.0.0.1:8090` | `https://eve.<domain>` | me, by Cloudflare Access login and then Discord login |
| MCP | `127.0.0.1:8091` | `https://eve-mcp.<domain>/mcp` | the Access service token plus the app's bearer token |

The app checks Cloudflare's signature on every request itself, so it stays closed if
Access is ever misconfigured. Everything must come from the US: any other country bans
the address on sight. Five failed sign-ins from one address in a day ban it too. Bans
last until you lift them on the panel's Audit page, which your own login can open even
from a banned address. Five failures in 10 minutes spread over several addresses lock
the MCP endpoint for 15 minutes.

After rotating the bearer token, update `EVE_MCP_TOKEN` and restart the clients before
using them, or their old token gets your own address banned.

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

Create both Access applications *before* the tunnel, so neither hostname is ever
reachable without one.

1. **Login method** (Zero Trust > Integrations or Settings > Authentication, depending on
   the dashboard version): add one for an account that has a YubiKey, such as GitHub.
2. **Panel application**, self-hosted, on `eve.<domain>` (the whole host, no path):
   - exactly one policy: action **Allow**, include **Emails** with only your address
   - only the login method from step 1; turn off one-time PIN, which is only as safe as
     your mailbox
   - session duration 24 hours or less, cookie SameSite **Lax** if you set it
   - its AUD tag goes into `CF_ACCESS_PANEL_AUD`, your address into `PANEL_EMAIL`
3. **Service token** (Access > Service credentials). Keep the client ID and secret; the
   secret is shown once.
4. **MCP application**, self-hosted, on `eve-mcp.<domain>`, with exactly one policy:
   action **Service Auth**, include that one service token. No login methods, no bypass.
   Its AUD tag goes into `CF_ACCESS_AUD`.
5. **Tunnel** with two public hostnames: `eve.<domain>` → `http://127.0.0.1:8090` and
   `eve-mcp.<domain>` → `http://127.0.0.1:8091`. The catch-all stays `http_status:404`.
   Copy the tunnel token.
6. **WAF rate limit** on `eve-mcp.<domain>/mcp`: block above 120 requests per minute
   per IP. Plans that only offer 10-second periods: 20 per 10 seconds.
7. **WAF custom rule**, action Block:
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
- [ ] SEC-31: each Access application has its one policy. In a private window
      `https://eve.<domain>` shows Cloudflare's login, and another account is refused.
      `curl -i https://eve-mcp.<domain>/mcp` without headers is refused by Cloudflare.
      Both WAF rules are on.
- [ ] SEC-32: `docker inspect -f '{{.Config.User}} {{.HostConfig.ReadonlyRootfs}} {{.HostConfig.CapDrop}} {{.HostConfig.SecurityOpt}} {{.HostConfig.PidsLimit}} {{.HostConfig.Memory}}' eve-mcp-app-1`
      prints `65532:65532 true [ALL] [no-new-privileges:true] 128 536870912`.
- [ ] `sudo ss -ltnp` on the home server shows 8090, 8091 and 20241 (cloudflared metrics)
      on 127.0.0.1 only, and nothing on 47615.
- [ ] Reveal the token on the panel: a `token_revealed` alert arrives in Discord.

### Accounts (SEC-60, SEC-61)

- [ ] Hardware-key 2FA (YubiKey) on Cloudflare, GitHub, the EVE account that owns the
      developer application, the account you sign in to the panel with, and Discord.
- [ ] Cloudflare notification for Access policy changes, by email.
- [ ] MCP credentials only in environment variables on the desktop, as below.

## If Cloudflare is down: the local door

Set `LOCAL_PANEL_URL=http://<server LAN IP>:47615` once (any unusual port will do; give
the server a fixed address). When you need it, on the home server:

```sh
docker compose --env-file .env -f deploy/compose.yml exec app /eve-mcp local-access       # open for 30 minutes
docker compose --env-file .env -f deploy/compose.yml exec app /eve-mcp local-access off   # shut it now
```

Then open that address from the LAN and sign in with Discord. The connection is not
encrypted, so revealing the token and adding characters work only at the normal address.
A lockout is no reason to use it: that closes the MCP endpoint, not the panel. If the
server runs a firewall, allow the port from the LAN only.

## Connect Claude Code and Codex

Set three user environment variables on the desktop: `EVE_MCP_TOKEN` (panel >
Connect > Reveal token), `EVE_CF_ID` and `EVE_CF_SECRET` (the Access service token).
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

## Backups

`scripts/backup.sh` writes an `age`-encrypted copy of the database and never touches
`.env` (SEC-42). It needs `sqlite3` and `age` on the home server. Create the key pair
with `age-keygen` on another machine, keep the private key offline, and run it nightly
as root:

```
15 4 * * * root BACKUP_AGE_RECIPIENT=age1... /opt/eve-mcp/scripts/backup.sh
```

To restore, on the home server as root, from the repository root:

```sh
age -d -i key.txt -o eve-mcp.db <file>.age
docker compose --env-file .env -f deploy/compose.yml stop app
dir=$(docker volume inspect -f '{{.Mountpoint}}' eve-mcp_eve-mcp-data)
rm -f "$dir"/eve-mcp.db-wal "$dir"/eve-mcp.db-shm   # they belong to the old database
install -o 65532 -g 65532 -m 600 eve-mcp.db "$dir/eve-mcp.db" && rm eve-mcp.db
docker compose --env-file .env -f deploy/compose.yml start app
```

`EVE_MCP_SECRET_KEY` must be the one the backup was made with. Take the private key
off the server again afterwards.

If something leaked, follow
[section 10 of the architecture](docs/security/security-architecture.md#10-if-something-leaks).

## Development

Go 1.26; the right toolchain downloads itself.

```sh
pipx install pre-commit && pre-commit install          # secret scan on every commit
go vet ./... && go test -race ./...
```

Tests generate every key at run time. Never put a real secret in the repository, not
even in a test. New MCP tools are not served until they are tagged `Public` after a
review (SEC-20).
