# Find Modules Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A read-only MCP tool, `find_modules`, that tries every module of a kind in a fit and ranks them by what the user cares about, so that AIs can build a fit from nothing.

**Architecture:** The engine wrapper learns two things: to list what can be fitted, and to calculate a fit with one item added, replaced or removed. `internal/dogma` passes both on. `internal/mcpserver` chooses the candidates, tries them one by one, and ranks, prices and explains them with the code `check_fit` already has.

**Tech Stack:** Go 1.26, wazero 1.12.0, Rust (build time only, in Docker), `esf-dogma-engine`, `esf-data` and `esf-format` 16.0.0. No new dependency.

**Spec:** `docs/superpowers/specs/2026-12-25-find-modules-design.md`

## Global Constraints

- `docs/security` wins over the spec and this plan. No new outside service, no new dependency.
- At most 10 modules shown, and up to 3 better ones that only lack skills.
- A kind of more than 250 modules returns its groups instead. One call tries for at most 10 seconds.
- Only modules, rigs, subsystems and drones (categories 7, 32, 18) that are published and not Abyssal (meta group 15).
- Everything from a fit, a character or the ship data that is shown goes through `security.Sanitize`.
- Nothing is left out silently: it is counted in `left_out`, or in `assumptions` or `notes`.
- The engine keeps no imports, 64 MB and 5 seconds per calculation. After changing `engine/`, run `sh engine/build.sh` (needs Docker) and commit `engine.wasm` with it.
- Tests of the real engine need `DOGMA_TEST_DATA`, the `sde.dat` of `@eveshipfit/sde` 14.3857798.0. They are skipped without it, so set it: a skipped test proves nothing.

## Review Focus

- The fit already breaks a rule, such as too little CPU: a module that makes it no worse stays usable, one that makes it worse isn't (Task 3).
- `replace` names something that isn't in the fit, or `kind` belongs in another slot than it: an error or a count that says so, not an empty list (Task 4).
- No free slot: an error that says to give `replace`, before anything is tried (Task 4).
- The price service fails: the modules still come, with EVE's average price or none, and a note (Task 5).
- A module that needs a charge that isn't a weapon's, such as a capacitor booster: it does nothing empty, and the answer says that it was tried empty (Task 4).

## Files

| File | For |
| --- | --- |
| `engine/src/lib.rs`, `internal/dogma/engine.wasm` | `list`, `try`, hardpoints |
| `internal/dogma/dogma.go`, `data.go` | `Catalog`, `Request.Try` |
| `internal/mcpserver/fit_slots.go` | Slots and hardpoints used and in total |
| `internal/mcpserver/modules_pick.go` | Which modules a `kind` means, goals, ammunition: no calculating |
| `internal/mcpserver/modules_rank.go` | Trying, usable or not, ranking |
| `internal/mcpserver/tools_modules.go` | The tool: input, output, prices |

Each has a `_test.go`, except that slots are tested in `tools_fit_test.go`.

---

### Task 1: The engine lists modules and tries one

**Files:** Modify `engine/src/lib.rs`, `internal/dogma/engine.wasm`, `internal/dogma/dogma.go`, `internal/dogma/data.go`. Test: `internal/dogma/dogma_test.go`.

**Produces:**

```go
// Type is something that can be fitted, or loaded into it.
type Type struct {
	ID         int32   `json:"type_id"`
	Name       string  `json:"name"`
	Group      string  `json:"group"`
	Category   int32   `json:"category"`   // 7 module or rig, 8 charge, 18 drone, 32 subsystem
	Slot       string  `json:"slot"`       // high, medium, low, rig, subsystem, drone_bay; "" for a charge
	Tier       string  `json:"tier"`       // Tech I, Faction and so on; "" when EVE names none
	Skills     []int32 `json:"skills"`     // it requires, at any level
	Mines      bool    `json:"mines"`
	Damage     float64 `json:"damage"`     // of a charge: all four types together, before bonuses
	Volume     float64 `json:"volume"`
	Capacity   float64 `json:"capacity"`
	ChargeSize float64 `json:"charge_size"` // 0 for none
	GroupID    int32   `json:"group_id"`
	Charges    []int32 `json:"charges"`    // the group IDs it can be loaded with
}

func (e *Engine) Catalog(ctx context.Context) ([]Type, error) // ErrNoData without data; don't change it

// Try changes the fit before it is calculated. Without TypeID it only removes.
type Try struct {
	TypeID   int32 `json:"type_id,omitempty"`
	Charge   int32 `json:"charge,omitempty"`
	Quantity int64 `json:"quantity,omitempty"` // of drones; 0 is 1
	Replace  int32 `json:"replace,omitempty"`  // takes out the first module of this type, or all its drones
}
```
`Request` gains `Try *Try` (`json:"try,omitempty"`), `Item` gains `Hardpoint string` (`turret`, `launcher` or `""`).

