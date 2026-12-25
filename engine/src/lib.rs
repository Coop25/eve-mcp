//! What internal/dogma calls. Memory goes over as a pointer and a length:
//! `load` and `check` free what they are given, the caller frees what `check`
//! and `list` return.

use std::collections::BTreeMap;
use std::sync::OnceLock;

use esf_data::{Info, InfoNameSde, Sde, eve};
use esf_dogma_engine::{
    Character, Charge, Fit, FitItem, ItemResult, Options, Slot, State, Violation, calculate,
};
use serde::{Deserialize, Serialize};

/// Of the types that only exist as what a mutaplasmid made.
const META_GROUP_ABYSSAL: i32 = 15;

const CATEGORY_MODULE: i32 = 7;
const CATEGORY_CHARGE: i32 = 8;
const CATEGORY_SKILL: i32 = 16;
const CATEGORY_DRONE: i32 = 18;
const CATEGORY_SUBSYSTEM: i32 = 32;

const DAMAGE: [&str; 4] = [
    "emDamage",
    "thermalDamage",
    "kineticDamage",
    "explosiveDamage",
];

static SDE: OnceLock<Sde> = OnceLock::new();
static LEVEL_SKILLS: OnceLock<Vec<i32>> = OnceLock::new();

#[derive(Deserialize)]
struct Request {
    text: String,
    #[serde(default)]
    skills: BTreeMap<i32, u8>,
    #[serde(default)]
    implants: Vec<i32>,
    #[serde(default)]
    ship_stats: Vec<String>,
    #[serde(default)]
    item_stats: Vec<String>,
    #[serde(default)]
    mining_drones: bool,
    r#try: Option<Try>,
}

/// A change of the fit. Without a type it only takes something out.
#[derive(Deserialize)]
struct Try {
    #[serde(default)]
    type_id: i32,
    #[serde(default)]
    charge: i32,
    #[serde(default)]
    quantity: u32,
    #[serde(default)]
    replace: i32,
    #[serde(default)]
    idle: bool,
}

type Stats = BTreeMap<String, f64>;

#[derive(Serialize)]
struct Ship {
    type_id: i32,
    stats: Stats,
}

#[derive(Serialize)]
struct Item {
    type_id: i32,
    #[serde(skip_serializing_if = "Option::is_none")]
    charge: Option<i32>,
    slot: &'static str,
    quantity: u32,
    active: bool,
    takes_charge: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    hardpoint: Option<&'static str>,
    idle: bool,
    no_rolls: bool,
    stats: Stats,
}

#[derive(Serialize)]
struct Answer {
    ship: Ship,
    items: Vec<Item>,
    violations: Vec<Violation>,
    mode: Option<i32>,
}

/// What can be fitted, or loaded into it.
#[derive(Serialize)]
struct Listed<'a> {
    type_id: i32,
    name: &'a str,
    group: &'a str,
    group_id: i32,
    category: i32,
    slot: &'static str,
    tier: &'a str,
    skills: Vec<i32>,
    mines: bool,
    damage: f64,
    volume: f64,
    capacity: f64,
    charge_size: f64,
    charges: Vec<i32>,
}

#[derive(Serialize)]
struct Failure {
    error: String,
}

fn slot_name(slot: Slot) -> &'static str {
    match slot {
        Slot::High(_) => "high",
        Slot::Medium(_) => "medium",
        Slot::Low(_) => "low",
        Slot::Rig(_) => "rig",
        Slot::Subsystem(_) => "subsystem",
        Slot::Service(_) => "service",
        Slot::FighterTube(_) => "fighter_tube",
        Slot::FighterBay => "fighter_bay",
        Slot::Implant(_) => "implant",
        Slot::Booster(_) => "booster",
        Slot::DroneBay => "drone_bay",
        Slot::Cargo => "cargo",
    }
}

