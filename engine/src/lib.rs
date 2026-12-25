//! What internal/dogma calls. Memory goes over as a pointer and a length:
//! `load` and `check` free what they are given, the caller frees what `check`
//! returns.

use std::collections::BTreeMap;
use std::sync::OnceLock;

use esf_data::{Info, InfoNameSde, Sde};
use esf_dogma_engine::{
    Character, Fit, FitItem, ItemResult, Options, Slot, State, Violation, calculate,
};
use serde::{Deserialize, Serialize};

/// Of the types that only exist as what a mutaplasmid made.
const META_GROUP_ABYSSAL: i32 = 15;

const CATEGORY_SKILL: i32 = 16;

static SDE: OnceLock<Sde> = OnceLock::new();
static SKILLS: OnceLock<Vec<i32>> = OnceLock::new();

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

fn answer(input: &[u8]) -> Result<Answer, String> {
    let sde = SDE.get().ok_or("no data")?;
    let request: Request = serde_json::from_slice(input).map_err(|e| e.to_string())?;
    let names = InfoNameSde::new(sde, None).map_err(|e| e.to_string())?;
    /* A ship's bonus per level counts once when its skill is not listed, so
     * those the pilot lacks are listed as 0. */
    let mut skills = request.skills;
    let all = SKILLS.get_or_init(|| {
        sde.types()
            .filter(|t| t.category_id() == CATEGORY_SKILL && t.published())
            .map(|t| t.id())
            .collect()
    });
    for skill in all {
        skills.entry(*skill).or_insert(0);
    }
    let character = Character {
        skills,
        ..Default::default()
    };
    let mut fit = esf_format::import_fit(sde, &names, &request.text, character)
        .map_err(|e| e.to_string())?
        .fit;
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
    let json = match answer(&unsafe { take(ptr, len) }) {
        Ok(answer) => serde_json::to_vec(&answer),
        Err(error) => serde_json::to_vec(&Failure { error }),
    }
    .unwrap_or_default()
    .into_boxed_slice();
    let len = json.len() as u64;
    (Box::into_raw(json).cast::<u8>() as usize as u64) << 32 | len
}
