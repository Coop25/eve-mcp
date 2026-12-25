# Check a ship fit: design

Approved in conversation on 2026-12-25.

**Intent.** When somebody asks their AI about a ship fit, it should answer with calculated
numbers for that character's real skills, not from memory. Today the server lists, prices and
saves fits and says who can fly them, but can't say how good one is.

**Goals**
- One read-only tool, `check_fit`: a pasted EFT fit or the name of a saved one, for one, some or
  all characters, or with every skill at 5.
- It answers with: problems and missing skills, mining per hour, tank, damage, speed, align time,
  capacitor, cargo and mining hold, CPU, powergrid and calibration.
- A second fit gives a comparison.
- Claude, ChatGPT and Codex reach for it by themselves whenever a fit is asked about,
  recommended or saved.
- Still one container without cgo. No character data leaves the server for it.

**Non-goals.** Fleet boosts, wormhole effects, incoming webs and the like, prices (`get_prices`
has them), inventing fits, a page on the panel, ISK per hour (that comes with the mining advisor).

**Anti-goals.** A number that looks exact but leaves something out silently. Whatever was assumed
or is missing is in the answer.

## Approaches

1. **EVEShip.fit's dogma engine as WebAssembly inside the server (chosen).** MIT licence,
   actively released, reads EFT, checks fitting rules. Runs with wazero, a WebAssembly runtime in
   plain Go. Costs: a small Rust wrapper, and one new Go dependency.
2. **The engine's own MCP server, or a program beside ours.** Less code, but it knows no
   characters or saved fits, and is a second thing to run and secure.
3. **pyfa.** The best known, but a desktop program: Python beside a Go server, its calculator
   taken out of it, and GPL terms if it were built in.
4. **Writing the rules ourselves in Go.** Far too much to get right and keep right.

## What the trial showed (2026-12-25, engine 16.0.0, wazero 1.12.0)

- The engine asks its host for nothing: no files, network or clock. It is 0.7 MB.
- Compiling took 0.3 s once, loading the data 0.05 s, a fit about 10 ms, the first 58 ms. It used
  about 15 MB of WebAssembly memory. The container's limit is 512 MB.
- The Rifter of the engine's README came out the same in speed (1048.36 m/s), align time (4.98 s)
  and EHP (3623.46). Its damage was lower, since the README has drones launched; a Rifter has no
  drone bay and the engine reported that.
- Retriever, Strip Miner I, two Mining Laser Upgrade II: 201.92 m³ per 45 s without skills, 352.25
  with all at 5.
- A loaded mining crystal is counted in the mining amount already. Ice, gas and mining drones use
  the same two attributes.

Nothing had been compared with the game when this was written; see "Compared with the game".

## Constraints

- `docs/security` wins over this file. Changes it needs: the npm registry as one more place the
  server downloads from, wazero and the Rust crates as dependencies, the public ship data as
  one more file that is not encrypted, and a requirement on the engine itself (SEC-54).
- Each user reaches only their own characters and fits (SEC-70).
- Names and texts from fits go through `security.Sanitize` (SEC-21).
- One calculation takes at most 5 seconds and the engine at most 64 MB.

## How it works

- **Engine.** A wrapper of a few functions in Rust, `engine/`, with the engine pinned to 16.0.0.
  The built `engine.wasm` is in the repository so that Go builds and tests need no Rust. CI
  builds it again and fails if it differs.
- **Ship data.** `sde.dat` from the npm package `@eveshipfit/sde`, looked for at start and daily.
  Its SHA-512 is checked, then it has to load and calculate a Rifter. Only then does it replace the
  old one, on disk and in use. After a failure the old one stays. Before the first download the
  tool says to try again in a few minutes.
- **Pilot.** Active skill levels, so an Alpha clone counts as one, and the implants of the clone in
  use. Security status is taken as 0.
- **Mining.** Mining amount divided by cycle time, for every active module and launched drone, in m³
  per hour. Lucky extra yield (critical hits), waste, travel of drones and gaps between cycles are
  left out, and the answer says so.

## Making the AIs use it

- The tool's description says when to use it and never to answer such questions from memory.
- The server gives general instructions at connect, which it doesn't have today: check a fit
  before recommending or saving it.
- `get_fittings`, `can_fly`, `plan_skills` and `save_fitting` point to it.

No server can force this. It is tried with ordinary questions in all three programs before the
release.

## Calls made while writing this up

- **Saved fits have no ammunition or crystals loaded**, because EVE doesn't keep that in a fitting.
  The answer names every weapon or miner that could take a charge and has none, since damage would
  read 0 and mining too low.
- Two different saved fits with the same name: the tool asks for the fit itself instead of
  picking one.
- At most 10 characters per call.
- Only English EFT text. Chat links and killmails can come later.
- Turning implants off is not offered; the answer lists those it counted.

## Left to the builder

Names inside the packages, the wording of problems, and how the wrapper passes data, within the
interfaces of the plan.

## Added after the final review

- Pasted text is tidied first: spaces around lines, and `/OFFLINE` in any case.
- `not_running` names the modules and drones the numbers leave out: a cloak, a second propulsion module, drones that stay in the bay.
- With mining and combat drones in one bay, mining is calculated with the mining drones in space and damage with the most damaging ones. The assumptions say that both don't happen at once.
- A mutated module without its rolled values is a problem, so the fit doesn't count as working.
- `implants_counted` is what the engine used: the fit's own implants and boosters too, and not one of the pilot's that the fit replaces.
- Every special hold of a ship is in the stats (planetary goods, minerals, ice, gas, fuel, fleet hangar and
  so on), since the regular cargo is the smallest part of what many haulers carry.
- `mode` names the tactical mode of a tactical destroyer that was counted (its first).
- A comparison leaves out capacitor time, stable capacitor and minutes to fill unless both fits have them.
- A skill the pilot never trained is given to the engine as level 0. Left out, the engine counts the ship's
  bonus per level once, as if it were at 1 (a Miasmos had 46,200 m³ of mining hold, not 42,000). The 201.92 m³
  of the trial above had that error; it is 196.04.

## Compared with the game

- **Miasmos** with 4 Inertial Stabilizers II, a 10MN Afterburner II, 3 Medium Shield Extender I and a Medium Low
  Friction Nozzle Joints II, simulated in the game on 2026-12-25: hitpoints, EHP, speed, align time, capacitor, CPU,
  powergrid, targeting and cargo all match to the digits shown. `TestCheck_LikeTheGame` keeps it so. The window
  didn't show the mining hold, which the engine puts at 46,200 m³ for this pilot (Gallente Hauler 1).
- Still to compare: a mining ship with crystals, and a ship with guns or drones.