fn stats(sde: &Sde, names: &[String], result: &ItemResult) -> Stats {
    names
        .iter()
        .filter_map(|name| {
            let id = Info::attribute_name_to_id(sde, name)?;
            let value = result.attributes.get(&id)?.value;
            value.is_finite().then(|| (name.clone(), value))
        })
        .collect()
}

/// The value a type starts with.
fn base(sde: &Sde, type_id: i32, attribute: &str) -> Option<f64> {
    let id = Info::attribute_name_to_id(sde, attribute)?;
    Info::get_dogma_attributes(sde, type_id)?
        .iter()
        .find(|a| a.attribute_id() == id)
        .map(|a| f64::from(a.value()))
}

fn effects(sde: &Sde, type_id: i32) -> impl Iterator<Item = i32> {
    Info::get_dogma_effects(sde, type_id)
        .into_iter()
        .flatten()
        .map(|e| e.effect_id())
}

/// The rack a module goes into, by the effect that says so.
fn rack(sde: &Sde, type_id: i32) -> Option<fn(u8) -> Slot> {
    effects(sde, type_id).find_map(|effect| {
        Some(match effect {
            11 => Slot::Low as fn(u8) -> Slot,
            12 => Slot::High,
            13 => Slot::Medium,
            2663 => Slot::Rig,
            3772 => Slot::Subsystem,
            _ => return None,
        })
    })
}

fn hardpoint(sde: &Sde, type_id: i32) -> Option<&'static str> {
    effects(sde, type_id).find_map(|effect| match Info::get_dogma_effect(sde, effect)?.name() {
        "turretFitted" => Some("turret"),
        "launcherFitted" => Some("launcher"),
        _ => None,
    })
}

/// Everything players can fit or load, without what mutaplasmids make.
fn listed(sde: &Sde) -> Vec<Listed<'_>> {
    let root = sde.root();
    let groups: BTreeMap<i32, &str> = root
        .groups()
        .into_iter()
        .flatten()
        .map(|g| (g.id(), g.name()))
        .collect();
    let tiers: BTreeMap<i32, &str> = root
        .meta_groups()
        .into_iter()
        .flatten()
        .map(|m| (m.id(), m.name()))
        .collect();
    let numbers = |type_id: i32, name: &str, most: i32| -> Vec<i32> {
        (1..=most)
            .filter_map(|n| base(sde, type_id, &format!("{name}{n}")))
            .map(|v| v as i32)
            .filter(|v| *v != 0)
            .collect()
    };
    sde.types()
        .filter(|t| t.published() && t.meta_group_id() != META_GROUP_ABYSSAL)
        .filter_map(|t| {
            let slot = match t.category_id() {
                CATEGORY_MODULE | CATEGORY_SUBSYSTEM => slot_name(rack(sde, t.id())?(0)),
                CATEGORY_DRONE => slot_name(Slot::DroneBay),
                CATEGORY_CHARGE => "",
                _ => return None,
            };
            let number = |name: &str| base(sde, t.id(), name).unwrap_or_default();
            Some(Listed {
                type_id: t.id(),
                name: t.name(),
                group: groups.get(&t.group_id()).copied().unwrap_or_default(),
                group_id: t.group_id(),
                category: t.category_id(),
                slot,
                tier: tiers.get(&t.meta_group_id()).copied().unwrap_or_default(),
                skills: numbers(t.id(), "requiredSkill", 6),
                mines: number("miningAmount") > 0.0,
                damage: if t.category_id() == CATEGORY_CHARGE {
                    DAMAGE.iter().map(|name| number(name)).sum()
                } else {
                    0.0
                },
                volume: t.volume().unwrap_or_default().into(),
                capacity: t.capacity().unwrap_or_default().into(),
                charge_size: number("chargeSize"),
                charges: numbers(t.id(), "chargeGroup", 5),
            })
        })
        .collect()
}

