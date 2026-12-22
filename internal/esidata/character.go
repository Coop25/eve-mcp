// Package esidata has the shapes of what ESI sends, as far as they are used.
// What is stored has the same shape.
package esidata

import "time"

// Profile is the public part of a character. The security status is missing
// for one that never did anything.
type Profile struct {
	Birthday       time.Time `json:"birthday"`
	SecurityStatus *float64  `json:"security_status,omitempty"`
	Title          string    `json:"corporation_title,omitempty"`
	FactionID      int64     `json:"faction_id,omitempty"`
}

// CorporationStay is one entry of the employment history.
type CorporationStay struct {
	RecordID      int64     `json:"record_id"`
	CorporationID int64     `json:"corporation_id"`
	StartDate     time.Time `json:"start_date"`
	Deleted       bool      `json:"is_deleted,omitempty"`
}

// Remaps is when attributes can be changed again.
type Remaps struct {
	Bonus    int        `json:"bonus_remaps,omitempty"`
	Last     *time.Time `json:"last_remap_date,omitempty"`
	NextFree *time.Time `json:"accrued_remap_cooldown_date,omitempty"`
}

// Clones are the home station and the jump clones, without the active one.
type Clones struct {
	Home *struct {
		LocationID int64 `json:"location_id"`
	} `json:"home_location,omitempty"`
	LastJump          *time.Time `json:"last_clone_jump_date,omitempty"`
	LastStationChange *time.Time `json:"last_station_change_date,omitempty"`
	JumpClones        []struct {
		ID         int64   `json:"jump_clone_id"`
		LocationID int64   `json:"location_id"`
		Name       string  `json:"name,omitempty"`
		Implants   []int32 `json:"implants"`
	} `json:"jump_clones"`
}

// Fatigue is from jump drives and bridges. The dates are missing for a
// character that never jumped.
type Fatigue struct {
	Expires    *time.Time `json:"jump_fatigue_expire_date,omitempty"`
	LastJump   *time.Time `json:"last_jump_date,omitempty"`
	LastUpdate *time.Time `json:"last_update_date,omitempty"`
}

// Fitting is a saved ship fit.
type Fitting struct {
	ID          int64         `json:"fitting_id"`
	Name        string        `json:"name"`
	Description string        `json:"description"`
	ShipTypeID  int32         `json:"ship_type_id"`
	Items       []FittingItem `json:"items"`
}

// FittingItem is a module, or drones and the like. Flag is its slot, such as
// "HiSlot0".
type FittingItem struct {
	Flag     string `json:"flag"`
	Quantity int64  `json:"quantity"`
	TypeID   int32  `json:"type_id"`
}

// LoyaltyPoints are those with one corporation.
type LoyaltyPoints struct {
	CorporationID int64 `json:"corporation_id"`
	Points        int64 `json:"loyalty_points"`
}

// Standing is how an agent, npc_corp or faction sees the character.
type Standing struct {
	FromID   int64   `json:"from_id"`
	FromType string  `json:"from_type"`
	Standing float64 `json:"standing"`
}

// Medal is one that was given to the character.
type Medal struct {
	ID            int64     `json:"medal_id"`
	Title         string    `json:"title"`
	Description   string    `json:"description"`
	Reason        string    `json:"reason"`
	CorporationID int64     `json:"corporation_id"`
	Date          time.Time `json:"date"`
	Status        string    `json:"status"`
}

// Title is one in the corporation. Its name can have colour tags.
type Title struct {
	Name string `json:"name,omitempty"`
}

// ResearchAgent gives points every day since Started.
type ResearchAgent struct {
	AgentID      int64     `json:"agent_id"`
	SkillTypeID  int32     `json:"skill_type_id"`
	PointsPerDay float64   `json:"points_per_day"`
	Remainder    float64   `json:"remainder_points"`
	Started      time.Time `json:"started_at"`
}

// FactionWarfare is the character's part in it. Without a faction it is not
// enlisted now.
type FactionWarfare struct {
	FactionID     int64      `json:"faction_id,omitempty"`
	EnlistedOn    *time.Time `json:"enlisted_on,omitempty"`
	CurrentRank   int        `json:"current_rank,omitempty"`
	HighestRank   int        `json:"highest_rank,omitempty"`
	Kills         FWCount    `json:"kills"`
	VictoryPoints FWCount    `json:"victory_points"`
}