- [ ] **Step 1: Write the failing tests** (all with `withData`)

`TestCatalog`: more than 4,000 entries aren't charges; none is Abyssal; none is in category 66; and exactly:

| Name | Group | Slot | Tier | Mines | Requires |
| --- | --- | --- | --- | --- | --- |
| Mining Laser Upgrade II | Mining Upgrade | low | Tech II | no | |
| Ice Harvester II | Strip Miner | high | Tech II | yes | 16281 |
| Modulated Strip Miner II | Frequency Mining Laser | high | Tech II | yes | 3386 |
| Hobgoblin II | Combat Drone | drone_bay | Tech II | no | |

`TestCatalog_NoData`: `errors.Is(err, ErrNoData)`.

`TestCheck_Try`, with `strip = "[Retriever, x]\nMining Laser Upgrade II\n\nStrip Miner I\nStrip Miner I\n"`, all skills at 5 and the IDs taken from the catalog:
  - adding a second Mining Laser Upgrade II gives the same stats and violations as the text with two of them;
  - replacing the Mining Laser Upgrade II by an 'Aoede' one gives the same as the text with that one;
  - `Try{Replace: …}` alone gives the same as the text without it;
  - replacing a module the fit doesn't have is a `FitError` containing `not in the fit`;
  - adding `Hobgoblin II` with quantity 5 to `[Vexor, x]` gives the same as the text with `Hobgoblin II x5`;
  - a Light Neutron Blaster II added to `[Rifter, x]` with an Antimatter Charge S has that charge and `Hardpoint` `turret`;
  - replacing the 10MN Afterburner II of a fit that also has a 50MN Microwarpdrive II after it lets the microwarpdrive run (`Active`).

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/dogma -run 'Catalog|Check_Try' -count=1`
Expected: FAIL to compile, `e.Catalog undefined`

- [ ] **Step 3: Implement in `engine/src/lib.rs`**

- Export `list() u64`, answering like `check` with JSON of all entries, or `{"error"}` without data. It covers categories 7, 8, 18 and 32, published, meta group not 15. Names of groups and tiers come from `sde.root().groups()` and `.meta_groups()`. A type of category 7 or 32 without a slot is left out (there are 4: the Lux weapons).
- The slot is the first effect of these: 11 low, 12 high, 13 medium, 2663 rig, 3772 subsystem. The hardpoint is by the effect of the name `turretFitted` or `launcherFitted`, as in the engine's own validation.
- `mines` is a base `miningAmount` above 0. `skills` are `requiredSkill1` to `6`. `charges` are `chargeGroup1` to `5`.
- `answer` reads the text with `esf_format::eft::load_eft` in place of `import_fit`, sets the character, applies `try`, and then calls `esf_format::post_load`. The order matters: states set before the change would leave the microwarpdrive above switched off. Errors keep the prefix `EFT: `. `internal/mcpserver` only ever sends EFT.
- An added module goes into the lowest free index of its rack; one that replaces another of the same rack takes its place. It is asked to be `Active`. A drone goes into the drone bay with its quantity.

- [ ] **Step 4: Implement in Go**

`Catalog` asks `list` once per instance of new ship data and keeps the answer beside `e.build`; it is set in the two places that set `e.build` (`Open` and `data.go`), so a crash doesn't lose it.

- [ ] **Step 5: Build and run everything of the package**

Run: `sh engine/build.sh && go test ./internal/dogma -count=1`
Expected: PASS, including `TestEngine_NoImports` and `TestCheck_LikeTheGame`

- [ ] **Step 6: Commit** `feat(dogma): List what can be fitted and try one item in a fit`

---

### Task 2: `check_fit` tells the slots

**Files:** Create `internal/mcpserver/fit_slots.go`. Modify `tools_fit.go`. Test: `tools_fit_test.go`.

**Consumes:** `Item.Hardpoint`.

**Produces:**

```go
type slotCount struct {
	Used  int `json:"used"`
	Total int `json:"total"`
}

