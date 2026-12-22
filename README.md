# eve-mcp

A self-hosted server that keeps my EVE Online characters' data synced from ESI and
serves it to Claude Code and Codex as an MCP server. Characters are signed in on an
admin panel that only my LAN can reach; the MCP endpoint is public through Cloudflare
Tunnel and Access. Everything it asks ESI for is read-only.

MCP tools so far: `list_characters`, `get_skills`, `get_skill_queue`, `can_fly`.

## Security model

Read these before changing anything; they win over every other document:
[threat model](docs/security/threat-model.md),
[architecture](docs/security/security-architecture.md),
[requirements](docs/security/security-requirements.md) (the SEC-nn numbers below).

| Listener | Bind | Reached through | Serves |
| --- | --- | --- | --- |
| Panel | Unix socket (`127.0.0.1:8090` outside Docker) | Caddy, `https://eve.<domain>`, LAN only | panel and `/mcp` with every tool |
| Public MCP | `127.0.0.1:8091` | cloudflared, `https://eve-mcp.<domain>` | `/mcp` with public tools only |

A public call needs the Cloudflare Access service token, an Access JWT the app checks
itself, and the app's bearer token. It must also come from the US: any other country
bans the address on sight. Five failed sign-ins from one address in a day ban it too.
Bans last until you lift them on the panel's Audit page. Five failures in 10 minutes
spread over several addresses lock the public listener for 15 minutes.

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

### 2. LAN

In UniFi, give the desktop a DHCP reservation (its address goes into `ALLOWED_IPS`)
and add a **local** DNS record `eve.<domain>` pointing at the home server's LAN IP.
Never create a record for `eve.<domain>` in Cloudflare, and never forward ports 80 or
443 to the home server.

### 3. Cloudflare

1. **API token** for Caddy's certificate: Zone > Zone > Read and Zone > DNS > Edit, on
   this zone only.
2. **Service token** (Zero Trust > Access > Service credentials). Keep the client ID
   and secret; the secret is shown once.
3. **Access application**, self-hosted, on `eve-mcp.<domain>`, with exactly one
   policy: action **Service Auth**, include that one service token. No login methods,
   no bypass. Note its AUD tag. Create this *before* the tunnel route, so the
   hostname is never reachable without it.
4. **Tunnel** with one public hostname: `eve-mcp.<domain>` → `http://127.0.0.1:8091`.
   The catch-all stays `http_status:404`. Copy the tunnel token.
5. **WAF rate limit** on `eve-mcp.<domain>/mcp`: block above 120 requests per minute
   per IP. Plans that only offer 10-second periods: 20 per 10 seconds.
6. **WAF custom rule**, action Block:
   `(http.host eq "eve-mcp.<domain>" and ip.src.country ne "US")`. The app bans those
   addresses itself; this stops them before they reach the house. Keep **Network > IP
   Geolocation** on: without the country header the app refuses everyone.

### 4. Start it

```sh
cp .env.example .env && chmod 600 .env   # then fill it in
openssl rand -hex 32                     # EVE_MCP_SECRET_KEY
docker compose --env-file .env -f deploy/compose.yml up -d --build
docker compose --env-file .env -f deploy/compose.yml logs app
```

Put an offline copy of `EVE_MCP_SECRET_KEY` in the password manager. Then open
`https://eve.<domain>` from the desktop and add the characters.

### 5. Check it (every time the deployment changes)

- [ ] SEC-30: the tunnel has the one hostname above, then 404. From a phone off
      Wi-Fi, `eve.<domain>` does not resolve; Cloudflare DNS has no record for it.
- [ ] SEC-31: the Access application has one Service Auth policy with one token.
      `curl -i https://eve-mcp.<domain>/mcp` without headers is refused by
      Cloudflare. Both WAF rules are on.
- [ ] SEC-32: `docker inspect -f '{{.Config.User}} {{.HostConfig.ReadonlyRootfs}} {{.HostConfig.CapDrop}} {{.HostConfig.SecurityOpt}} {{.HostConfig.PidsLimit}} {{.HostConfig.Memory}}' eve-mcp-app-1`
      prints `65532:65532 true [ALL] [no-new-privileges:true] 128 536870912`.
- [ ] `sudo ss -ltnp` on the home server shows 8091 and 20241 (cloudflared metrics) on
      127.0.0.1 only, and no 8090. Of these containers only Caddy listens beyond loopback.
- [ ] SEC-07: `sudo ls -lan $(docker volume inspect -f '{{.Mountpoint}}' eve-mcp_panel-socket)`
      shows `panel.sock` as `srw-rw----`, owned by 65532.
- [ ] Reveal the token on the panel: a `token_revealed` alert arrives in Discord.

### Accounts (SEC-60, SEC-61)

- [ ] Hardware-key 2FA (YubiKey) on Cloudflare, GitHub and the EVE account that owns
      the developer application.
- [ ] Cloudflare notification for Access policy changes, by email.
- [ ] MCP credentials only in environment variables on the desktop, as below.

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
even in a test. New MCP tools are LAN-only unless they are tagged `Public` after a
review (SEC-20).