// FWCount counts something in faction warfare.
type FWCount struct {
	Yesterday int64 `json:"yesterday"`
	LastWeek  int64 `json:"last_week"`
	Total     int64 `json:"total"`
}

// FreelanceJob is one the character takes part in.
type FreelanceJob struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	State    string `json:"state"`
	Progress struct {
		Current int64 `json:"current"`
		Desired int64 `json:"desired"`
	} `json:"progress"`
	Reward *struct {
		Initial   float64 `json:"initial"`
		Remaining float64 `json:"remaining"`
	} `json:"reward,omitempty"`
	// Part is asked for separately, and nil when EVE did not say.
	Part *FreelancePart `json:"part,omitempty"`
}

// FreelancePart is what the character did for a job.
type FreelancePart struct {
	Contributed int64  `json:"contributed"`
	State       string `json:"state"`
}

// KillRef is where to find a killmail.
type KillRef struct {
	ID   int64  `json:"killmail_id"`
	Hash string `json:"killmail_hash"`
}

// Killmail is one loss of a ship or structure.
type Killmail struct {
	ID        int64          `json:"killmail_id"`
	Time      time.Time      `json:"killmail_time"`
	SystemID  int64          `json:"solar_system_id"`
	WarID     int64          `json:"war_id,omitempty"`
	Victim    KillVictim     `json:"victim"`
	Attackers []KillAttacker `json:"attackers"`
}

// KillVictim is who lost it. Structures have no character.
type KillVictim struct {
	CharacterID   int64      `json:"character_id,omitempty"`
	CorporationID int64      `json:"corporation_id,omitempty"`
	AllianceID    int64      `json:"alliance_id,omitempty"`
	FactionID     int64      `json:"faction_id,omitempty"`
	DamageTaken   int64      `json:"damage_taken"`
	ShipTypeID    int32      `json:"ship_type_id"`
	Items         []KillItem `json:"items,omitempty"`
}

// KillItem was in the ship. Singleton 2 is a blueprint copy.
type KillItem struct {
	TypeID    int32      `json:"item_type_id"`
	Flag      int        `json:"flag"`
	Singleton int        `json:"singleton"`
	Destroyed int64      `json:"quantity_destroyed,omitempty"`
	Dropped   int64      `json:"quantity_dropped,omitempty"`
	Items     []KillItem `json:"items,omitempty"`
}

// KillAttacker is one of those who shot. NPCs have no character.
type KillAttacker struct {
	CharacterID   int64 `json:"character_id,omitempty"`
	CorporationID int64 `json:"corporation_id,omitempty"`
	AllianceID    int64 `json:"alliance_id,omitempty"`
	FactionID     int64 `json:"faction_id,omitempty"`
	DamageDone    int64 `json:"damage_done"`
	FinalBlow     bool  `json:"final_blow"`
	ShipTypeID    int32 `json:"ship_type_id,omitempty"`
	WeaponTypeID  int32 `json:"weapon_type_id,omitempty"`
}

// Skin is a SKINR design the character owns. Name and ship are asked for
// separately, and empty until EVE said.
type Skin struct {
	ID          string `json:"skinr_id"`
	Activated   bool   `json:"activated"`
	Unactivated int64  `json:"unactivated"`
	Name        string `json:"name,omitempty"`
	ShipTypeID  int32  `json:"ship_type_id,omitempty"`
}

// SkinListing is a design the character sells on the Paragon Hub.
type SkinListing struct {
	ID       string    `json:"id"`
	SkinID   string    `json:"skinr_id"`
	State    string    `json:"state"`
	Quantity int64     `json:"quantity"`
	Created  time.Time `json:"created"`
	Expires  time.Time `json:"expires"`
	Price    struct {
		ISK  float64 `json:"isk,omitempty"`
		PLEX int64   `json:"plex,omitempty"`
	} `json:"price"`
	Name       string `json:"name,omitempty"`
	ShipTypeID int32  `json:"ship_type_id,omitempty"`
}