/// Makes the change, before anything decides what runs.
fn change(sde: &Sde, fit: &mut Fit, change: &Try) -> Result<(), String> {
    let mut place = fit.items.len();
    let mut slot = None;
    if change.replace != 0 {
        let fitted = |item: &FitItem| {
            item.type_id == change.replace
                && !matches!(item.slot, Slot::Cargo | Slot::Implant(_) | Slot::Booster(_))
        };
        place = fit
            .items
            .iter()
            .position(fitted)
            .ok_or("what is to be replaced is not in the fit")?;
        let old = fit.items.remove(place).slot;
        slot = Some(old);
        if old == Slot::DroneBay {
            fit.items.retain(|item| !fitted(item));
            place = place.min(fit.items.len());
        }
    }
    if change.type_id == 0 {
        return Ok(());
    }
    let (slot, quantity) = if let Some(rack) = rack(sde, change.type_id) {
        let same = slot.filter(|old| slot_name(*old) == slot_name(rack(0)));
        let free = (0..u8::MAX)
            .map(rack)
            .find(|slot| fit.items.iter().all(|item| item.slot != *slot));
        (same.or(free).ok_or("no slot")?, 1)
    } else {
        (Slot::DroneBay, change.quantity.max(1))
    };
    fit.items.insert(
        place,
        FitItem {
            type_id: change.type_id,
            slot,
            quantity,
            state: if change.idle {
                State::Online
            } else {
                State::Active
            },
            charge: (change.charge != 0).then_some(Charge {
                type_id: change.charge,
            }),
            mutation: None,
            fighter_abilities: None,
            booster_side_effects: Default::default(),
            spool: None,
        },
    );
    Ok(())
}

/// Whether an item in this slot does something by being active.
fn runs(slot: Slot) -> bool {
    !matches!(slot, Slot::Cargo | Slot::Implant(_) | Slot::Booster(_))
}

/// Launches the mining drones in place of the others.
fn launch_mining_drones(sde: &Sde, fit: &mut Fit) {
    for item in &mut fit.items {
        if item.slot == Slot::DroneBay {
            let mines = base(sde, item.type_id, "miningAmount").is_some_and(|v| v > 0.0);
            item.state = if mines { State::Active } else { State::Offline };
        }
    }
    esf_format::post_load(sde, fit); // keeps those in the bay that are too many
}

/// The skills whose level itself changes something else, such as a bonus of the
/// ship. The others only change a bonus of their own by it, and do nothing
/// when they are missing.
fn level_skills(sde: &Sde) -> Vec<i32> {
    let level = Info::attribute_name_to_id(sde, "skillLevel");
    sde.types()
        .filter(|t| t.category_id() == CATEGORY_SKILL && t.published())
        .map(|t| t.id())
        .filter(|skill| {
            effects(sde, *skill)
                .filter_map(|effect| Info::get_dogma_effect(sde, effect)?.modifiers())
                .flatten()
                .any(|m| {
                    Some(m.modifying_attribute_id()) == level
                        && m.domain() != eve::ModifierDomain::ItemID
                })
        })
        .collect()
}

