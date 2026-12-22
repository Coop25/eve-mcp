// Package esidata has the types of what ESI sends, as far as it is used.
package esidata

import "time"

// CorpInfo is what everybody can see of a corporation.
type CorpInfo struct {
	Name          string     `json:"name"`
	Ticker        string     `json:"ticker"`
	AllianceID    int64      `json:"alliance_id,omitempty"`
	CEOID         int64      `json:"ceo_id,omitempty"`
	HomeStationID int64      `json:"home_station_id"`
	MemberCount   int64      `json:"member_count"`
	Founded       *time.Time `json:"date_founded,omitempty"`
	WarEligible   bool       `json:"war_eligible"`
	TaxRates      struct {
		ISK           float64 `json:"isk"` // percent
		LoyaltyPoints float64 `json:"loyalty_point"`
	} `json:"tax_rates"`
}

// CorpDivisions are the names of hangars and wallets that have one.
type CorpDivisions struct {
	Hangar []CorpDivision `json:"hangar"`
	Wallet []CorpDivision `json:"wallet"`
}

// CorpDivision is one of seven.
type CorpDivision struct {
	Division int    `json:"division"`
	Name     string `json:"name"`
}

// CorpWallet is the balance of one division.
type CorpWallet struct {
	Division int     `json:"division"`
	Balance  float64 `json:"balance"`
}

// CorpJournalEntry is one change of a wallet's balance.
type CorpJournalEntry struct {
	ID            int64     `json:"id"`
	Date          time.Time `json:"date"`
	Type          string    `json:"ref_type"`
	Amount        float64   `json:"amount,omitempty"`
	Balance       float64   `json:"balance,omitempty"`
	Description   string    `json:"description"`
	Reason        string    `json:"reason,omitempty"`
	FirstPartyID  int64     `json:"first_party_id,omitempty"`
	SecondPartyID int64     `json:"second_party_id,omitempty"`
}

// CorpTransaction is a trade on the market.
type CorpTransaction struct {
	ID         int64     `json:"transaction_id"`
	Date       time.Time `json:"date"`
	TypeID     int32     `json:"type_id"`
	Quantity   int64     `json:"quantity"`
	UnitPrice  float64   `json:"unit_price"`
	IsBuy      bool      `json:"is_buy"`
	ClientID   int64     `json:"client_id"`
	LocationID int64     `json:"location_id"`
}

// CorpAsset is one stack or assembled item.
type CorpAsset struct {
	ItemID       int64  `json:"item_id"`
	TypeID       int32  `json:"type_id"`
	LocationID   int64  `json:"location_id"`
	LocationFlag string `json:"location_flag"`
	Quantity     int64  `json:"quantity"`
	Singleton    bool   `json:"is_singleton"`
	Copy         bool   `json:"is_blueprint_copy,omitempty"`
}

// CorpAssets are all assets, and the names people gave ships and containers.
type CorpAssets struct {
	Items []CorpAsset      `json:"items"`
	Names map[int64]string `json:"names"`
}

// CorpItemName is the name of a ship or container.
type CorpItemName struct {
	ItemID int64  `json:"item_id"`
	Name   string `json:"name"`
}

// CorpOrder is a market order. State is only there when it is over.
type CorpOrder struct {
	ID           int64     `json:"order_id"`
	TypeID       int32     `json:"type_id"`
	LocationID   int64     `json:"location_id"`
	IsBuy        bool      `json:"is_buy_order,omitempty"`
	Price        float64   `json:"price"`
	Escrow       float64   `json:"escrow,omitempty"`
	VolumeRemain int64     `json:"volume_remain"`
	VolumeTotal  int64     `json:"volume_total"`
	Issued       time.Time `json:"issued"`
	Duration     int       `json:"duration"` // days
	IssuedBy     int64     `json:"issued_by,omitempty"`
	Division     int       `json:"wallet_division"`
	State        string    `json:"state,omitempty"`
}