var askSlots []string                               // the ship attributes it needs; part of askShip
func slotsOf(r dogma.Result) map[string]slotCount   // high, medium, low, rig, subsystem, turret, launcher
```
`pilotOut` gains `Slots map[string]slotCount` (`json:"slots"`, "slots and hardpoints used and in total; a weapon takes a hardpoint and a high slot").

- [ ] **Step 1: Write the failing test** `TestCheckFit_Slots` with `realEngine`: the Miasmos fit of `TestCheck_LikeTheGame` has low 4 of 4, medium 4 of 4 and rig 1 of 3, as the game shows. A kind with 0 used and 0 in total isn't in the map (a Miasmos has no `subsystem`).
- [ ] **Step 2: Run it.** `go test ./internal/mcpserver -run CheckFit_Slots -count=1`. Expected: FAIL, no `slots`
- [ ] **Step 3: Implement.** The totals are the ship's `hiSlots`, `medSlots`, `lowSlots`, `rigSlots`, `maxSubSystems`, `turretSlotsLeft` and `launcherSlotsLeft` (despite its name the total: the engine's own validation compares it with all that are used).
- [ ] **Step 4: Run** `go test ./internal/mcpserver -run CheckFit -count=1`. Expected: PASS
- [ ] **Step 5: Commit** `feat(mcp): Show used and free slots in check_fit`

---

### Task 3: Choosing and judging, without the tool

**Files:** Create `internal/mcpserver/modules_pick.go`, `modules_rank.go` and their tests. No engine needed: the tests make their own `dogma.Type` and `dogma.Result` values.

**Consumes:** `dogma.Type`, `dogma.Result`, `fitStats`, `holdStats`, `minedHour`.

**Produces:**

```go
// modulesOf are the types a kind means. When they are none or more than
// maxKind (250), types is nil and groups are the names to choose from.
func modulesOf(all []dogma.Type, kind string) (types []dogma.Type, groups []string)

func minesWhat(t dogma.Type) string // "ice" with skill 16281, "gas" with 25544, else "ore"; "" when it mines nothing

// ammoFor is the Tech I charge of the most damage that a weapon takes.
func ammoFor(all []dogma.Type, weapon dogma.Type) (dogma.Type, bool)

type goal struct {
	name string // as asked
	stat string // key of the stats
}
func goalOf(name string, stats map[string]float64) (goal, error) // stats of the fit as it is, for the holds it has
func (g goal) value(stats map[string]float64) float64            // higher is better, for every goal
func (g goal) shown(stats map[string]float64) float64            // as the user reads it

