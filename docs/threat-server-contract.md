# What eve-mcp needs from the EVE Threat Server

[eve-threat-server](https://github.com/Coop25/eve-threat-server) is a repository of its own and was
not changed for this. Here is what eve-mcp uses today, and what the server would have to offer for
the questions eve-mcp can't answer yet. eve-mcp only ever uses its HTTP API, never its database.

## Used today

`POST /api/v1/systems/activity` with `Authorization: Bearer <token>` and up to 200 solar system
IDs. It gives the kills of the last hour, 24 hours and 7 days, by kind and by hour of the day, and
says whether its own data is complete and live.

What eve-mcp does with it:

- It sends solar system IDs and nothing else: no character, account, wallet or asset, and not who asks.
- Answers are shared between all users for 60 seconds and are worth nothing after 2 minutes.
- At most one request a second. 401, 403, 404 and redirects stop it for 10 minutes, 5xx for 30 seconds.
- `find_opportunities` counts the ships among each system's `recent_kills` in the region where a product is sold.
  It shows them beside a ship as a hint of demand for replacements, in no other number. The list has only the newest kills of a system,
  so it says "at least", and it has no modules or charges.
- No answer, an incomplete one, or an unknown system is reported as **unknown**, never as quiet.

## Missing: proposed additions

All under `/api/v1`, with the same token, the same `complete`, `live` and `caught_up_at` in every
answer, and `generated_at`. New fields and endpoints only, so nothing that exists breaks. None of
these exists as far as eve-mcp knows; it doesn't call them.

| Endpoint | Body | Answer | Would allow |
| --- | --- | --- | --- |
| `POST /regions/activity` | `region_ids` (up to 20), `days` (1 to 90) | per region: ships, pods and ISK destroyed, by day and by kind of kill, the 20 worst systems | regional danger without asking for every system |
| `POST /systems/history` | `system_ids` (up to 50), `days` (up to 90) | per system: ships lost by day, and by weekday and hour | whether a week is unusual; the best time to travel, from more than 7 days |
| `POST /losses/types` | `region_ids` or `system_ids`, `days`, `kind` (`ships`, `modules`, `charges`), `limit` (up to 200), `cursor` | `type_id`, destroyed, dropped, by day | demand from destruction, beside what is really traded |
| `POST /losses/mining` | `region_ids` or `system_ids`, `days` | lost mining ships by system, hour and attacker group | where miners are hunted, and when |
| `POST /entities/activity` | `corporation_ids`, `alliance_ids` (up to 50 together), `days` | where they kill, at which hours, in what ships | who is hunting around a home system |
| `GET /health` | – | version, `caught_up_at`, days of history kept | saying in `check_data_sources` how far back history goes |

Rules for all of them:

1. A list with an unknown ID answers with `known: false` for it and doesn't fail as a whole.
2. Zero is only said when the server has complete data for that time. Else the field is absent.
3. Long lists have `next_cursor`.
4. 429 has `Retry-After`.

On eve-mcp's side each needs a method in `internal/intel` beside `Threats`, with the same cache and
pauses, and a use in a tool. Destruction would be shown beside trade as a second sign, never as
demand by itself.
