# The intelligence upgrade, phase by phase

What was added on top of v0.2.4, what it rests on, and what is still missing. How to use it is in the
[README](../README.md), what a threat server would have to add in [threat-server-contract.md](threat-server-contract.md).

## For all phases

- **Database changes:** none. Goals and alerts are JSON in the existing encrypted `settings` table
  of each user, under `goals`, `alerts` and `alerts_state`. There is nothing to migrate.
- **Threat server changes:** none were made. It is a repository of its own; what is wanted from it is
  in the contract document, and eve-mcp calls none of it.
- **Compatibility:** no tool, argument or answer field was removed or renamed. New arguments are
  optional. Without the new variables the server starts as before.
- **New outbound traffic:** EVE-Scout, on by default (`EVE_SCOUT_URL=off` turns it off); the threat server,
  when configured; Discord webhooks, when a user sets one.
- **Go modules added:** none.

| Phase | New tools | Changed |
| --- | --- | --- |
| 1 Audit and security | – | isolation tests cover every new tool |
| 2 Shared data | `check_data_sources` | schema cache, package `internal/intel` |
| 3 Finance | `get_finances`, `plan_finances`, `get_goals`, `set_goals` | – |
| 4 Mining and industry | `plan_mining_fleet` | `find_industry_facilities`, `find_manufacturing` |
| 5 Threats and navigation | `check_threats`, `compare_routes`, `find_wormholes` | – |
| 6 Opportunities | `find_opportunities`, `review_assets`, `shopping_list`, `rank_skills` | – |
| 7 Monitoring | `get_alerts`, `set_alerts` | `daily_brief` |
| 8 Validation | – | documents, tests |

## Phase 1: audit and security

- **Reused:** Discord login, OAuth, one encrypted database per user, the audit log, rate limits, and
  the test that calls every tool as one user and looks for another's data.
- **Security:** a caller is known by the access token alone. A character name only ever selects among the
  caller's own characters. SEC-101 to SEC-103 are new.
- **Tests:** `TestIsolation_Tools`, `TestPublic_ToolSet`, `TestAlerts_IsolationOfUsers`, `TestSettings_NotAudited`.
- **API limits:** none that matter here.
- **Measured:** see phase 2; the isolation test showed the schema cost.
- **Remaining:** nothing known.

## Phase 2: shared data

- **Reused:** regional markets, order depth, price history and trading between regions were already in v0.2.4, and
  so was the ESI client with its cache and error limits.
- **Added:** `internal/intel`, with one file per source. Sources share a cache between users, pause
  after failures, and report their health. Another source is another file there.
- **External:** ESI kills and jumps per system, EVE-Scout's public API, the threat server's `POST /api/v1/systems/activity`.
- **Security:** requests hold solar system IDs at most. No redirects, capped answers, https except for private addresses.
- **API limits:** ESI counts kills only for the last hour, and none in wormholes. Orders in player structures need access.
- **Measured:** tool schemas were rebuilt for each request. With a cache, a partial isolation run went from 53 s to 22 s.
- **Tests:** package `intel` (cache, pauses, failure, incomplete data), `TestLoad_Sources`, `TestCheckSources`.
- **Remaining:** only configured sources exist. zKillboard is not used as a fallback.

## Phase 3: finance

- **Reused:** stored wallet journals and transactions, net worth, prices.
- **Added:** income and spending by kind over time, and a plan for Omega, PLEX or any savings goal. Omega
  is counted only when the user asks. Escrow and refunds are not income.
- **Security:** nothing leaves the server.
- **API limits:** Omega prices and PLEX in the vault are not in ESI. 500 PLEX for 30 days is assumed and can be changed.
  Hours played are unknown, so ISK an hour needs the user's own number. ESI forgets old entries, so history starts when a character is added.
- **Measured:** `plan_finances` 554 ms with live prices.
- **Tests:** `tools_finance_test.go`.
- **Remaining:** profit by single activity where the journal doesn't tell which one it was.

## Phase 4: mining and industry

- **Reused:** the dogma engine, blueprint profits, build plans, the opportunity finder and the facility search from v0.2.4.
- **Added:** a fleet plan with mining boosts from the game's own attributes, a comparison with other fits or more
  ships, raw and compressed ore. Facilities show the danger of their system, blueprints the days until they have paid for themselves.
- **API limits:** structures of others, their rigs and services are not public.
- **Measured:** `plan_mining_fleet` 496 ms, `find_industry_facilities` 474 ms. An Orca's boost shortened cycles by 32.34 %,
  and a Hulk went from 100,874 to 149,097 m³ an hour.