func worse(before, after dogma.Result) (rules, skills bool) // whether after breaks what before didn't, or by more
```

- [ ] **Step 1: Write the failing tests**

`TestModulesOf`. A type matches when every word of the kind is in its group's name, or every word is in its own name; case and a final "s" of a word don't matter.

| Kind | Gives |
| --- | --- |
| `strip miners` | Strip Miner I, Ice Harvester II (group Strip Miner) and Modulated Strip Miner II (group Frequency Mining Laser) |
| `cargo` | Cargo Scanner I, Expanded Cargohold II, Medium Cargohold Optimization I |
| `hobgoblin` | Hobgoblin I and II |
| `Hybrid Weapon`, with 223 guns and 56 of Rig Hybrid Weapon | the 223 guns: over the limit, an exact group name gets that group |
| `rig`, with 300 types in three groups | no types, the three groups |
| `shield thing` | no types, the groups that have one of the words |
| `xyz` | no types, all groups |
| empty | no types, all groups |

Charges never match.

`TestAmmoFor`: takes the group and size into account, leaves out what is larger than the capacity, Tech II and faction charges, and charges without damage; equal damage takes the lowest ID; a miner has none.

`TestGoal`:

| Goal | Stat | Better |
| --- | --- | --- |
| `mining` | `mining_m3_per_hour` | higher |
| `tank` | `ehp` | higher |
| `damage` | `dps` | higher |
| `speed` | `speed_m_s` | higher |
| `align time`, `align_time` | `align_seconds` | lower |
| `capacitor` | `cap_stable_percent`, else `cap_lasts_seconds` | stable before any time, then higher |
| `cargo_m3`, `mining_hold_m3`, any of `holdStats` | itself | higher |

`ice_hold_m3` for a Miasmos is an error that names `cargo_m3` and `mining_hold_m3`. An unknown goal is an error that lists the goals.

`TestWorse`. Two violations are the same when the rule's type, resource, slot, limit, type ID and the type of the item it is about are the same. After is worse when it has one that before lacks, or the same one by more (`used - available`, `used - allowed`, or a higher `required`).
  - CPU over by 5 before and by 5 after: not worse. By 6 after: `rules`.
  - A missing skill that before had at the same level: not worse. A new one: `skills` only.
  - `not_a_skill` never counts.

- [ ] **Step 2: Run them.** `go test ./internal/mcpserver -run 'ModulesOf|AmmoFor|TestGoal|TestWorse' -count=1`. Expected: FAIL to compile
- [ ] **Step 3: Implement.** Errors are `userError`s.
- [ ] **Step 4: Run them again.** Expected: PASS
- [ ] **Step 5: Commit** `feat(mcp): Choose modules by kind and judge them by goal`

---

### Task 4: `find_modules`

**Files:** Create `internal/mcpserver/tools_modules.go`, `tools_modules_test.go`. Modify `modules_rank.go`, `tools_fit.go`, `tools_character.go` (registration, next to `check_fit`), `tools_fit_test.go` (`fakeFits.Catalog`).

**Consumes:** Tasks 1 to 3; `d.fitText`, `statsOf`, `change`, `problems`.

**Produces:**

```go
type Fits interface { // gains
	Catalog(ctx context.Context) ([]dogma.Type, error)
}

// changed from (ctx, checkFitIn, *checkFitOut); check_fit uses it too
func (d *deps) fitPilots(ctx context.Context, who string, allSkillsV bool) (pilots []fitPilot, asOf string, notes charNotes, err error)

// calculated is one calculation, with the mining drones apart when there are other drones: moved out of checkFit
func (d *deps) calculated(ctx context.Context, r dogma.Request) (result, mining dogma.Result, err error)

type findModulesIn struct {
	Fit, Kind, Goal                       string  // required
	Replace, Charge, Resource, Character  string
	AllSkillsV                            bool    `json:"all_skills_5,omitempty"`
	MaxPrice                              float64 `json:"max_price,omitempty"`
}

type findModulesOut struct {
	Modules     []moduleOut          `json:"modules"`
	NeedSkills  []moduleOut          `json:"better_with_more_skills,omitempty"`
	Groups      []string             `json:"groups,omitempty"`  // instead of modules: ask again with one as kind
	LeftOut     map[string]int       `json:"left_out,omitempty"`
	Before      map[string]float64   `json:"stats_before"`
	Slots       map[string]slotCount `json:"slots_before"`
	Character   string               `json:"character"`
	Assumptions []string             `json:"assumptions"`
	Notes       charNotes            `json:"notes,omitempty"`
	DataBuild   int32                `json:"ship_data_build"`
	DataAsOf    string               `json:"data_as_of"`
}