// SkinDesign is what a SKINR ID stands for.
type SkinDesign struct {
	Name       string `json:"name"`
	ShipTypeID int32  `json:"ship_type_id"`
}

// CampaignObjective is one of a military campaign the character took part in.
// EVE gives neither campaigns nor objectives a name here.
type CampaignObjective struct {
	ID           string    `json:"id"`
	CampaignID   string    `json:"campaign_id"`
	Contributed  int64     `json:"contributed"`
	Committed    bool      `json:"is_committed"`
	LastModified time.Time `json:"last_modified"`
	// Status is asked for separately, for the newest only.
	Status *CampaignStatus `json:"status,omitempty"`
}

// CampaignStatus is how far an objective is.
type CampaignStatus struct {
	State    string     `json:"state"`
	Progress int64      `json:"progress"`
	Finished *time.Time `json:"finished,omitempty"`
}

// MercenaryDen is one of the character's.
type MercenaryDen struct {
	ID        int64  `json:"id"`
	State     string `json:"state"`
	Evolution struct {
		Anarchy     DenLevel `json:"anarchy"`
		Development DenLevel `json:"development"`
	} `json:"evolution"`
	Infomorphs struct {
		Amount int64 `json:"amount"`
	} `json:"infomorphs"`
	Reinforced *struct {
		End time.Time `json:"end"`
	} `json:"reinforcement_timer,omitempty"`
	Skyhook struct {
		CorporationID int64 `json:"corporation_id"`
	} `json:"skyhook"`
	PlanetID int64  `json:"planet_id,omitempty"` // from the list of dens
	Planet   string `json:"planet,omitempty"`    // asked for separately
}

// DenLevel is such as "Level2" and the points towards the next.
type DenLevel struct {
	Amount int64  `json:"amount"`
	Level  string `json:"level"`
}

// MercenaryOperation is one of a den.
type MercenaryOperation struct {
	ID      string    `json:"id"`
	DenID   int64     `json:"mercenary_den_id"`
	State   string    `json:"state"`
	Expires time.Time `json:"expires"`
}

// AccessList is one the character manages.
type AccessList struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Membership  struct {
		Everyone   bool `json:"allow_everyone"`
		Characters []struct {
			ID     int64  `json:"character_id"`
			Access string `json:"access"`
		} `json:"characters"`
		Corporations []struct {
			ID     int64  `json:"corporation_id"`
			Access string `json:"access"`
		} `json:"corporations"`
		Alliances []struct {
			ID     int64  `json:"alliance_id"`
			Access string `json:"access"`
		} `json:"alliances"`
	} `json:"membership"`
}

// Location is where a character is. It is never stored.
type Location struct {
	SystemID    int64 `json:"solar_system_id"`
	StationID   int64 `json:"station_id"`
	StructureID int64 `json:"structure_id"`
}

// Ship is what a character flies. It is never stored.
type Ship struct {
	Name   string `json:"ship_name"`
	TypeID int32  `json:"ship_type_id"`
}

// Online is whether a character is in the game. It is never stored.
type Online struct {
	Online     bool       `json:"online"`
	LastLogin  *time.Time `json:"last_login"`
	LastLogout *time.Time `json:"last_logout"`
}

// FleetPlace is a character's own place in a fleet. It is never stored.
type FleetPlace struct {
	FleetID int64  `json:"fleet_id"`
	BossID  int64  `json:"fleet_boss_id"`
	Role    string `json:"role"`
}

// FleetMember is one of a fleet. It is never stored.
type FleetMember struct {
	CharacterID int64     `json:"character_id"`
	JoinTime    time.Time `json:"join_time"`
	Role        string    `json:"role"`
	ShipTypeID  int32     `json:"ship_type_id"`
	SystemID    int64     `json:"solar_system_id"`
	StationID   int64     `json:"station_id"`
	WingID      int64     `json:"wing_id"`
	SquadID     int64     `json:"squad_id"`
	Warps       bool      `json:"takes_fleet_warp"`
}

// FleetWing is a wing and its squads.
type FleetWing struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Squads []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"squads"`
}