// CorpContract is a contract the corporation takes part in.
type CorpContract struct {
	ID              int64      `json:"contract_id"`
	Type            string     `json:"type"`
	Status          string     `json:"status"`
	Title           string     `json:"title,omitempty"`
	IssuerID        int64      `json:"issuer_id"`
	IssuerCorpID    int64      `json:"issuer_corporation_id"`
	ForCorporation  bool       `json:"for_corporation"`
	AssigneeID      int64      `json:"assignee_id"`
	AcceptorID      int64      `json:"acceptor_id"`
	StartLocationID int64      `json:"start_location_id,omitempty"`
	EndLocationID   int64      `json:"end_location_id,omitempty"`
	Price           float64    `json:"price,omitempty"`
	Reward          float64    `json:"reward,omitempty"`
	Collateral      float64    `json:"collateral,omitempty"`
	Volume          float64    `json:"volume,omitempty"`
	Issued          time.Time  `json:"date_issued"`
	Expires         time.Time  `json:"date_expired"`
	Accepted        *time.Time `json:"date_accepted,omitempty"`
	Completed       *time.Time `json:"date_completed,omitempty"`
}

// CorpContractItem is one line of a contract; not Included is asked for.
type CorpContractItem struct {
	TypeID   int32 `json:"type_id"`
	Quantity int64 `json:"quantity"`
	Included bool  `json:"is_included"`
}

// CorpJob is an industry job.
type CorpJob struct {
	ID              int64      `json:"job_id"`
	Activity        int        `json:"activity_id"`
	BlueprintTypeID int32      `json:"blueprint_type_id"`
	ProductTypeID   int32      `json:"product_type_id,omitempty"`
	FacilityID      int64      `json:"facility_id"`
	InstallerID     int64      `json:"installer_id"`
	Runs            int64      `json:"runs"`
	Cost            float64    `json:"cost,omitempty"`
	Status          string     `json:"status"`
	Start           time.Time  `json:"start_date"`
	End             time.Time  `json:"end_date"`
	Completed       *time.Time `json:"completed_date,omitempty"`
}

// CorpBlueprint is a blueprint. Quantity -2 is a copy; Runs is -1 for an
// original.
type CorpBlueprint struct {
	ItemID   int64 `json:"item_id"`
	TypeID   int32 `json:"type_id"`
	Quantity int64 `json:"quantity"`
	ME       int   `json:"material_efficiency"`
	TE       int   `json:"time_efficiency"`
	Runs     int64 `json:"runs"`
}

// CorpStructure is an Upwell structure.
type CorpStructure struct {
	ID            int64                  `json:"structure_id"`
	Name          string                 `json:"name,omitempty"`
	TypeID        int32                  `json:"type_id"`
	SystemID      int64                  `json:"system_id"`
	State         string                 `json:"state"`
	StateEnds     *time.Time             `json:"state_timer_end,omitempty"`
	FuelExpires   *time.Time             `json:"fuel_expires,omitempty"`
	Unanchors     *time.Time             `json:"unanchors_at,omitempty"`
	ReinforceHour *int                   `json:"reinforce_hour,omitempty"`
	Services      []CorpStructureService `json:"services,omitempty"`
}

// CorpStructureService is a service module's.
type CorpStructureService struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// CorpStarbase is a control tower. Moon and Fuels are from other routes; Fuels
// is nil when EVE did not tell.
type CorpStarbase struct {
	ID              int64          `json:"starbase_id"`
	TypeID          int32          `json:"type_id"`
	SystemID        int64          `json:"system_id"`
	MoonID          int64          `json:"moon_id,omitempty"`
	State           string         `json:"state,omitempty"`
	ReinforcedUntil *time.Time     `json:"reinforced_until,omitempty"`
	Unanchors       *time.Time     `json:"unanchor_at,omitempty"`
	Moon            string         `json:"moon,omitempty"`
	Fuels           []CorpQuantity `json:"fuels,omitempty"`
}

// CorpQuantity is an amount of an item.
type CorpQuantity struct {
	TypeID   int32 `json:"type_id"`
	Quantity int64 `json:"quantity"`
}

