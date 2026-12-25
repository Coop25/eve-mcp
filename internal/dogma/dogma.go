// Package dogma calculates what EVE ship fits do, with EVEShip.fit's dogma
// engine. The engine is WebAssembly built from /engine, and reaches nothing
// outside its own memory (SEC-54).
package dogma

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

//go:embed engine.wasm
var engineWasm []byte

// compiled code is the same for every Engine.
var cache = wazero.NewCompilationCache()

const (
	memoryPages = 1024 // of 64 KiB: 64 MiB
	checkTime   = 5 * time.Second
	loadTime    = 15 * time.Second
)

// ErrNoData is for before the first download of the ship data.
var ErrNoData = errors.New("dogma: no ship data yet")

// FitError is why a fit can't be read. Its text has names from the fit in it.
type FitError string

func (e FitError) Error() string { return string(e) }

// Request is a fit in EFT format and who flies it. The stats are names of
// EVE's attributes and of those the engine adds; see https://sde.eveship.fit.
type Request struct {
	Fit       string        `json:"text"`
	Skills    map[int32]int `json:"skills,omitempty"`
	Implants  []int32       `json:"implants,omitempty"` // one the fit has in the same slot goes first
	ShipStats []string      `json:"ship_stats,omitempty"`
	ItemStats []string      `json:"item_stats,omitempty"`
	// MiningDrones launches the mining drones; else the most damaging ones go first.
	MiningDrones bool `json:"mining_drones,omitempty"`
	Try          *Try `json:"try,omitempty"`
}

// Try changes the fit before it is calculated. Without TypeID it only removes.
type Try struct {
	TypeID   int32 `json:"type_id,omitempty"`
	Charge   int32 `json:"charge,omitempty"`
	Quantity int64 `json:"quantity,omitempty"` // of drones; 0 is 1
	Replace  int32 `json:"replace,omitempty"`  // takes out the first module of this type, or all its drones
	Idle     bool  `json:"idle,omitempty"`     // online, but not running
}

// Type is something that can be fitted, or loaded into it.
type Type struct {
	ID         int32   `json:"type_id"`
	Name       string  `json:"name"`
	Group      string  `json:"group"`
	GroupID    int32   `json:"group_id"`
	Category   int32   `json:"category"` // CategoryCharge and so on
	Slot       string  `json:"slot"`     // high, medium, low, rig, subsystem, drone_bay; "" for a charge
	Tier       string  `json:"tier"`     // Tech I, Faction and so on; "" when EVE names none
	Skills     []int32 `json:"skills"`   // it requires, at any level
	Mines      bool    `json:"mines"`
	Damage     float64 `json:"damage"` // of a charge: all four types together, before bonuses
	Volume     float64 `json:"volume"`
	Capacity   float64 `json:"capacity"`
	ChargeSize float64 `json:"charge_size"` // 0 for none
	Charges    []int32 `json:"charges"`     // the group IDs it can be loaded with
}

// Categories of what the catalog has. Rigs are modules.
const (
	CategoryModule    = 7
	CategoryCharge    = 8
	CategoryDrone     = 18
	CategorySubsystem = 32
)

// Result has the stats asked for, as far as the engine gives them.
type Result struct {
	Ship       Part        `json:"ship"`
	Items      []Item      `json:"items"`
	Violations []Violation `json:"violations"`
	Mode       int32       `json:"mode"` // the tactical destroyer mode counted, 0 for none
}

// Part is the ship or an item of the fit.
type Part struct {
	TypeID int32              `json:"type_id"`
	Stats  map[string]float64 `json:"stats"`
}

// Item is a module, or a stack of drones, or an implant and so on.
type Item struct {
	Part
	Charge      int32  `json:"charge"` // 0 for none
	Slot        string `json:"slot"`   // high, drone_bay, cargo and so on
	Quantity    int64  `json:"quantity"`
	Active      bool   `json:"active"` // running, or in space
	TakesCharge bool   `json:"takes_charge"`
	Hardpoint   string `json:"hardpoint"` // turret, launcher or ""
	Idle        bool   `json:"idle"`      // could be active and is not, so its effect is missing
	NoRolls     bool   `json:"no_rolls"`  // mutated, but the fit lacks the rolled values: it counts as nothing
}

// Violation is a rule of EVE's that the fit breaks. Only what belongs to its
// Type is set; the README of the engine lists them.
type Violation struct {
	Target struct {
		Type  string `json:"type"`  // ship, item or charge
		Index int    `json:"index"` // in Items
	} `json:"target"`
	Rule struct {
		Type      string  `json:"type"`
		Resource  string  `json:"resource"`
		Slot      string  `json:"slot"`
		Expected  any     `json:"expected"`
		Limit     string  `json:"limit"`
		Used      float64 `json:"used"`
		Available float64 `json:"available"`
		Allowed   float64 `json:"allowed"`
		TypeID    int32   `json:"type_id"`
		Level     int     `json:"level"`
		Required  int     `json:"required"`
	} `json:"rule"`
}

// Engine is safe for concurrent use; one calculation runs at a time.
type Engine struct {
	dir      string
	runtime  wazero.Runtime
	compiled wazero.CompiledModule

	turn    chan struct{} // held while using what is below
	current *instance     // nil without data, or after a crash
	build   int32
	version string // of the npm package the data is from
	catalog []Type
}

