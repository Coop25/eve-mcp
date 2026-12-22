// Package esidata is what EVE sends and this server keeps, as stored in
// documents and records. It is shared by those who write and those who read.
package esidata

import "time"

// Assets is the document "assets".
type Assets struct {
	Items []Asset `json:"items"`
	// Names are what the player called ships and containers, by item ID.
	Names map[int64]string `json:"names,omitempty"`
}

// Asset is a stack or a single item. LocationID is that of another Asset, or
// of a station, structure or solar system.
type Asset struct {
	ItemID       int64  `json:"item_id"`
	TypeID       int32  `json:"type_id"`
	Quantity     int64  `json:"quantity"`
	LocationID   int64  `json:"location_id"`
	LocationType string `json:"location_type"`
	LocationFlag string `json:"location_flag"`
	Singleton    bool   `json:"is_singleton,omitempty"`
	// BlueprintCopy is nil for what is not a blueprint, or not known to be.
	BlueprintCopy *bool `json:"is_blueprint_copy,omitempty"`
}

// JournalEntry is a record of the kind "wallet_journal".
type JournalEntry struct {
	ID            int64     `json:"id"`
	Date          time.Time `json:"date"`
	RefType       string    `json:"ref_type"`
	Amount        float64   `json:"amount,omitempty"`
	Balance       *float64  `json:"balance,omitempty"`
	Description   string    `json:"description,omitempty"`
	Reason        string    `json:"reason,omitempty"`
	FirstPartyID  int64     `json:"first_party_id,omitempty"`
	SecondPartyID int64     `json:"second_party_id,omitempty"`
	ContextID     int64     `json:"context_id,omitempty"`
	ContextIDType string    `json:"context_id_type,omitempty"`
	Tax           float64   `json:"tax,omitempty"`
	TaxReceiverID int64     `json:"tax_receiver_id,omitempty"`
}

// Transaction is a record of the kind "wallet_transaction".
type Transaction struct {
	ID           int64     `json:"transaction_id"`
	Date         time.Time `json:"date"`
	TypeID       int32     `json:"type_id"`
	Quantity     int64     `json:"quantity"`
	UnitPrice    float64   `json:"unit_price"`
	IsBuy        bool      `json:"is_buy"`
	IsPersonal   bool      `json:"is_personal"` // false: with the corporation's money
	ClientID     int64     `json:"client_id"`
	LocationID   int64     `json:"location_id"`
	JournalRefID int64     `json:"journal_ref_id"`
}

// Order is a market order: of the document "orders", or a record of the kind
// "order_history", which has a State.
type Order struct {
	ID            int64     `json:"order_id"`
	TypeID        int32     `json:"type_id"`
	IsBuy         bool      `json:"is_buy_order,omitempty"`
	IsCorporation bool      `json:"is_corporation,omitempty"`
	Price         float64   `json:"price"`
	Escrow        float64   `json:"escrow,omitempty"`
	VolumeRemain  int64     `json:"volume_remain"`
	VolumeTotal   int64     `json:"volume_total"`
	MinVolume     int64     `json:"min_volume,omitempty"`
	Issued        time.Time `json:"issued"`
	Duration      int       `json:"duration"` // days
	LocationID    int64     `json:"location_id"`
	RegionID      int64     `json:"region_id"`
	Range         string    `json:"range"`
	State         string    `json:"state,omitempty"`
}

// Contract is a record of the kind "contract". The document "contracts" is the
// IDs of those EVE listed the last time, a []int64.
type Contract struct {
	ID                  int64      `json:"contract_id"`
	Type                string     `json:"type"`
	Status              string     `json:"status"`
	Availability        string     `json:"availability"`
	Title               string     `json:"title,omitempty"`
	IssuerID            int64      `json:"issuer_id"`
	IssuerCorporationID int64      `json:"issuer_corporation_id"`
	ForCorporation      bool       `json:"for_corporation,omitempty"`
	AssigneeID          int64      `json:"assignee_id,omitempty"`
	AcceptorID          int64      `json:"acceptor_id,omitempty"`
	Price               float64    `json:"price,omitempty"`
	Reward              float64    `json:"reward,omitempty"`
	Collateral          float64    `json:"collateral,omitempty"`
	Buyout              float64    `json:"buyout,omitempty"`
	Volume              float64    `json:"volume,omitempty"`
	StartLocationID     int64      `json:"start_location_id,omitempty"`
	EndLocationID       int64      `json:"end_location_id,omitempty"`
	DaysToComplete      int        `json:"days_to_complete,omitempty"`
	Issued              time.Time  `json:"date_issued"`
	Expires             time.Time  `json:"date_expired"`
	Accepted            *time.Time `json:"date_accepted,omitempty"`
	Completed           *time.Time `json:"date_completed,omitempty"`
}

// ContractItems is a record of the kind "contract_items", with the contract's
// ID and the time it was fetched.
type ContractItems struct {
	Items []ContractItem `json:"items"`
	// Unavailable means that EVE did not show them.
	Unavailable bool `json:"unavailable,omitempty"`
}

// ContractItem is one stack of a contract.
type ContractItem struct {
	TypeID   int32 `json:"type_id"`
	Quantity int64 `json:"quantity"`
	// RawQuantity is -2 for a blueprint copy.
	RawQuantity int64 `json:"raw_quantity,omitempty"`
	// Included is false for what the issuer wants in return.
	Included bool `json:"is_included"`
}

// NetWorth is what a character owns, in ISK. As a record of the kind
// "net_worth" its ID is the day: days since 1970, UTC.
type NetWorth struct {
	Total      float64 `json:"total"`
	Wallet     float64 `json:"wallet"`
	Assets     float64 `json:"assets"`
	SellOrders float64 `json:"sell_orders"`
	BuyEscrow  float64 `json:"buy_escrow"`
	Contracts  float64 `json:"contracts"`
	// BlueprintCopies are counted as worth nothing.
	BlueprintCopies int `json:"blueprint_copies,omitempty"`
	// UnknownContracts are open contracts whose items are not known (yet).
	UnknownContracts int `json:"unknown_contracts,omitempty"`
}
