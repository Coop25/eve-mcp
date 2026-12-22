# Everything EVE offers: design

The owner asked on 2026-12-22 for "the rest of what we wanted for the server" in one go. This
covers all personal data, the later tools (net worth, daily brief, industry planner), actions
in the game, and corporation data. `docs/security` stays the authority; this changes SEC-20
and SEC-22 as said below. Nothing here is released before the owner says so.

## Approaches

1. **A table per kind of data.** Best for queries across data; about 60 tables and as many
   migrations.
2. **Typed documents (picked).** What EVE sends is decoded into Go types and stored as JSON,
   one document per character and kind; what EVE forgets (wallet journal, kills, mining) goes
   into one table of records by ID. One migration. Per person there is little enough data to
   filter in Go.
3. **Store nothing, ask EVE at each question.** Least data kept, but slow, no history, and no
   net worth over time. Used only for live location, fleets and prices.

## Switches

Each character has options. All start off, and only the person themselves can change them.

| Option | What it opens |
| --- | --- |
| (always) | Skills, assets, wallet, orders, contracts, industry, blueprints, planets, mining, clones, implants, fittings, loyalty points, standings, kills, and small things like medals |
| `social` | Reading mail, contacts, calendar, notifications |
| `location` | Where the character is, in what ship, online or not, its fleet. Asked for live, never stored |
| `corporation` | The corporation's data, as far as the character's roles allow |
| `act_ui` | Set waypoints, open windows in the running game |
| `act_fittings` | Save and delete fittings |
| `act_social` | Send and sort mail, change contacts, answer calendar events |
| `act_fleet` | Invite, kick and move fleet members, change the fleet |

- An option asks EVE for its permissions only when it is turned on. Existing characters keep
  working with what they granted; what is missing is shown, with one button to authorize.
- Turning an option off deletes what was stored because of it.
- `location` replaces the setting `public_location`.

## Actions

- Run at once: waypoints, windows, saving a fitting. They change nothing that matters.
- Everything else waits: the tool only puts down what it would do, and answers that the person
  has to approve it. The panel shows exactly what will be sent; **Approve** does it, once.
  Unanswered, it is void after an hour. So text in a mail or a contract can't make a program
  send, delete or change anything.
- Every action is in the audit log.
- What EVE's API can't do stays impossible: move items or ISK, trade, start jobs, change the
  skill queue, accept contracts.

## Text from other players

Mail, contract titles, notifications and names are written by strangers. They are stripped of
control characters and capped in length, tools that return them say who wrote them, and no
action follows without approval.

## Syncing

Each kind has its own pace, at least EVE's cache time, mostly 15 to 60 minutes. A tool first
fetches what is older than EVE's cache. EVE limits each character per group of routes; one
that is nearly used up pauses only itself.

## Upgrading

A user's file from version 1 is changed in place, in one transaction, at the first start. An
older backup is brought up to date the same way when it is restored. The item list is public
and simply loaded again.