- **Tests:** `tools_planning_test.go`, once with the real engine; `TestFindFacilities*`.
- **Security:** nothing new.
- **Remaining:** blueprint copies on contracts, the cost of research (its time is there: no published figure or own job was at hand to check a formula for the cost against), building components instead of buying
  them in the finder, reprocessing and residue in mining. **Planetary industry was not improved**: `get_planets` is as it was.

## Phase 5: threats and navigation

- **Reused:** the stargate map and `plan_route`. It still chooses by jumps or security status alone, but says so, and tells
  which systems on the way are dangerous by recent kills.
- **Who said it:** `check_threats`, `compare_routes` and `plan_route` name the sources of the kills in `intelligence`, with their state
  (`ok`, `gaps`, `failing`, `not_configured`) and until when they have kills.
- **Added:** danger of systems by activity, hours of the day, up to three routes side by side, wormholes from EVE-Scout.
- **How it is scored:** by this server's own weights, listed in each answer. Missing data is `unknown`, never low. In a system with 500 jumps an hour
  or more, less than one loss per 100 jumps isn't taken for a camp by its number alone.
- **Security:** a character's location is used for the answer and neither stored nor logged (SEC-20).
- **API limits:** killmails come late or never. EVE-Scout knows Thera and Turnur only. Static and unreported wormholes are not known.
- **Measured:** `check_threats` 821 ms with nothing cached, `compare_routes` 30 ms after that, `find_wormholes` 179 ms.
- **Tests:** `tools_space_test.go`: no threat server, a failing one, gaps, traffic, wormholes too small.
- **Remaining:** more than 7 days of history and danger by region need the contract's new endpoints.

## Phase 6: opportunities

- **Reused:** the finders for manufacturing and trading, the engine, assets and prices.
- **Added:** one comparison of manufacturing, reactions, trading, mining (also ice and gas) and selling, with capital, hours and risk; what lies around and could be sold;
  a list of what is missing for a fit; skills ranked by what they add per day of training.
- **Security:** read only. Nothing is sold, moved or trained.
- **API limits:** whether an item is in use can't be known, so it is never claimed.
- **Measured:** `find_opportunities` 20.1 s the first time, when it reads the markets, then 5.3 s. `rank_skills` 4.9 s, `review_assets` 1.3 s, `shopping_list` 181 ms.
- **When something fails:** `kinds` in the answer has a state for each kind, and one that fails or is late leaves the others as they are. A source that did
  not answer is `missing_data`, never `nothing_profitable`. A failure has a reference, under which the server's log has its cause. Each phase that asks EVE
  has its own share of the call's 45 seconds, and lookups in the server's own database don't run on that time.
- **Tests:** `tools_planning_test.go`, `tools_opportunities_test.go`.

What the finder can tell, and what it can't:

| | |
| --- | --- |
| Buying a blueprint | Yes: price, days until it has paid for itself, one for each slot |
| Components, and what is used up | Yes: `filter` with components, ammunition, drones or a name |
| Reactions | Yes. Whether a refinery lets one in is not known, so that is always in `needs` |
| Gas and ice | Yes: with a fit and the name of the gas or ice |
| Shortages in a region | In part: `find_arbitrage` and trades show where prices differ; nothing looks for what a region lacks |
| Ships lost, to be replaced | In part: `destroyed_in_region_7d` counts the newest kills in the region. It is a hint and in no other number |
| Modules lost, to be replaced | No: needs `POST /losses/types` of the contract |
| What a fight did to a region's market | No: needs the same, by day |
| Planets | No profit: `get_planets` shows what the colonies do |

## Phase 7: monitoring

- **Reused:** the background worker's stored data and `daily_brief`.
- **Added:** alerts, off until turned on, with limits, quiet hours and a pause between repeats. They are checked every 5 minutes. The brief has a short
  form for reading aloud, priorities, idle job slots, the home system and goals.
- **Security:** alerts go only to a Discord webhook of the user's own. It is encrypted, and in no log, error or answer (SEC-102).
- **External:** Discord, when a webhook is set.
- **API limits:** alerts are as late as ESI's own caches.
- **Measured:** not measured under many users.
- **Tests:** `alerts_test.go`, `tools_brief_test.go`.
- **Remaining:** other webhooks than Discord's.

## Phase 8: validation

- **Done:** `go vet`, `staticcheck` and the whole test suite; the race detector on the packages and tests of this upgrade; `govulncheck` without
  findings; one run of the new tools against live ESI, EVE-Scout and market data, on one computer with a test character.
- **Reused, security, database, external:** as above.
- **Not done:** no real threat server was asked, so its speed is **not measured** and its answers are tested only against a stand-in. No message was sent
  to a real Discord webhook. There was no load test with many users.
- **Remaining:** those three.
