package release

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestManagedFleetAccountsCompatibility(t *testing.T) {
	// Model the older console's strict decoder and exact wire shape.
	type legacy struct {
		Enabled      bool                          `json:"enabled"`
		Ceiling      int                           `json:"ceiling"`
		AccountLimit int                           `json:"account_limit"`
		Regions      map[string]ManagedFleetRegion `json:"regions"`
	}
	old, _ := json.Marshal(legacy{Enabled: true, Ceiling: 3})
	var c ManagedFleetsConfig
	if err := json.Unmarshal(old, &c); err != nil || c.AllowAccounts != nil {
		t.Fatal(c, err)
	}
	if got, err := json.Marshal(c); err != nil || !bytes.Equal(got, old) {
		t.Fatalf("legacy settings changed: %s %v", got, err)
	}
	for _, ids := range []ManagedFleetAccounts{{}, {"abc"}} {
		c.AllowAccounts = ids
		b, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		d := json.NewDecoder(bytes.NewReader(b))
		d.DisallowUnknownFields()
		if d.Decode(&legacy{}) == nil {
			t.Fatalf("old reader accepted %s", b)
		}
	}
}
