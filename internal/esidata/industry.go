package esidata

import "time"

// IndustryJob is an industry job that a character started.
type IndustryJob struct {
	ID              int64      `json:"job_id"`
	ActivityID      int        `json:"activity_id"`
	BlueprintID     int64      `json:"blueprint_id"`
	BlueprintTypeID int32      `json:"blueprint_type_id"`
	ProductTypeID   int32      `json:"product_type_id,omitempty"`
	FacilityID      int64      `json:"facility_id"`
	Runs            int64      `json:"runs"`
	LicensedRuns    int64      `json:"licensed_runs,omitempty"`
	SuccessfulRuns  *int64     `json:"successful_runs,omitempty"`
	Probability     float64    `json:"probability,omitempty"`
	Cost            float64    `json:"cost,omitempty"`
	Status          string     `json:"status"` // active, paused, ready, delivered, cancelled, reverted
	StartDate       time.Time  `json:"start_date"`
	EndDate         time.Time  `json:"end_date"`
	PauseDate       *time.Time `json:"pause_date,omitempty"`
	CompletedDate   *time.Time `json:"completed_date,omitempty"`
}

// Blueprint is one that a character owns. Quantity is -1 for an original, -2
// for a copy, and else the size of a stack of unused originals. Runs is -1 for
// originals.
type Blueprint struct {
	ItemID             int64  `json:"item_id"`
	TypeID             int32  `json:"type_id"`
	LocationID         int64  `json:"location_id"`
	LocationFlag       string `json:"location_flag"`
	Quantity           int64  `json:"quantity"`
	MaterialEfficiency int    `json:"material_efficiency"`
	TimeEfficiency     int    `json:"time_efficiency"`
	Runs               int64  `json:"runs"`
}

// Colony is a character's colony on a planet. LastUpdate is when somebody last
// looked at it in the game: Layout shows it as it was then.
type Colony struct {
	PlanetID     int64     `json:"planet_id"`
	PlanetType   string    `json:"planet_type"`
	SystemID     int64     `json:"solar_system_id"`
	UpgradeLevel int       `json:"upgrade_level"`
	LastUpdate   time.Time `json:"last_update"`
	// Layout comes from a request of its own; nil when that failed.
	Layout *ColonyLayout `json:"layout,omitempty"`
}

// ColonyLayout is what stands on a planet.
type ColonyLayout struct {
	Pins []ColonyPin `json:"pins"`
}

// ColonyPin is one building of a colony.
type ColonyPin struct {
	ID             int64          `json:"pin_id"`
	TypeID         int32          `json:"type_id"`
	SchematicID    int32          `json:"schematic_id,omitempty"`
	ExpiryTime     *time.Time     `json:"expiry_time,omitempty"`
	InstallTime    *time.Time     `json:"install_time,omitempty"`
	LastCycleStart *time.Time     `json:"last_cycle_start,omitempty"`
	Contents       []ColonyStored `json:"contents,omitempty"`
	Extractor      *struct {
		ProductTypeID int32 `json:"product_type_id,omitempty"`
		CycleTime     int64 `json:"cycle_time,omitempty"`
		QtyPerCycle   int64 `json:"qty_per_cycle,omitempty"`
	} `json:"extractor_details,omitempty"`
	Factory *struct {
		SchematicID int32 `json:"schematic_id"`
	} `json:"factory_details,omitempty"`
}

// ColonyStored is an amount of one item in a building.
type ColonyStored struct {
	TypeID int32 `json:"type_id"`
	Amount int64 `json:"amount"`
}

// Mined is what a character mined of one ore in one system on one day.
type Mined struct {
	Date     string `json:"date"` // 2006-01-02
	SystemID int64  `json:"solar_system_id"`
	TypeID   int32  `json:"type_id"`
	Quantity int64  `json:"quantity"`
}
