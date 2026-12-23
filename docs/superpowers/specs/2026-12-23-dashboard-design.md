# Dashboard: design

Approved in conversation on 2026-12-23.

**Intent.** See at a glance how all of my characters, or one, are doing, and send them
somewhere, without asking Claude. A new page of the panel, "Dashboard"; Overview stays for
setup.

**Goals**
- Pick all characters or one; the whole page follows.
- Net worth (with its change over 30 days), wallet, income and spending of a month.
- Income and spending by calendar month (EVE time, up to 12), and the biggest sources and
  costs of the chosen month. Of all characters, ISK they sent each other does not count.
- The most valuable items: what, how much, whose, where, also inside ships and containers;
  searchable by item, group or place. EVE's average price. Blueprint copies show no price.
- Set a destination (replaces the route) or add a waypoint (at the end) for any number of
  characters at once, by name or from an item's row. Each character shows what came of it.

**Non-goals.** Live refresh, prices of Jita, corporation data, moving anything in the game.

**Constraints**
- Each user reaches only their own characters (SEC-70).
- Setting a route needs the switch "Waypoints and windows" and EVE's permission. It does not
  exist on the local door. Viewing does. It needs the panel's own form (SEC-88), counts
  towards the 60 actions an hour (SEC-96) and is audited.
- The CSP allows no inline style or script. Pages work without JavaScript.
- ISK is written in the largest fitting unit: 7.56 billion, never 7,559 million.
- History starts 30 days before a character was added; the month in which a character's
  history begins is marked.

**Approaches**
1. *A page of this panel (chosen).* The data, login and waypoints are already here.
2. *In eve-threat-server.* It has no character logins or wallets. Wealth would be kept in a
   second place, or a new API between the two would have to be secured.
3. *A separate program over MCP.* A third login and deployment for the same data.

**Added on request the same day.** The destination may also be a planet, moon or belt, which leads
to its system since EVE takes only systems, stations and structures; places can be found by a part of
their name; and the places where the shown characters have items can be chosen from a list. A name
that is not exact sends nobody and offers what fits.

**Calls made while writing this up**
- The page reads what is stored, which the sync renews every 15 to 60 minutes, so it does
  not wait for EVE. It says how old the data is.
- "Send characters" is above the items, not below as in the sketch: an item's button uses
  the characters ticked there.
- EVE does not say whether the game is running, so success reads "Sent".
