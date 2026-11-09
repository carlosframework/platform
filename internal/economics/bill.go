package economics

import "time"

// Bill sources.
const (
	SourceManual       = "manual"
	SourceCostExplorer = "costexplorer"
)

// Bill bases: what a stored bill covers. Basis is additive on the wire: a
// bill written before it existed, or one whose basis nobody stated, reads
// as BasisUnstated and marshals with no basis key at all.
const (
	// BasisUnstated: nobody said what the bill covers. Every bill written
	// before Basis existed, and every pull on a console without a declared
	// cost scope.
	BasisUnstated = ""
	// BasisAccount: the whole AWS account, declared CARLOS-only (the
	// console's CONSOLE_COST_ACCOUNT_CARLOS_ONLY cost scope).
	BasisAccount = "account"
	// BasisWhole: the whole AWS account, stated to hold more than CARLOS.
	// Only manual entry writes it.
	BasisWhole = "whole"
)

// Bill is economics/bills/<month>.json — the real AWS bill for one month,
// whole-account by-service. The pull never filters to CARLOS resources;
// Basis records what the stored bill covers, so the dashboard can tell a
// CARLOS-only account's bill from one that also holds other resources.
type Bill struct {
	Schema   int                `json:"schema"` // 1
	Month    string             `json:"month"`  // "2006-01"
	TotalUSD float64            `json:"total_usd"`
	Services map[string]float64 `json:"services"`
	Source   string             `json:"source"` // SourceManual | SourceCostExplorer
	// PulledAt uses omitzero, not omitempty: encoding/json's omitempty never
	// treats a zero time.Time as empty (it isn't a nil/0/"" by the encoder's
	// own rule), so a manually-entered bill — which never sets this field —
	// would otherwise marshal a lying "0001-01-01T00:00:00Z" pulled_at key.
	PulledAt time.Time `json:"pulled_at,omitzero"`
	// Basis is BasisUnstated | BasisAccount | BasisWhole; omitempty keeps an
	// unstated bill byte-identical to one written before the field existed.
	Basis string `json:"basis,omitempty"`
}

// BillsPrefix lists stored bills.
const BillsPrefix = "economics/bills/"

// BillKey is the bucket key for a month's bill.
func BillKey(month string) string { return BillsPrefix + month + ".json" }
