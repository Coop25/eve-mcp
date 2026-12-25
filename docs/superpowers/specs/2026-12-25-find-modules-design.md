# Find the best modules for a ship: design

Approved on 2026-12-25. Builds on `check_fit` (`2026-12-25-check-fit-design.md`).

**Intent.** When somebody asks their AI to make a fit from nothing, the AI today picks modules
from memory and `check_fit` only tells whether they work. It misses modules it doesn't remember.
It should choose from what really exists, by what each does on that ship for that pilot.

**Goals**
- One read-only tool, `find_modules`: for a ship or a fit, it tries every module of a kind in it
  and ranks them by the number the user cares about.
- Starting from an empty ship works, and so does improving a finished fit by replacing a module.
- By default only modules that fit and that the character can use. What was left out is counted,
  and the best that needs more training is named.
- Prices, and a limit on them.
- The AIs know how to build a fit from nothing with it.

**Non-goals.** Finding the best whole fit by itself, choosing the ship, implants and boosters,
Abyssal modules (each one is different), rating a fit for a purpose the numbers don't cover.

**Anti-goals.** Calling a module "best" when it isn't comparable or was never usable. A list so
long that the AI skims it.

## Approaches

1. **Try each module in the fit and rank by the result (recommended).** Skills, ship bonuses and
   stacking penalties are all counted, because the engine does the ranking. Costs some seconds of
   calculating at most, and a list of modules from the engine.
2. **A search with each module's own attributes.** Simpler, but the AI then has to work out what
   "+9% yield, -10% CPU" means on this ship. That is the guessing `check_fit` was made to end.
3. **An optimizer that fills all slots.** The combinations explode, and "best" is a trade-off
   between yield, tank and price that the user has to make.

## What the trial showed (2026-12-25, build 3857798)

- There are 4,252 published modules, rigs, subsystems and drones in 168 groups. The largest group
  has 223, so trying one group takes about 2 seconds. A whole slot takes 9 to 14, too long while
  others wait for the engine.
- Retriever, all skills at 5, one mining upgrade beside a Mining Laser Upgrade II, in m³/h:
  Filmir's Modified 57,395, 'Aoede' 56,878, 'Carpo' and II 56,360, Elara 55,843.
- Without checking the rules, capital armor plates win for tank on a Retriever.
- For "mining", ice harvesters rank among the ore miners, though their m³ are not comparable.
- A gun without ammunition does 0 damage, so guns can't be ranked empty.
- A fit of only `[Retriever, x]` calculates, and tells the ship's slots and hardpoints.

## How it works

**It is asked for**

| Input | Meaning |
| --- | --- |
| `fit` | An EFT fit, the name of a saved one, or only `[Retriever, draft]` for an empty ship |
| `kind` | What to try, by group or name: "mining upgrade", "shield hardener", "hobgoblin" |
| `goal` | Rank by: mining, tank, damage, speed, align time, capacitor, or a hold by its name in `check_fit` (`cargo_m3`, `mining_hold_m3` and so on) |
| `replace` | Optional: the module in the fit to try the others in place of. Else a free slot is used |
| `charge` | Optional: the ammunition or crystal to try them with |
| `resource` | Optional: ore, ice or gas, for a kind that has miners of more than one |
| `character` | One character, or all skills at 5 |
| `max_price` | Optional: ISK for one |

**It answers** with at most 10 modules, best first: name, the goal's number and its change, other
stats that change, CPU and powergrid left, tech level or faction, and Jita price. Also the slots
and hardpoints still free, how many were left out and why (skills, fitting room, ship, price),
and up to 3 better ones that only lack skills, with those skills.

- **Usable** means that the fit breaks no rule it didn't break before.
- **Kinds.** An unknown or too broad `kind` (more than 250 modules) returns the matching groups
  for the AI to choose from, instead of a cut-off list. The exact name of a group always gets that group,
  since "hybrid weapon" with its rigs has more than 250.
- **Gain.** A module that does no more for the goal than an empty slot is left out and counted. With
  `replace`, the change shown is from the fit as it was, so it can also be a loss.
- **Ore, ice and gas** are never ranked together. If a kind has more than one, the AI has to say which
  with `resource`: the group Strip Miner, for one, has ore and ice miners.
- **Ammunition.** Without `charge`, a gun or launcher is tried with the Tech I ammunition that
  does the most damage in it on that ship, bonuses included, and the answer names it. Miners are
  tried without a crystal and capacitor boosters without a charge, and the answer says so.
- **Replacing** compares like with like: the others are tried with the ammunition of the replaced
  module if they take it, and a gun that is in the fit without any counts with some.
- **Capacitor.** Each module shows how the capacitor is with it (`capacitor_now`), so that one that
  makes it run out stands out.
- **Short effects** that then pause for longer, such as an Assault Damage Control's, don't count
  for the ranking. `check_fit` says how long they work.
- **Nothing to improve yet.** If a kind only raises mining or damage that the fit doesn't have yet,
  the answer says to fit the miners or weapons first.
- **Holds.** Cargo modules enlarge the regular cargo. In the trial, Expanded Cargohold II and a
  cargo rig left the 42,000 m³ mining hold of a Miasmos as it was. So a goal names one hold, a hold
  the ship doesn't have is an error that lists those it has, and when no module changes the hold
  asked for, the answer says that instead of ranking ties.
- **Drones** are tried as 5, or as many as the ship can fly.
- **Equal results** are ordered by price, cheapest first.
- **Price.** `max_price` uses EVE's average prices, since they come as one list. The Jita price
  is looked up only for the modules shown, and one that costs more than the limit there is left out
  as well. Without a price a module stays in, marked as such;
  many officer modules are only sold by contract.

**Inside.** The Rust wrapper gets one more function that lists the modules and charges once, when
the ship data is loaded. Trying them uses the existing `Check`, one at a time, so that other users
get their turn in between. A call takes at most 10 seconds, then says that it was too much instead
of ranking half of the modules. Measured with 512 MB and 2 CPUs: the largest groups take up to
4 seconds, and the process at most 107 MB.

**`check_fit`** also gets the slots and hardpoints that are used and in total, so that an AI sees
an empty slot.

## Making the AIs use it

The server's instructions get the way to build a fit: ask for the purpose and budget if they
aren't clear, start from the empty ship, fill the slots that matter most for the purpose with
`find_modules`, then the others, check the whole with `check_fit`, and show it with what it gives
up. The descriptions of `check_fit` and `save_fitting` point to it.

## Constraints

- `docs/security` wins over this file. No new outside service and no new dependency.
- Only the user's own characters and saved fits (SEC-70). Names go through `security.Sanitize`
  (SEC-21). The tool is tagged `Public` only after a review (SEC-20).
- Which prices are asked for is not kept, as today.

## Limits that stay

It finds the best next module, one at a time. Two that are only good together can be missed, so
the AI should compare a few whole fits. Numbers are as exact as those of `check_fit`, of which
mining and damage have not been compared with the game yet; that comes before a release.

## Done when

- The Retriever ranking above comes out the same through the tool.
- Expanded Cargoholds are not offered for the mining hold of a Miasmos.
- No capital module is offered for a Retriever, and no module the character can't use.
- In Claude, ChatGPT and Codex, "make me a mining fit for a Retriever" leads to `find_modules`,
  then `check_fit`, and ends in a fit without problems.