fn answer(input: &[u8]) -> Result<Answer, String> {
    let sde = SDE.get().ok_or("no data")?;
    let request: Request = serde_json::from_slice(input).map_err(|e| e.to_string())?;
    let names = InfoNameSde::new(sde, None).map_err(|e| e.to_string())?;
    /* A ship's bonus per level counts once when its skill is not listed, so
     * those the pilot lacks are listed as 0. Not all skills: each costs time. */
    let mut skills = request.skills;
    for skill in LEVEL_SKILLS.get_or_init(|| level_skills(sde)) {
        skills.entry(*skill).or_insert(0);
    }
    let character = Character {
        skills,
        ..Default::default()
    };
    let mut fit =
        esf_format::eft::load_eft(&names, request.text.trim()).map_err(|e| format!("EFT: {e}"))?;
    fit.character = character;
    if let Some(wanted) = &request.r#try {
        change(sde, &mut fit, wanted)?;
    }
    esf_format::post_load(sde, &mut fit);
    for type_id in request.implants {
        let Some(place) = base(sde, type_id, "implantness") else {
            continue;
        };
        let slot = Slot::Implant(place as u8);
        if fit.items.iter().any(|item| item.slot == slot) {
            continue; // the fit's own goes first
        }
        fit.items.push(FitItem {
            type_id,
            slot,
            quantity: 1,
            state: State::Active,
            charge: None,
            mutation: None,
            fighter_abilities: None,
            booster_side_effects: Default::default(),
            spool: None,
        });
    }
    if request.mining_drones {
        launch_mining_drones(sde, &mut fit);
    }
    let options = Options {
        validate: true,
        ..Default::default()
    };
    let calculation = calculate(sde, &fit, &options);
    let items = fit
        .items
        .iter()
        .zip(&calculation.items)
        .map(|(item, result)| Item {
            type_id: item.type_id,
            charge: item.charge.as_ref().map(|c| c.type_id),
            slot: slot_name(item.slot),
            quantity: item.quantity,
            active: result.state >= State::Active,
            takes_charge: base(sde, item.type_id, "chargeGroup1").is_some(),
            hardpoint: hardpoint(sde, item.type_id),
            idle: runs(item.slot)
                && result.max_state >= State::Active
                && result.state < State::Active,
            no_rolls: item.mutation.is_none()
                && Info::get_type(sde, item.type_id)
                    .is_some_and(|t| t.meta_group_id() == META_GROUP_ABYSSAL),
            stats: stats(sde, &request.item_stats, result),
        })
        .collect();
    Ok(Answer {
        ship: Ship {
            type_id: fit.ship.type_id,
            stats: stats(sde, &request.ship_stats, &calculation.ship),
        },
        items,
        violations: calculation.violations.unwrap_or_default(),
        mode: fit.ship.mode,
    })
}

/// Takes back what `alloc` or `check` gave out.
///
/// # Safety
/// `ptr` and `len` have to be from one of them, and unused since.
unsafe fn take(ptr: *mut u8, len: usize) -> Vec<u8> {
    unsafe { Box::from_raw(std::ptr::slice_from_raw_parts_mut(ptr, len)) }.into_vec()
}

#[unsafe(no_mangle)]
pub extern "C" fn alloc(len: usize) -> *mut u8 {
    Box::into_raw(vec![0u8; len].into_boxed_slice()).cast()
}

/// # Safety
/// See `take`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn free(ptr: *mut u8, len: usize) {
    drop(unsafe { take(ptr, len) });
}

/// The build number of the data, or -1 when it is none, or was loaded before.
///
/// # Safety
/// See `take`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn load(ptr: *mut u8, len: usize) -> i32 {
    let Ok(sde) = Sde::new(unsafe { take(ptr, len) }) else {
        return -1;
    };
    let build = sde.build_number();
    match SDE.set(sde) {
        Ok(()) => build,
        Err(_) => -1,
    }
}

/// # Safety
/// See `take`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn check(ptr: *mut u8, len: usize) -> u64 {
    give(answer(&unsafe { take(ptr, len) }))
}

/// JSON of what `listed` has.
#[unsafe(no_mangle)]
pub extern "C" fn list() -> u64 {
    give(SDE.get().map(listed).ok_or_else(|| "no data".to_owned()))
}

/// Hands out JSON as its address and length.
fn give(result: Result<impl Serialize, String>) -> u64 {
    let json = match result {
        Ok(answer) => serde_json::to_vec(&answer),
        Err(error) => serde_json::to_vec(&Failure { error }),
    }
    .unwrap_or_default()
    .into_boxed_slice();
    let len = json.len() as u64;
    (Box::into_raw(json).cast::<u8>() as usize as u64) << 32 | len
}
