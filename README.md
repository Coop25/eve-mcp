# eve-mcp

A server you run at home that lets Claude, ChatGPT and Codex answer questions about your EVE
Online characters. It keeps their data up to date from EVE's official API (ESI) and hands it
over through MCP, the protocol those programs use to reach outside tools. It only reads, unless
you let it do things in the game for a character; most of those wait for your approval on the
panel each time.

You are the admin and decide who else may use it. Everybody logs in with Discord, adds their
own characters, and connects their own Claude, ChatGPT or Codex. Each person reaches their own
characters and nobody else's.

[What it can do](#what-it-can-do) · [Switches](#switches) ·
[What EVE's API can't do](#what-eves-api-cant-do)

**Setting up:** [what you need](#what-you-need) ·
[EVE](#1-eve-application) · [Discord](#2-discord-application) ·
[Cloudflare](#3-cloudflare) · [start it](#4-start-it) · [first login](#5-first-login) ·
[connect a client](#6-connect-claude-chatgpt-or-codex) · [checklist](#7-checklist)

**Running it:** [people](#people) · [what the admin can see](#what-the-admin-can-and-cannot-see) ·
[backups](#backups) · [upgrading from v0.1.0](#upgrading-from-v010) · [local door](#if-cloudflare-is-down-the-local-door) ·
[if something leaked](#if-something-leaked) · [development](#development)

## What it can do

You ask in your own words, and the program you connected picks the tool.

| About | Tools |
| --- | --- |
| Characters and skills | `list_characters`, `get_character_sheet`, `get_skills`, `get_skill_queue`, `can_fly`, `plan_skills`, `check_fit`, `find_modules`, `get_fittings`, `get_standing_and_loyalty`, `get_kills`, `get_activities`, `plan_route` |
| Mining fleet and skill advice | `plan_mining_fleet`, `rank_skills` |
| Assets and opportunities | `review_assets`, `shopping_list`, `find_opportunities` |
| Alerts | `get_alerts`, `set_alerts` |
| Finances and goals | `get_finances`, `plan_finances`, `get_goals`, `set_goals` |
| Danger and ways through space | `check_threats`, `compare_routes`, `find_wormholes`, `check_data_sources` |
| Money and belongings | `get_net_worth`, `search_assets`, `get_asset_summary`, `get_wallet`, `get_market_activity`, `get_contracts` |
| Markets | `get_prices`, `compare_markets`, `get_market_history`, `find_arbitrage` |
| Industry | `get_industry_jobs`, `get_blueprints`, `get_planets`, `get_mining`, `blueprint_profits`, `build_plan`, `find_manufacturing`, `find_industry_facilities` |
| Everything at a glance | `daily_brief` |
| Mail and contacts (switch) | `search_mail`, `read_mail`, `get_contacts`, `get_calendar`, `get_notifications` |
| Location (switch) | `where_is_everyone`, `get_fleet` |
| Corporation (switch) | `get_corp_overview`, `get_corp_wallets`, `search_corp_assets`, `get_corp_structures`, `get_corp_industry`, `get_corp_market_and_contracts`, `get_corp_members`, `get_corp_mining`, `get_corp_kills` |
| Acting in the game (switches) | At once: `set_waypoint`, `open_in_game`, `save_fitting`. After you approve on the panel: `request_mail`, `request_mail_changes`, `request_contact_changes`, `request_event_answer`, `request_fitting_deletion`, `request_fleet_change`. `check_actions` tells what became of them |

The panel's **Dashboard** page shows the same without asking anybody: net worth, wallet, income and
spending by month, where they came from and went, and the most valuable items and where they are,
for all of your characters or one. From there you can also send any number of
characters somewhere at once: to a system, station or structure, found by a part of its name, or to
a place where you keep items. EVE has no routes to planets, moons and belts, so those lead to their system.
It works if their switch "Waypoints and windows" is on and they are in the game.

### Markets and industry in any region

Say where you mean: a trade hub (Jita, Amarr, Dodixie, Rens, Hek), a region, a solar system or a
station, by name or ID. A hub's name means its main station; say "The Forge" or "Sinq Laison" for
the region. Without a place it is Jita, and every answer names the place its prices are from. If a
place has no offers, the answer says so and doesn't take Jita's instead. Buying materials,
running the jobs and selling the products can each be somewhere else.

- "What do Hulks cost in Dodixie, and how many can I buy at those prices?"
- "Compare the minerals in Jita and Dodixie."
- "Where can I research blueprints within five jumps of Fricoure?"
- "What is most profitable to build near Fricoure and sell in Dodixie?"
- "What could I build in ten slots to earn 2.7 billion ISK a month?"

What EVE's API doesn't tell, and what the answers therefore leave out:

- Prices are at most five minutes behind. Daily trade is published once a day, for whole regions
  only, and doesn't say whether sellers or buyers made the deals.
- Markets in player structures count only where they are open to the public. Which services, tax
  and rigs a structure has is told to nobody but its own corporation, and tax and rigs not even to it.
  Give those yourself if you build in one.
- What a blueprint, its copies or its invention cost isn't counted, nor hauling unless you say what
  a m³ costs you.
- Only items whose blueprint you own, or somebody sells where you buy or sell, are suggested for
  building. Contracts are not searched.
- Demand is estimated from past trade. A month's profit is an estimate, not a promise.
- Reading everything on offer in The Forge takes about a minute. The first search there may
  ask you to try again shortly.

### Danger, wormholes, money and alerts

- "What is the safest way from Jita to Amarr with a freighter?"
- "Can my income pay for the Omega time of three accounts?"
- "What do my miners bring in together, and what if one of them flies an Orca?"
- "What should Zed train next to mine more?"
- "What is lying around that I could sell?"
- "What earns the most today, with two hours and 3 billion ISK?"

What to know about the answers:

- **No system and no route is ever called safe.** Without an EVE Threat Server only EVE's own count
  of the last hour's kills is known, and everything beyond that is said to be unknown.
- Wormholes come from [EVE-Scout](https://www.eve-scout.com), which lists what its members found
  from Thera and Turnur. One may be gone, or too small by now. Static and unreported ones are not known.
- Omega prices aren't in EVE's API. 500 PLEX for 30 days is assumed until you say otherwise, and
  PLEX in the vault counts only when you tell how much.
- Income is what the wallets show. How long you played isn't in any data, so ISK an hour needs
  your own number of hours.
- Goals (`set_goals`) and alerts (`set_alerts`) are stored encrypted with your other data. Alerts
  are off until you turn them on. They can go to a Discord webhook of your own; what they say is
  then in that channel, so use one only you can read.
- Nothing is ever sold, moved, bought or trained for you.

EVE forgets old wallet entries, kills and mining after some weeks or months. This server keeps
what it has fetched, so its history grows from the day you add a character.

## Switches

Skills, assets, wallet, orders, contracts, industry, planets, clones, fittings, kills and the like
are read for every character. The rest is off until the character's owner turns it on, for each
character by itself: on the Overview page choose **Options** at the character. Nobody else can,
not even the admin.

| Switch | What it opens |
| --- | --- |
| Mail, contacts and calendar | Reading mail, contacts, calendar and notifications |
| Location | Where the character is, its ship, whether it is online, its fleet. Asked for live and never stored |
| Corporation | The corporation's data, as far as the character's roles in the game allow |
| Waypoints and windows | Setting waypoints and opening windows in the running game |
| Fittings | Saving and deleting fittings |
| Write mail, contacts and calendar | Sending and sorting mail, changing contacts, answering calendar events |
| Fleet | Inviting, moving and kicking members, changing the fleet |

- After you turn something on, EVE usually asks you for permission. Choose the same character
  there.
- Turning something off deletes what was stored because of it. Backups made earlier keep it until
  they expire.
- **Setting waypoints, opening windows and saving a fitting happen at once.** Everything else that
  changes something waits until you approve it on the website, which shows exactly what will be
  sent. Without an answer it is dropped after an hour. So a text in somebody's mail can't trick a
  program into sending or deleting anything.

## What EVE's API can't do

No program can do these for you, this one included: move items or ISK, buy or sell on the market,
start or deliver industry jobs, change the skill queue, create or accept contracts, or fly the
ship.

## What you need

- A server at home that is always on, with Docker. [Arcane](https://getarcane.app), a web page
  for managing Docker, is optional.
- A domain whose DNS is at Cloudflare. The free plan is enough. Below it is `example.com`; the
  server uses `eve.example.com` for its website, the panel, and `eve-mcp.example.com` for MCP.
- An EVE account and a Discord account. **Discord is the only lock on this server.** Whoever
  gets into your Discord account is the admin here. Turn on two-factor authentication there,
  with a hardware key if you have one. The server doesn't check that you did.
- To be in the US. Requests from any other country are refused, and the address is banned.
  Only ChatGPT's and Claude's own servers may call from elsewhere.

Every value you collect goes into one file, `.env`. Start from
[`.env.example`](.env.example), which has them in the same order as the steps below.

## 1. EVE application

This lets people log their characters in. At <https://developers.eveonline.com/applications>
create an application:

- Connection type: **Authentication & API Access**
- Callback URL: `https://eve.example.com/callback`
- Scopes, which is EVE's word for permissions: tick these 72, listed below by what needs them.
  On 2026-12-22 that was every one EVE's API has.

The application only says what the server *may* ask for. Each character is asked for the first
list, and for the others only when its owner turns that [switch](#switches) on. If one is
missing here, EVE refuses the sign-in of everybody who needs it.

`docker exec eve-mcp-app /eve-mcp scopes` prints the same list on a running server.

**For every character:**

```
esi-skills.read_skills.v1
esi-skills.read_skillqueue.v1
esi-clones.read_clones.v1
esi-clones.read_implants.v1
esi-assets.read_assets.v1
esi-universe.read_structures.v1
esi-wallet.read_character_wallet.v1
esi-markets.read_character_orders.v1
esi-markets.structure_markets.v1
esi-contracts.read_character_contracts.v1
esi-industry.read_character_jobs.v1
esi-industry.read_character_mining.v1
esi-characters.read_blueprints.v1
esi-planets.manage_planets.v1
esi-fittings.read_fittings.v1
esi-characters.read_loyalty.v1
esi-characters.read_standings.v1
esi-characters.read_fatigue.v1
esi-characters.read_agents_research.v1
esi-characters.read_fw_stats.v1
esi-characters.read_medals.v1
esi-characters.read_titles.v1
esi-characters.read_freelance_jobs.v1
esi-killmails.read_killmails.v1
esi-search.search_structures.v1
esi-access.read_lists.v1
esi-activities.read_character.v1
esi-structures.read_character.v1
esi.activity.char:read
esi.cosmetic.char:read
```

**For the switch “Mail, contacts and calendar”:**

```
esi-mail.read_mail.v1
esi-characters.read_contacts.v1
esi-calendar.read_calendar_events.v1
esi-characters.read_notifications.v1
```

**For the switch “Location”:**

```
esi-location.read_location.v1
esi-location.read_ship_type.v1
esi-location.read_online.v1
esi-fleets.read_fleet.v1
```

**For the switch “Corporation”:**

```
esi-characters.read_corporation_roles.v1
esi-alliances.read_contacts.v1
esi-assets.read_corporation_assets.v1
esi-contracts.read_corporation_contracts.v1
esi-corporations.read_blueprints.v1
esi-corporations.read_contacts.v1
esi-corporations.read_container_logs.v1
esi-corporations.read_corporation_membership.v1
esi-corporations.read_divisions.v1
esi-corporations.read_facilities.v1
esi-corporations.read_freelance_jobs.v1
esi-corporations.read_fw_stats.v1
esi-corporations.read_medals.v1
esi-corporations.read_projects.v1
esi-corporations.read_standings.v1
esi-corporations.read_starbases.v1
esi-corporations.read_structures.v1
esi-corporations.read_titles.v1
esi-corporations.track_members.v1
esi-industry.read_corporation_jobs.v1
esi-industry.read_corporation_mining.v1
esi-killmails.read_corporation_killmails.v1
esi-markets.read_corporation_orders.v1
esi-planets.read_customs_offices.v1
esi-structures.read_corporation.v1
esi-wallet.read_corporation_wallets.v1
```

**For the switch “Waypoints and windows”:**

```
esi-ui.write_waypoint.v1
esi-ui.open_window.v1
```

**For the switch “Fittings”:**

```
esi-fittings.write_fittings.v1
```

**For the switch “Write mail, contacts and calendar”:**

```
esi-mail.send_mail.v1
esi-mail.organize_mail.v1
esi-characters.write_contacts.v1
esi-calendar.respond_calendar_events.v1
```

**For the switch “Fleet”:**

```
esi-fleets.write_fleet.v1
```

The client ID and secret go into `EVE_CLIENT_ID` and `EVE_CLIENT_SECRET`.

## 2. Discord application

This is the login for everybody.

1. At <https://discord.com/developers/applications> create an application. Its client ID
   and secret, on the OAuth2 page, go into `DISCORD_CLIENT_ID` and `DISCORD_CLIENT_SECRET`.
2. On the same page add the redirect `https://eve.example.com/login/callback`. It must match
   exactly.
3. Your own user ID goes into `DISCORD_OWNER_ID` and makes you the admin. In Discord turn on
   Settings > Advanced > Developer Mode, then right-click your name and choose
   **Copy User ID**.
4. In a private channel of your own make a webhook. Its URL goes into
   `ALERT_DISCORD_WEBHOOK`. Security alerts arrive there.

## 3. Cloudflare

Cloudflare Tunnel makes the server reachable without opening your home network: a small
program at home connects outwards, and Cloudflare passes requests through it. Nobody logs in
at Cloudflare. Never forward ports to the server.

1. **Tunnel.** [Create a tunnel](https://developers.cloudflare.com/tunnel/setup/) in the
   dashboard. You don't need to run the install command it shows, but copy the long token out
   of it into `TUNNEL_TOKEN`. Give the tunnel two published applications:

   | Hostname | Service |
   | --- | --- |
   | `eve.example.com` | `http://127.0.0.1:8090` |
   | `eve-mcp.example.com` | `http://127.0.0.1:8091` |

   Everything else stays at the default, which answers 404.

2. **Rule: only the US.** Under the domain's security rules make a custom rule with action
   **Block**:

   ```
   (http.host in {"eve.example.com" "eve-mcp.example.com"} and ip.src.country ne "US" and not http.request.uri.path in {"/mcp" "/oauth/token" "/oauth/revoke"} and not starts_with(http.request.uri.path, "/.well-known/"))
   ```

   The server bans those addresses itself. This stops most before they reach your house. The
   paths left out are the ones programs use: ChatGPT calls from many countries. There the
   server itself lets in only the US and the addresses OpenAI and Anthropic publish. Keep
   **Network > IP Geolocation** on: without the country the server refuses everyone.

3. **Rule: not too fast.** Make a rate limiting rule for the paths that answer before anybody
   has logged in:

   ```
   http.request.uri.path eq "/mcp" or starts_with(http.request.uri.path, "/login") or starts_with(http.request.uri.path, "/oauth/")
   ```

   Block above 120 requests per minute per IP. The free plan only counts per 10 seconds: use
   20 there. It also has only one such rule, and it covers the whole domain.

4. **No bot checks on these two hosts.** Cloudflare can ask visitors to prove they are human.
   Claude, ChatGPT and Codex call as programs and can't. Claude Code even fetches its login from the
   *panel's* host with a program and not with your browser (it calls itself `Bun/1.5.0`, in our
   test). With a check in the way, the browser part works and the login still fails. So:
   - Turn **Bot Fight Mode** off, in the security settings under bot traffic. It covers the
     whole domain, and a rule can't make an exception.
   - On paid plans with Super Bot Fight Mode, make a custom rule with action **Skip** for the
     two hosts.
   - Turn **Browser integrity check** off, for the domain or for the two hosts with a
     configuration rule.
   - Add no rule that sends a challenge to these hosts, and don't leave "Under Attack" mode on.

## 4. Start it

Make the key that encrypts everything, and put it into `EVE_MCP_SECRET_KEY`:

```sh
openssl rand -hex 32
```

> **Keep a copy of this key in your password manager, now.** Without it nobody can read the
> data or any backup again. You would start from nothing.

### The image

The finished image is `ghcr.io/coop25/eve-mcp`, and the compose file uses it. To decide yourself
when to update, set `EVE_MCP_IMAGE` in `.env` to a version, such as
`ghcr.io/coop25/eve-mcp:0.2.8`.

To build it yourself instead, in a copy of this repository on the server:

```sh
docker build -t eve-mcp:local --build-arg COMMIT=$(git rev-parse HEAD) --build-arg BUILT_AT=$(date -u +%FT%TZ) .
```

and set `EVE_MCP_IMAGE=eve-mcp:local` in `.env`.

### With Arcane

1. Open **Projects**, choose **Create Project** and name it `eve-mcp`.
2. Paste all of [`deploy/compose.yml`](deploy/compose.yml). Change nothing in it.
3. Choose **Add .env file** and paste your filled-in `.env`.
4. Choose **Create Project**, then **Up**.

To update later: with the published image choose **Redeploy**, which fetches the newest one.
With an image you built yourself, build it again and choose **Up**. If Arcane tries to download
`eve-mcp:local`, set the pull policy in the **Deploy** menu to never pull.

Whoever can log in to Arcane can read the key. Protect it like the server itself.

### With plain Docker Compose

In a copy of this repository:

```sh
cp .env.example .env && chmod 600 .env   # then fill it in
docker compose --env-file .env -f deploy/compose.yml up -d
```

To update later: build or `docker pull` the new image, then run the last line again.

### Did it start?

`docker logs eve-mcp-app` shows a line with `listening`. If a setting is missing or wrong, it
says which.

## 5. First login

Open `https://eve.example.com`, sign in with Discord, and add a character. EVE asks you to log
in and to agree. For a character on another EVE account, choose "Log in with a different
account" there, or use a private window. The Overview page shows how fresh each character's
data is.

## 6. Connect Claude, ChatGPT or Codex

The Connect page has these commands with your address filled in.

**Claude Code:**

```sh
claude mcp add --scope user --transport http --client-id eve-mcp eve https://eve-mcp.example.com/mcp
claude mcp login eve
```

**Codex**, which starts the login by itself:

```sh
codex mcp add eve --url https://eve-mcp.example.com/mcp --oauth-client-id eve-mcp
```

**ChatGPT, on the web and phone.** Adding it works only on the web:

1. Open <https://chatgpt.com/plugins>, press **+** and choose **Add custom MCP server**. If that
   is missing, your plan or workspace doesn't allow it.
2. Give `https://eve-mcp.example.com/mcp` as the server URL and choose **OAuth**. If it asks how
   to identify itself, choose CIMD. A client ID isn't needed.
3. Create the plugin, install it, and log in.

OpenAI doesn't say clearly whether such a plugin also works in the phone app and with dots. Look
for it there under the plugins.

**Claude, on the web and phone:** on <https://claude.ai> add a custom connector in the settings,
with `https://eve-mcp.example.com/mcp` as the URL, OAuth as the sign-in and "Claude's OAuth client
(CIMD)". The phone app has it too, with the same account.

What these two read for you goes through OpenAI's or Anthropic's servers and into your chats there.

The browser opens and asks whether to connect the program to your account. Press **Connect**
only if you just started this yourself. There is no password or token to copy.

The login renews itself while you use it, and ends after 30 days without use. If a client says
it isn't logged in, run `claude mcp login eve` or `codex mcp login eve`. The Connect page lists
what is connected and when it was last used, with a **Disconnect** button for each.

### After an update of the server

A new version can bring new tools and new arguments. Programs read the list of tools when they
connect, and some keep it: ChatGPT uses a copy until somebody refreshes it. Then it doesn't know
the new tools and refuses new arguments by itself, though the server has them. The server can't
change that from its side, because it keeps no connection open to tell programs about changes.
The list also changes when you turn a switch such as Mail or Corporation on or off.

- **ChatGPT:** open the plugin's details in the settings and press **Refresh**. In a workspace an
  admin does it: Admin Console, **Plugins**, **Manage Legacy Apps**, **•••** next to it, **Tool
  control**, **Refresh**. OpenAI describes this for
  [Business, Enterprise and Edu](https://help.openai.com/en/articles/12584461-developer-mode-and-mcp-apps-in-chatgpt)
  only. If you find no such button, delete the plugin, add it again as above and log in. Then
  start a new chat.
- **Claude Code and Codex:** start them again.
- **Claude on the web:** start a new chat. If the tools are still the old ones, disconnect the
  connector and connect it again.

To see whether it worked, ask it to call `check_data_sources`. That answers with the version and
commit that run, and the names of all tools you are offered. If the program doesn't have that tool, or has
fewer than `tools_offered` in the answer of `list_characters`, its list is an old one.

## 7. Checklist

Go through this after setting up, and whenever you change the deployment. The numbers are from
the [security requirements](docs/security/security-requirements.md).

- [ ] SEC-30: the tunnel has the two hostnames above, then 404. The router forwards no ports.
- [ ] SEC-31: both Cloudflare rules are on, and the bot checks are off.
- [ ] A program gets through to the login. This prints JSON, not a web page:
      `curl -A 'Bun/1.5.0' https://eve.example.com/.well-known/oauth-authorization-server`
- [ ] MCP is closed without a login. This prints `401` and a `www-authenticate` line:
      `curl -i https://eve-mcp.example.com/mcp`
- [ ] A Discord account that you didn't add is refused.
- [ ] SEC-32: `docker inspect -f '{{.Config.User}} {{.HostConfig.ReadonlyRootfs}} {{.HostConfig.CapDrop}} {{.HostConfig.SecurityOpt}} {{.HostConfig.PidsLimit}} {{.HostConfig.Memory}}' eve-mcp-app`
      prints `65532:65532 true [ALL] [no-new-privileges:true] 128 536870912`.
- [ ] `sudo ss -ltnp` on the server shows ports 8090, 8091 and 20241 on 127.0.0.1 only, and
      nothing on 47615.
- [ ] Signing in sends a `panel_login` alert to your Discord channel.
- [ ] With a second person: neither sees the other's characters, on the panel or through MCP.
- [ ] The key is in your password manager, and a backup has been restored once as a test.
- [ ] SEC-60: two-factor authentication with a hardware key on your Discord, Cloudflare and
      GitHub accounts, and on the EVE account that owns the application.

## People

To add somebody:

1. They send you their Discord user ID, found as in [step 2](#2-discord-application). Ask them
   to turn on two-factor authentication in Discord.
2. Add their name and ID on the People page.
3. They open `https://eve.example.com`, sign in, add characters and connect their client.

What you can do on the People page:

| Button | What it does | Undo |
| --- | --- | --- |
| Disconnect MCP | Their programs stop at the next request | They log in again |
| Disconnect MCP for everyone | The same for all, you included | Each logs in again |
| Suspend | Stops their website, MCP and syncing. Their data stays | Restore |
| Cut off everyone | Suspends all members, and closes MCP for you too | Let everyone back in |
| Remove | Deletes the account and all its data, and ends its EVE access | None |

Backups made earlier keep a removed person's data until they expire, 30 days unless you change
that. If the panel is out of reach, cut everybody off on the server:

```sh
docker exec eve-mcp-app /eve-mcp cut-off
```

**Banned addresses.** Five failed logins from one address in a day ban it, and so does a single
request from outside the US. An expired or disconnected client doesn't count. You lift bans on
the Security page. From a banned address that works only in a browser where you are already
signed in. Otherwise use another network, or the local door.

## What the admin can and cannot see

Members should know this, so show it to them.

The panel shows the admin each person's name, Discord ID, status and last use of MCP. In the
audit log it shows when they called which tool, from which address and with what result. It
does not show their characters, how many they have, which switches are on, whether their data is
up to date, or what they asked. A person's Discord account can't be changed either, because the admin could put in one
of their own and sign in as them.

Everything private is encrypted on disk, with a different key for each person. That protects a
stolen disk or backup. **It does not protect anybody from the person who runs the server.** The
server fetches data while you sleep, so it has the key. Whoever controls the server has it too
and could get at all the data. Only join a server
whose admin you trust.

## Backups

`scripts/backup.sh` writes one file with everybody's data, still encrypted with your secret key
and encrypted again with [age](https://age-encryption.org). It never includes `.env`. It needs
`docker` and `age` on the server.

1. On another computer run `age-keygen -o key.txt`. Keep `key.txt` off the server. It prints a
   public key that starts with `age1`.
2. Copy the `scripts` folder to the server and run the backup every night, for example with this
   line in `/etc/cron.d/eve-mcp`:

   ```
   15 4 * * * root BACKUP_AGE_RECIPIENT=age1... /opt/eve-mcp/scripts/backup.sh
   ```

3. Copy the files somewhere else as well. A backup on the same disk dies with it.

`BACKUP_DIR` is where they go (`/var/backups/eve-mcp`), and `BACKUP_KEEP_DAYS` how long they stay
(30). The Server page shows when the last complete one was stored.

If somebody's file is damaged, the backup has everybody else's and you get an alert. No old backup
is deleted then, because one of them may still have that person's data.

### Restore

The server must be running with the `EVE_MCP_SECRET_KEY` the backup was made with. On a new
server, start it as in [step 4](#4-start-it) first. Then:

```sh
scripts/restore.sh key.txt eve-mcp-<time>.tar.age
```

It checks the whole backup before it changes anything, then restarts the server with the old
data, **cut off**. A backup also brings back old decisions, such as people you removed since. So
sign in, put the People page right, and only then choose **Let everyone back in**. Every
Claude Code and Codex has to log in again.

Take `key.txt` off the server again. The data from before stays in the volume as
`before-restore-<time>`, removed people's data included. Once all is well, delete it. In this
command put in the name from the first line's output:

```sh
docker run --rm -v eve-mcp-data:/data alpine ls /data
docker run --rm -v eve-mcp-data:/data alpine rm -r /data/before-restore-<time>
```

If the app doesn't start any more because its main file is damaged, it can't restore either. Stop
the project, change `name: eve-mcp-data` at the end of the compose file to `name: eve-mcp-data2`,
start it, and restore there.

Without the scripts, the same by hand:

```sh
docker exec eve-mcp-app /eve-mcp backup > backup.tar && docker exec eve-mcp-app /eve-mcp backup-stored
docker exec -i eve-mcp-app /eve-mcp restore < backup.tar && docker restart -t 45 eve-mcp-app
```

If one person's file is damaged, that person gets errors, everybody else carries on, and an alert
says so. Restore a backup from before that, which takes everybody back to that day, or remove that
member and add them again.

## Upgrading from v0.1.0

The new version reads much more and has the [switches](#switches). Do these in order:

1. **Add the permissions.** Open your application at
   <https://developers.eveonline.com/applications> and add the scopes from
   [step 1](#1-eve-application) that it lacks. The rest of it stays as it is. Without this, EVE
   shows an error instead of its sign-in.
2. **Make a backup,** and check that the file is there: run `scripts/backup.sh` as in
   [Backups](#backups). The first start of the new version changes the data files, and the old
   version can't read them afterwards. This backup is the way back.
3. **Get the new image.** If `EVE_MCP_IMAGE` in `.env` names a version, change it to the new one.
   Then choose **Redeploy** in Arcane, or run `docker pull` and the `docker compose` line from
   [step 4](#4-start-it).
4. **Authorize each character again.** Everybody does this for their own: the Overview page lists
   the characters under **Needs attention**, each with a button. At EVE choose that same character.
   Until then it goes on with the data it had before.

All switches start off. In v0.1.0 EVE was also asked for each character's location, though nothing
used it. The login the server gets in step 4 no longer includes that, unless you turn on Location.

## Upgrading to ChatGPT and Claude on the web

Change the Cloudflare rule for the US as in [step 3](#3-cloudflare). With the old one ChatGPT is
blocked whenever it calls from another country. If an address of ChatGPT's was banned before, that
ban no longer matters for it.

## If Cloudflare is down: the local door

The local door opens the panel on your home network for 30 minutes, for the admin only. Set it up
beforehand:

1. Give the server a fixed address and set `LOCAL_PANEL_URL=http://192.168.1.10:47615` in `.env`,
   with that address. Any unusual port will do.
2. Add `http://192.168.1.10:47615/login/callback` as a second redirect in the Discord
   application.

When you need it, run this on the server and open that address:

```sh
docker exec eve-mcp-app /eve-mcp local-access       # open for 30 minutes
docker exec eve-mcp-app /eve-mcp local-access off   # shut it now
```

The connection is not encrypted, so connecting clients, adding and authorizing characters, and
adding, editing or removing people work only at the normal address. A character's switches can be
turned off here, but turned on only if EVE has given permission before. It still needs Discord. If the server has a
firewall, allow the port from your own network only.

## If something leaked

If you aren't sure what is going on, choose **Cut off everyone**, or run the `cut-off` command
above. Then:

| What leaked | What to do |
| --- | --- |
| Somebody's computer, or their MCP login | Disconnect MCP for that person |
| A member's Discord account | Suspend them and disconnect their MCP, until they have the account back |
| Your own Discord account | `docker stop eve-mcp-app` until you have it back |
| A backup or the data folder, without the key | Nothing readable got out. Find out how it happened |
| The secret key or `.env` | Everything counts as leaked: end the EVE logins, replace every secret, start afresh |

The exact steps are in
[section 11 of the architecture](docs/security/security-architecture.md#11-if-something-leaks).
Read them before you change the key: clients that are still logged in would get their own address
banned.

## Development

The security documents win over every other document. Read them before changing anything:
[threat model](docs/security/threat-model.md),
[architecture](docs/security/security-architecture.md) (with the
[list of alerts](docs/security/security-architecture.md#3-bans-rate-limits-alerts)) and
[requirements](docs/security/security-requirements.md).
What the last big upgrade added, and what it leaves open, is in [its report](docs/intelligence-upgrade.md).

Go 1.26; the right toolchain downloads itself.

```sh
pipx install pre-commit && pre-commit install          # secret scan on every commit
go vet ./... && go test -race ./...
```

`check_fit` and `find_modules` calculate with [EVEShip.fit's dogma engine](https://github.com/EVEShipFit/dogma-engine),
built from `engine/` into `internal/dogma/engine.wasm`. After changing anything in `engine/`, run
`sh engine/build.sh` (it needs Docker) and commit the new file with it. The tests of the engine need
`DOGMA_TEST_DATA`, the path of an `sde.dat` from the npm package `@eveshipfit/sde`, and are skipped
without it; CI has it.

Tests generate every key at run time. Never put a real secret in the repository, not
even in a test. New MCP tools are not served until they are tagged `Public` after a
review (SEC-20).

A tag such as `v0.2.8` starts the release workflow. It runs every check, then builds the image for
amd64 and arm64 and pushes it as `0.2.8` and `latest`.
