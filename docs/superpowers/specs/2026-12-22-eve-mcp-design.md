# eve-mcp design

> Changed after this was written: the panel is no longer LAN-only behind Caddy. It is
> reached through Cloudflare, like the MCP endpoint. The server has several users, see
> `2026-12-22-multi-user-design.md`. `docs/security` is current.

Living design doc: https://claude.ai/artifact/3ERZKR8XNHvQqnLu5PNM2W (this file is the
repo copy of its decisions as of 2026-12-22; the doc wins where they differ).

## Goal

A self-hosted server on the home server that keeps read-only ESI data for all of my
EVE characters current and exposes it to Claude Code and Codex as one MCP server. A
small admin panel, reachable only from my desktop's IP, is where I sign characters in
and copy the MCP connection details. The MCP endpoint is public through Cloudflare
(Tunnel + Access); the admin panel is LAN-only. Hard requirement: none of the data
leaks. 3 characters today, maybe 1–2 more later. Domain: the same one eve-threat-server
uses (panel `eve.<domain>`, LAN-only DNS; MCP `eve-mcp.<domain>`, via the tunnel).

**Security documents win over this file on any conflict:** `docs/security/threat-model.md`,
`docs/security/security-architecture.md`, `docs/security/security-requirements.md`.

## Access and security

Summary only; see `docs/security/`. Two loopback listeners: the panel (behind LAN-only
Caddy, IP-allowlisted, plus a full-tool-set `/mcp`) and the public MCP listener (behind
cloudflared + Cloudflare Access service-token auth; the app re-verifies the Access JWT
and a bearer token; public tool set only, no live location by default).

1. Panel: LAN only; the desktop has a UniFi DHCP reservation.
2. App IP allowlist: every request is checked against `ALLOWED_IPS` (comma-separated)
   and gets a bare 403 otherwise. The check uses the TCP peer address;
   `X-Forwarded-For` is believed only when the peer is in `TRUSTED_PROXY`.
3. `/mcp` also requires `Authorization: Bearer <token>`. The panel generates, shows
   and rotates the token.
4. EVE refresh tokens are encrypted at rest with AES-GCM under `EVE_MCP_SECRET_KEY`
   (32 bytes, hex).

EVE SSO accepts plain-http callbacks only for `localhost`, so the panel is served over
HTTPS: Caddy with a Cloudflare DNS-01 cert for `eve.<domain>`, a UDR local DNS record
pointing at the home server's LAN IP. Callback: `https://eve.<domain>/callback`.

## Admin panel

Server-rendered pages (`html/template`, a little htmx, no build step):
Characters (home), Connect, Settings, Dashboard (milestone 4).
Characters: one card per character (portrait, name, corp/alliance, total SP, queue end,
token status, last sync per data type); actions Add character (EVE SSO), Sync now,
Remove (deletes data, revokes refresh token), account label.
Connect: MCP URL, bearer token (hidden until clicked), Claude Code and Codex snippets,
Rotate token.

## EVE SSO

Authorization-code flow with a random `state` tied to a short-lived cookie; code
exchanged for tokens; access-token JWT verified against EVE's JWKS (character ID, name,
scopes). Refresh token encrypted and stored; access tokens (~20 min) refreshed on
demand; a rotated refresh token is always saved. EVE app type: Authentication & API
Access. Scopes:

```
esi-skills.read_skills.v1 esi-skills.read_skillqueue.v1 esi-clones.read_clones.v1
esi-clones.read_implants.v1 esi-assets.read_assets.v1 esi-universe.read_structures.v1
esi-wallet.read_character_wallet.v1 esi-markets.read_character_orders.v1
esi-industry.read_character_jobs.v1 esi-characters.read_blueprints.v1
esi-planets.manage_planets.v1 esi-location.read_location.v1
esi-location.read_ship_type.v1 esi-location.read_online.v1
esi-fittings.read_fittings.v1 esi-characters.read_loyalty.v1
```

## Data sync

Each (character, endpoint) pair is scheduled from the response's `Expires` header and
sent with `If-None-Match`. One worker pool; pauses on low error budget, honours
`Retry-After` on 429/420, stops calling for a character whose token is revoked. Every
request carries a User-Agent naming the app. Location/ship polled every 15–30 s while
online (online checked every 60 s), nothing while offline. Refresh on read: a tool that
reads data older than its cache window fetches it first. Reference data from EVE Ref
(`https://data.everef.net/reference-data/reference-data-latest.tar.xz`) at startup and
daily. Storage: SQLite (WAL) via `modernc.org/sqlite`.

## MCP tools (all milestones)

list_characters, get_skills, get_skill_queue, can_fly, plan_skills, find_assets,
assets_summary, wallet, market_orders, industry, where_is_everyone, net_worth_history,
daily_brief, blueprint_profits, build_plan. Every result carries `data_as_of`; results
are capped with a count of what was left out.

## Stack

Go, official MCP Go SDK (`github.com/modelcontextprotocol/go-sdk`) over Streamable HTTP
at `/mcp`, SQLite, Caddy, image `ghcr.io/coop25/eve-mcp`. ESI client copied from
eve-threat-server `internal/esi`. Env: `EVE_CLIENT_ID`, `EVE_CLIENT_SECRET`,
`EVE_CALLBACK_URL`, `EVE_MCP_SECRET_KEY`, `ALLOWED_IPS`, `TRUSTED_PROXY`,
`PANEL_LISTEN_ADDR`, `PANEL_HOST`, `MCP_LISTEN_ADDR`, `PUBLIC_MCP_URL`,
`CF_ACCESS_TEAM_DOMAIN`, `CF_ACCESS_AUD`, `CF_ACCESS_CLIENT_ID`, `ALERT_DISCORD_WEBHOOK`,
`DATA_DIR`, `REFDATA_URL`.

## Milestones

1. Skeleton: config, IP allowlist, SQLite, EVE SSO add/remove, Characters page with
   skills and skill queue synced; MCP tools list_characters, get_skills,
   get_skill_queue, can_fly.
2. Assets, wallet with kept journal, market orders, Jita prices; find_assets,
   assets_summary, wallet, market_orders.
3. Industry jobs, blueprints, PI, location, clones, fittings, LP; industry,
   where_is_everyone, plan_skills.
4. Net-worth snapshots, play sessions, net_worth_history, daily_brief, income
   dashboard, token rotation polish.
5. Industry planner: blueprint_profits, build_plan.