type moduleOut struct {
	Name          string             `json:"name"`
	Slot          string             `json:"slot"`
	Tier          string             `json:"tier,omitempty"`
	Quantity      int64              `json:"quantity,omitempty"` // of drones
	Charge        string             `json:"charge,omitempty"`
	Result        float64            `json:"result"`             // the goal's number with it
	Change        map[string]float64 `json:"change"`             // all stats, from the fit as it was
	CPULeft       float64            `json:"cpu_left"`
	PowergridLeft float64            `json:"powergrid_left"`
	MissingSkills []planSkill        `json:"missing_skills,omitempty"`
	Price         float64            `json:"price,omitempty"`      // Task 5
	PriceFrom     string             `json:"price_from,omitempty"` // Task 5: "Jita sell" or "EVE average"
}
```
Keys of `left_out`: `more_training`, `does_not_fit` (breaks a rule), `no_free_slot`, `other_resource`, `no_gain`, `too_expensive` (Task 5), `not_shown` (usable, but after the 10th).

- [ ] **Step 1: Write the failing tests with the fake engine**

- `TestFindModules_Input`: empty `fit`, `kind` or `goal`; more than one character without naming one (the error says to name one); a `replace` or `charge` that is no item of the catalog; a `replace` that isn't in the fit; a `resource` other than ore, ice and gas. Each is a `userError` that names the input.
- `TestFindModules_NoSlot`: every candidate needs a low slot, 3 of 3 are used, no `replace`: an error that contains `replace`, after a single calculation.
- `TestFindModules_OtherRack`: with `replace` in a low slot, candidates for other slots are counted in `no_free_slot` and not tried.
- `TestFindModules_Resources`: a kind of ore and ice miners without `resource` is an error that names both. With `resource: "ore"` the ice miners are in `other_resource`.
- `TestFindModules_LeftOut`: 14 usable modules, 2 lacking a skill (1 of them better than the best usable), 1 over CPU, 1 without gain. Gives 10 modules in order, 1 in `better_with_more_skills` with its skill, and `not_shown` 4, `more_training` 2, `does_not_fit` 1, `no_gain` 1.
- `TestFindModules_NothingHelps`: no candidate changes the goal: `modules` is empty and a note says that no module of this kind changes `mining_hold_m3` on this ship.
- `TestFindModules_Groups`: kind `xyz` gives `groups` and no error, and nothing is calculated.
- `TestTryAll_TooSlow`: with a limit of 1 ms and an engine that takes 5 ms, a `userError` that says to use a narrower kind. No partial ranking.
- `TestFindModules_Charges`: a gun gets the ammunition of `ammoFor` and names it. With `charge` it gets that one, also a miner. A capacitor booster is tried empty and an assumption says so.
- `TestFindModules_Sanitized`: a catalog name with a control character comes out without it.

- [ ] **Step 2: Write the failing tests with `realEngine`** (all skills at 5, prices empty)

- `TestFindModules_Retriever`: fit `strip` of Task 1, kind `mining upgrade`, goal `mining`. The first is Filmir's Modified with 57,395 m³ an hour, then 'Aoede' 56,878, then 'Carpo' and II with 56,360 each, all within 1.
- `TestFindModules_NoCapitals`: `[Retriever, draft]`, kind `armor plate`, goal `tank`: no name contains `25000mm`, and `does_not_fit` is above 0.
- `TestFindModules_MiasmosHold`: `[Miasmos, draft]`, kind `cargo`, goal `mining_hold_m3`: no modules and the note. With goal `cargo_m3`, Expanded Cargohold II is among them.
- `TestFindModules_Replace`: replacing the Mining Laser Upgrade II of `strip` by kind `mining upgrade`: the II itself has no change of mining, the Elara a loss.
- `TestFindModules_Drones`: `[Vexor, draft]`, kind `hobgoblin`, goal `damage`: quantity 5. `[Rifter, draft]`: an error, since it has no drone bay.

- [ ] **Step 3: Run them.** `go test ./internal/mcpserver -run 'FindModules|TryAll' -count=1`. Expected: FAIL to compile
- [ ] **Step 4: Implement**, in this order of a call:

1. Check the input, get the fit's text, the pilot and the catalog. `modulesOf`; return `groups` if that is the answer.
2. Calculate the fit as it is (`before`). With `replace`, also without that module (`empty`); else `empty` is `before`. Gain is measured from `empty`, `change` from `before`.
3. Leave out by `resource`, then by slot. A drone needs a drone bay; its quantity is the lowest of 5, what the free bay holds and what the free bandwidth allows, at least 1.
4. Try the rest one by one through `tryAll(ctx, limit time.Duration, n int, try func(ctx context.Context, i int) error) error`. It checks the limit (10 s) between two tries and never cancels one: a cancelled calculation costs the engine its instance.
5. `worse(before, after)`: `rules` is `does_not_fit`, only `skills` is `more_training`, else usable. Then `no_gain`.
6. Sort by `goal.value`, then price if known, then name. Of those lacking skills keep the best 3 that beat the best usable one.

Take the assumptions `check_fit` always gives, and add: miners are tried without a crystal; what other modules were tried empty; drones all in space; this is the best next module, and two that are only good together can be missed.

- [ ] **Step 5: Run them again**, and `-run CheckFit`. Expected: PASS
- [ ] **Step 6: Go through SEC-20, SEC-21, SEC-22 and SEC-70** for the tool: only the user's own characters and fits, no free text of others unsanitized, `dataNotice` there. Only then register it as `Public` with this description:

> Find the best modules, rigs or drones for a ship or fit: tries every one of a kind in it with a character's own skills and ranks them by mining, tank, damage, speed, align time, capacitor or a cargo hold. Always use this to choose modules, and to make a fit from nothing: start with only the ship, as [Retriever, draft], and fill one kind of slot at a time. Never pick modules from memory. Check the finished fit with check_fit.

Add the tool to the lists in `server_test.go`.

- [ ] **Step 7: Commit** `feat(mcp): Add find_modules, which ranks modules by what they do in a fit`

---

### Task 5: Prices

**Files:** Modify `tools_modules.go`, `modules_rank.go`. Test: `tools_modules_test.go`.

**Consumes:** `Market.Averages`, `Market.Jita`, `isk`.

- [ ] **Step 1: Write the failing tests**

- `TestFindModules_MaxPrice`: with `max_price` 1,000,000, a module with an average of 2,000,000 is in `too_expensive` and never calculated; one without an average stays, has no `price`, and a note says that some have no known price and may only be sold by contract.
- `TestFindModules_EqualByPrice`: equal results come cheapest first, those without a price last.
- `TestFindModules_JitaOnlyShown`: Jita is asked once, for at most 13 types, all of them shown.
- `TestFindModules_NoPrices`: `Jita` fails: `price` is the average, `price_from` is `EVE average`. `Averages` fails too: no prices and a note. With `max_price` set and no averages it is an error, since the limit can't be kept.
- A negative `max_price` is an error.

- [ ] **Step 2: Run them.** `-run FindModules`. Expected: FAIL
- [ ] **Step 3: Implement.** The price is Jita's `Sell`, or the average when nobody sells there. For drones it is for one.
- [ ] **Step 4: Run them again.** Expected: PASS
- [ ] **Step 5: Commit** `feat(mcp): Show prices in find_modules and keep to a budget`

---

### Task 6: The AIs build fits with it

**Files:** Modify `server.go` (`instructions`), `tools_fit.go` (`checkFitText`), `tools_action.go` (`save_fitting`), `README.md`, `docs/security/security-architecture.md`, `docs/security/threat-model.md`, the design's status. Test: `server_test.go`.

- [ ] **Step 1: Write the failing test** in `server_test.go`: the instructions contain `find_modules` and `[Ship, draft]`, and the descriptions of `check_fit` and `save_fitting` contain `find_modules`.
- [ ] **Step 2: Run it.** Expected: FAIL
- [ ] **Step 3: Implement.** Append to the instructions:

> To make a fit, ask what it is for and the budget if that isn't clear. Start from the empty ship, [Ship, draft], fill the slots that matter most for the purpose with find_modules, then the others, one kind at a time, adding what you chose to the fit each time. Check the whole with check_fit, compare it with one or two others, and show it with what it gives up.

To `check_fit`: "To choose modules, use find_modules." To `save_fitting`: "Choose modules with find_modules and check it with check_fit first." In the README add the tool to the table. In the security documents add `find_modules` wherever `check_fit` stands, and that prices go to nobody new.

- [ ] **Step 4: Commit** `feat(mcp): Tell clients how to make a fit from nothing`

---

## Before the pull request

- [ ] `gofmt -l .` prints nothing; `go vet ./...` and `staticcheck ./...` are clean.
- [ ] The full suite with the race detector passes with `DOGMA_TEST_DATA` set. Run `internal/mcpserver` as four shards beside the other packages.
- [ ] `sh engine/build.sh --no-cache` leaves `engine.wasm` unchanged.
- [ ] Time with the real engine: kind `Hybrid Weapon` in `[Vexor, draft]`, the largest group with 223. Expected: below 5 seconds. Write the result into the design.
- [ ] The container under the production limits (512 MB, read-only): the memory after a `find_modules` call, written into the design.
- [ ] A fresh review of the whole branch, with the Review Focus above.

After it is on the server: "make me a mining fit for a Retriever" in Claude, ChatGPT and Codex.