// Open starts the engine with the data kept in dir, if there is any.
func Open(ctx context.Context, dir string) (*Engine, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	half, err := filepath.Glob(filepath.Join(dir, tempPattern))
	if err != nil {
		return nil, err
	}
	for _, f := range half {
		if err := os.Remove(f); err != nil {
			return nil, err
		}
	}
	r := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().WithCompilationCache(cache).WithMemoryLimitPages(memoryPages).WithCloseOnContextDone(true))
	compiled, err := r.CompileModule(ctx, engineWasm)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("dogma: compile the engine: %w", err), r.Close(ctx))
	}
	e := &Engine{dir: dir, runtime: r, compiled: compiled, turn: make(chan struct{}, 1)}
	// Data that is missing or broken is downloaded again: see Update.
	if data, err := os.ReadFile(e.file(dataFile)); err == nil {
		if in, err := e.instance(ctx, data); err == nil {
			version, _ := os.ReadFile(e.file(versionFile))
			e.current, e.build, e.version, e.catalog = in, in.build, string(version), in.catalog
		}
	}
	return e, nil
}

func (e *Engine) file(name string) string { return filepath.Join(e.dir, name) }

// Close ends it. Nothing may use it any more.
func (e *Engine) Close() error { return e.runtime.Close(context.Background()) }

// Build is EVE's build number of the ship data, 0 without any.
func (e *Engine) Build() int32 {
	e.turn <- struct{}{}
	defer func() { <-e.turn }()
	return e.build
}

// Catalog is everything players can fit or load, without mutated items. Don't
// change it.
func (e *Engine) Catalog(ctx context.Context) ([]Type, error) {
	select {
	case e.turn <- struct{}{}:
		defer func() { <-e.turn }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if e.build == 0 {
		return nil, ErrNoData
	}
	return e.catalog, nil
}

// Check calculates a fit.
func (e *Engine) Check(ctx context.Context, r Request) (Result, error) {
	in, err := json.Marshal(r)
	if err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	select {
	case e.turn <- struct{}{}:
		defer func() { <-e.turn }()
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
	if e.build == 0 {
		return Result{}, ErrNoData
	}
	if e.current == nil {
		data, err := os.ReadFile(e.file(dataFile))
		if err != nil {
			return Result{}, err
		}
		if e.current, err = e.instance(ctx, data); err != nil {
			return Result{}, err
		}
	}
	out, err := e.current.check(ctx, in)
	if err != nil {
		// Whatever state it is in now, the next call gets a new one.
		_ = e.current.module.Close(context.WithoutCancel(ctx))
		e.current = nil
		return Result{}, err
	}
	return parse(out)
}

func parse(out []byte) (Result, error) {
	var answer struct {
		Result
		Error string `json:"error"`
	}
	if err := json.Unmarshal(out, &answer); err != nil {
		return Result{}, fmt.Errorf("dogma: read the answer: %w", err)
	}
	if answer.Error != "" {
		return Result{}, FitError(answer.Error)
	}
	return answer.Result, nil
}

// instance is the engine with ship data loaded, in memory of its own.
type instance struct {
	module  api.Module
	build   int32
	catalog []Type
}

func (e *Engine) instance(ctx context.Context, data []byte) (*instance, error) {
	ctx, cancel := context.WithTimeout(ctx, loadTime)
	defer cancel()
	m, err := e.runtime.InstantiateModule(ctx, e.compiled, wazero.NewModuleConfig().WithName(""))
	if err != nil {
		return nil, fmt.Errorf("dogma: start the engine: %w", err)
	}
	in := &instance{module: m}
	res, err := in.call(ctx, "load", data)
	if err == nil {
		if in.build = api.DecodeI32(res); in.build <= 0 {
			err = errors.New("dogma: this is not ship data")
		}
	}
	if err == nil {
		in.catalog, err = in.list(ctx)
	}
	if err != nil {
		return nil, errors.Join(err, m.Close(context.WithoutCancel(ctx)))
	}
	return in, nil
}

// call hands input to a function, which frees it.
func (in *instance) call(ctx context.Context, name string, input []byte) (uint64, error) {
	size := uint64(len(input))
	ptr, err := in.module.ExportedFunction("alloc").Call(ctx, size)
	if err != nil {
		return 0, fmt.Errorf("dogma: alloc: %w", err)
	}
	if !in.module.Memory().Write(uint32(ptr[0]), input) {
		return 0, errors.New("dogma: no room for the input")
	}
	res, err := in.module.ExportedFunction(name).Call(ctx, ptr[0], size)
	if err != nil {
		return 0, fmt.Errorf("dogma: %s: %w", name, err)
	}
	return res[0], nil
}

func (in *instance) check(ctx context.Context, input []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTime)
	defer cancel()
	res, err := in.call(ctx, "check", input)
	if err != nil {
		return nil, err
	}
	return in.output(ctx, res)
}

func (in *instance) list(ctx context.Context) (all []Type, err error) {
	res, err := in.module.ExportedFunction("list").Call(ctx)
	if err != nil {
		return nil, fmt.Errorf("dogma: list: %w", err)
	}
	out, err := in.output(ctx, res[0])
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(out, &all); err != nil {
		return nil, fmt.Errorf("dogma: read the list: %w", err)
	}
	return all, nil
}

// output copies what a function gave out, and frees it.
func (in *instance) output(ctx context.Context, res uint64) ([]byte, error) {
	ptr, size := res>>32, res&0xffffffff
	view, ok := in.module.Memory().Read(uint32(ptr), uint32(size))
	if !ok {
		return nil, errors.New("dogma: the answer is outside of the memory")
	}
	out := append([]byte(nil), view...)
	if _, err := in.module.ExportedFunction("free").Call(ctx, ptr, size); err != nil {
		return nil, fmt.Errorf("dogma: free: %w", err)
	}
	return out, nil
}
