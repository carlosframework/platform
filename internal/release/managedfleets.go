package release

// The console writer and the host-claim classifier share this wire shape,
// so a new field cannot silently bypass the classifier's strict decoding.
const ManagedFleetsConfigKey = "system/managed-fleets.json"

type ManagedFleetsConfig struct {
	Enabled      bool                          `json:"enabled"`
	Ceiling      int                           `json:"ceiling"`
	AccountLimit int                           `json:"account_limit"`
	Regions      map[string]ManagedFleetRegion `json:"regions"`
}
type ManagedFleetRegion struct {
	Image          string            `json:"image"`
	Subnets        []string          `json:"subnets"`
	SecurityGroups []string          `json:"security_groups"`
	RootGB         int               `json:"root_gb"`
	Sizes          map[string]string `json:"sizes"`
}