// CorpCustomsOffice is one over a planet. Tax rates are 0 to 1, nil for no
// access.
type CorpCustomsOffice struct {
	ID             int64    `json:"office_id"`
	SystemID       int64    `json:"system_id"`
	CorporationTax *float64 `json:"corporation_tax_rate,omitempty"`
	AllianceTax    *float64 `json:"alliance_tax_rate,omitempty"`
	NeutralTax     *float64 `json:"neutral_standing_tax_rate,omitempty"`
	ReinforceStart int      `json:"reinforce_exit_start"` // hour of the day
	ReinforceEnd   int      `json:"reinforce_exit_end"`
}

// CorpFacility is a place for industry.
type CorpFacility struct {
	ID       int64 `json:"facility_id"`
	TypeID   int32 `json:"type_id"`
	SystemID int64 `json:"system_id"`
}

// CorpSkyhook is an orbital skyhook. Planet is from another route.
type CorpSkyhook struct {
	ID         int64  `json:"id"`
	PlanetID   int64  `json:"planet_id"`
	Planet     string `json:"planet,omitempty"`
	Active     bool   `json:"is_active"`
	State      string `json:"state"`
	Reinforced *struct {
		End time.Time `json:"end"`
	} `json:"reinforcement_timer,omitempty"`
	Theft    *CorpWindow `json:"theft_vulnerability,omitempty"`
	Reagents []struct {
		TypeID    int32 `json:"type_id"`
		Secured   int64 `json:"secured_stock"`
		Unsecured int64 `json:"unsecured_stock"`
	} `json:"reagents,omitempty"`
}

// CorpWindow is a time with an end.
type CorpWindow struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// CorpSovHub is a sovereignty hub.
type CorpSovHub struct {
	ID         int64 `json:"id"`
	SystemID   int64 `json:"solar_system_id"`
	ReagentBay struct {
		Updated  time.Time `json:"last_updated"`
		Reagents []struct {
			TypeID  int32 `json:"type_id"`
			Amount  int64 `json:"amount"`
			PerHour int64 `json:"burning_per_hour"`
		} `json:"reagents"`
	} `json:"reagent_bay"`
	Vulnerable *CorpWindow `json:"vulnerability_window,omitempty"`
}

// CorpExtraction is a moon chunk on its way. Moon is from another route.
type CorpExtraction struct {
	StructureID int64     `json:"structure_id"`
	MoonID      int64     `json:"moon_id"`
	Moon        string    `json:"moon,omitempty"`
	Started     time.Time `json:"extraction_start_time"`
	Arrives     time.Time `json:"chunk_arrival_time"`
	Decays      time.Time `json:"natural_decay_time"`
}

// CorpObserver is a structure that notes who mines near it.
type CorpObserver struct {
	ID      int64  `json:"observer_id"`
	Updated string `json:"last_updated"` // a day
}

// CorpMined is what somebody mined of one ore on one day. ObserverID is added.
type CorpMined struct {
	ObserverID    int64  `json:"observer_id"`
	CharacterID   int64  `json:"character_id"`
	CorporationID int64  `json:"recorded_corporation_id"`
	Day           string `json:"last_updated"`
	TypeID        int32  `json:"type_id"`
	Quantity      int64  `json:"quantity"`
}

// CorpMember is when a member was last there. Where and in what ship ESI
// tells too, but that is nobody's business here.
type CorpMember struct {
	CharacterID int64      `json:"character_id"`
	Logon       *time.Time `json:"logon_date,omitempty"`
	Logoff      *time.Time `json:"logoff_date,omitempty"`
	Joined      *time.Time `json:"start_date,omitempty"`
}

// CorpMemberTitles are the IDs of a member's titles.
type CorpMemberTitles struct {
	CharacterID int64   `json:"character_id"`
	Titles      []int64 `json:"titles"`
}

// CorpTitle is a title members can have.
type CorpTitle struct {
	ID   int64  `json:"title_id"`
	Name string `json:"name"`
}

// CorpMemberRoles are a member's roles.
type CorpMemberRoles struct {
	CharacterID int64    `json:"character_id"`
	Roles       []string `json:"roles,omitempty"`
}

// CorpStanding is what an NPC thinks of the corporation.
type CorpStanding struct {
	FromID   int64   `json:"from_id"`
	FromType string  `json:"from_type"`
	Standing float64 `json:"standing"`
}

