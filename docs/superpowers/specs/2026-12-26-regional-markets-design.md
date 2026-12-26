# Regional markets and industry: design

Written on 2026-12-26 from a detailed request that asked for the implementation right away, so
the choices below were made while building and are open to correction.

**Intent.** The server answers market questions for Jita only. A player who lives in Sinq Laison
needs to know what is on sale in Dodixie, what sells there, where to research near home, and what
is worth building, without naming every candidate.

**Goals**
- Prices, history, comparison and arbitrage for any region, system, station or public structure.
- `blueprint_profits` and `build_plan` with separate places to buy, build and sell.
- Find things worth building or hauling, limited by what the market really buys.
- Find where industry can be done near a system, telling what is known from what is not.
- Old calls give the same fields as before.

**Non-goals.** Markets of private structures, the cost of inventing, contracts, trading by itself.

**Anti-goals.** Jita's prices for a question about somewhere else. A guess that looks like data.

## Approaches

1. **Ask per item, and read a region's whole order book only to find candidates (chosen).** Exact
   and quick for named items. A whole book makes finding things possible without a list.
2. **Keep all order books in the database.** Quick answers, but The Forge alone is 425,000 orders
   every 5 minutes for one user who asks now and then.
3. **A third-party price service.** Simple, but not the official source.

## What the trial showed (2026-12-26)

- Sinq Laison: 128 pages in 13 s. The Forge: 426 pages in 61 s, longer than a call may take. So a
  book is read in the background, and a call that can't wait says so.
- `market-order` allows 12,000 tokens in 15 minutes and a page costs 2.
- Region orders include those in player structures that are open to the public.
- ESI has no route for a station's services any more. The reference data has them (Factory,
  Laboratory), and `/industry/facilities` lists 2,321 NPC stations and no player structure.
- Station names can be put together from the reference data. 28 of 5,211 are at planets with a
  proper name and are listed as exceptions.

## How it works

**Places.** `region`, `system`, `station` and `market_hub` in `get_prices`; one text in the other
tools. The text can be a hub, region, system or station, by name or ID, or `region:`, `system:` or
`station:` and the name. A hub's bare name is its main station. Every answer says which place and
scope it is for. An unknown place is an error, never Jita.

**Caching.** Until ESI's own `Expires`, in memory, for everybody. Whole books are used for up to 30
minutes, and only to choose candidates: the numbers in the answer come from fresh orders.
Server errors and lost connections are tried again twice.

**Cost of buying** goes through the orders from the cheapest up. What isn't on offer is reported.

**Demand** is the region's traded volume over 30 days. EVE has no history for a station. A person
is assumed to get 10% of it unless told otherwise.

**Finding things to build.** All blueprints that are owned or sold on the market, and invented
ones on request, are ranked roughly, then the demand for up to 300 is asked for and up to 80 are computed exactly. A product counts at the
lower of its lowest sell order and its 30-day average, so that one absurd order doesn't win. `find_arbitrage` does the same for sell orders.
A blueprint nobody owns must have a sell order in the region of buying or selling. EVE's data gives
faction blueprints a market group too, but on 2026-12-26 none of them was on sale in the five hub
regions, while about 1,590 of 1,675 candidates were in The Forge or Sinq Laison.

**Facilities.** "Verified" is an NPC station that both ESI's list and the reference data give, or
a structure of the user's own corporation with the service online. Other structures the user's
characters know are listed with unknown services.
