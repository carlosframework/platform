package release

import (
	"encoding/json"
	"errors"
)

// The console writer and the host-claim classifier share this wire shape,
// so a new field cannot silently bypass the classifier's strict decoding.
const ManagedFleetsConfigKey = "system/managed-fleets.json"

type ManagedFleetsConfig struct {
	Enabled      bool `json:"enabled"`
	Ceiling      int  `json:"ceiling"`
	AccountLimit int  `json:"account_limit"`
	// Stable account sqids. Omitted admits all accounts, [] admits none.
	AllowAccounts ManagedFleetAccounts          `json:"allow_accounts,omitzero"`
	Regions       map[string]ManagedFleetRegion `json:"regions"`
}
type ManagedFleetRegion struct {
	Image          string            `json:"image"`
	Subnets        []string          `json:"subnets"`
	SecurityGroups []string          `json:"security_groups"`
	RootGB         int               `json:"root_gb"`
	Sizes          map[string]string `json:"sizes"`
}

// ManagedFleetAccounts distinguishes omission from an explicit empty list.
// Never let a null or repeated field silently lift a restriction.
type ManagedFleetAccounts []string

func (a *ManagedFleetAccounts) UnmarshalJSON(b []byte) error {
	if *a != nil || string(b) == "null" {
		return errors.New("use one array of account IDs for allow_accounts")
	}
	return json.Unmarshal(b, (*[]string)(a))
}