// CorpContact is what the corporation thinks of somebody.
type CorpContact struct {
	ID       int64   `json:"contact_id"`
	Type     string  `json:"contact_type"`
	Standing float64 `json:"standing"`
}

// CorpKillRef is where a killmail is.
type CorpKillRef struct {
	ID   int64  `json:"killmail_id"`
	Hash string `json:"killmail_hash"`
}

// CorpKill is a killmail. Of the attackers only the corporation's own and the
// one with the final blow are kept; AttackerCount is of all.
type CorpKill struct {
	ID       int64     `json:"killmail_id"`
	Time     time.Time `json:"killmail_time"`
	SystemID int64     `json:"solar_system_id"`
	Victim   struct {
		CharacterID   int64          `json:"character_id,omitempty"`
		CorporationID int64          `json:"corporation_id,omitempty"`
		AllianceID    int64          `json:"alliance_id,omitempty"`
		ShipTypeID    int32          `json:"ship_type_id"`
		Items         []CorpKillItem `json:"items,omitempty"`
	} `json:"victim"`
	Attackers     []CorpAttacker `json:"attackers"`
	AttackerCount int            `json:"attacker_count"`
}

// CorpKillItem was in the ship. Singleton 2 is a blueprint copy.
type CorpKillItem struct {
	TypeID    int32          `json:"item_type_id"`
	Destroyed int64          `json:"quantity_destroyed,omitempty"`
	Dropped   int64          `json:"quantity_dropped,omitempty"`
	Singleton int            `json:"singleton,omitempty"`
	Items     []CorpKillItem `json:"items,omitempty"`
}

// CorpAttacker is one of those who shot.
type CorpAttacker struct {
	CharacterID   int64 `json:"character_id,omitempty"`
	CorporationID int64 `json:"corporation_id,omitempty"`
	ShipTypeID    int32 `json:"ship_type_id,omitempty"`
	FinalBlow     bool  `json:"final_blow"`
}

// CorpMedal is a medal the corporation made.
type CorpMedal struct {
	ID          int64     `json:"medal_id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Created     time.Time `json:"created_at"`
}

// CorpMedalIssued is a medal somebody got.
type CorpMedalIssued struct {
	MedalID     int64     `json:"medal_id"`
	CharacterID int64     `json:"character_id"`
	Reason      string    `json:"reason"`
	Issued      time.Time `json:"issued_at"`
}

// CorpContainerLog is something done to an audit log container.
type CorpContainerLog struct {
	Time            time.Time `json:"logged_at"`
	Action          string    `json:"action"`
	CharacterID     int64     `json:"character_id"`
	ContainerID     int64     `json:"container_id"`
	ContainerTypeID int32     `json:"container_type_id"`
	LocationID      int64     `json:"location_id"`
	LocationFlag    string    `json:"location_flag"`
	TypeID          int32     `json:"type_id,omitempty"`
	Quantity        int64     `json:"quantity,omitempty"`
}

// CorpWarfare is faction warfare. FactionID is 0 when not enlisted.
type CorpWarfare struct {
	FactionID     int64           `json:"faction_id,omitempty"`
	Enlisted      *time.Time      `json:"enlisted_on,omitempty"`
	Pilots        int64           `json:"pilots,omitempty"`
	Kills         CorpWarfareStat `json:"kills"`
	VictoryPoints CorpWarfareStat `json:"victory_points"`
}

// CorpWarfareStat is a number at three times.
type CorpWarfareStat struct {
	Yesterday int64 `json:"yesterday"`
	LastWeek  int64 `json:"last_week"`
	Total     int64 `json:"total"`
}

// CorpProject is a corporation project or a freelance job.
type CorpProject struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	State    string    `json:"state"`
	Modified time.Time `json:"last_modified"`
	Progress struct {
		Current int64 `json:"current"`
		Desired int64 `json:"desired"`
	} `json:"progress"`
	Reward *struct {
		Initial   float64 `json:"initial"`
		Remaining float64 `json:"remaining"`
	} `json:"reward,omitempty"`
}

// CorpShareholder owns shares.
type CorpShareholder struct {
	ID     int64  `json:"shareholder_id"`
	Type   string `json:"shareholder_type"`
	Shares int64  `json:"share_count"`
}
