package console

import (
	"encoding/json"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
)

func TestRestartWireCarriesEveryList(t *testing.T) {
	got := restartWire(appconfig.RestartPending{
		Hosts:       []appconfig.RestartHost{{Host: "h", Unit: "u.service"}},
		Unresolved:  []string{"x"},
		Undelivered: []string{"plain"},
		Blocked:     []appconfig.BlockedHost{{Host: "a", Reason: "socket"}},
	})
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	json.Unmarshal(raw, &back)
	for _, k := range []string{"known", "hosts", "unresolved", "undelivered", "blocked"} {
		if _, ok := back[k]; !ok {
			t.Errorf("wire lacks %q: %s", k, raw)
		}
	}
	// Empty lists are omitted so an older CLI sees exactly what it saw.
	raw, _ = json.Marshal(restartWire(appconfig.RestartPending{}))
	back = nil
	json.Unmarshal(raw, &back)
	for _, k := range []string{"undelivered", "blocked"} {
		if _, ok := back[k]; ok {
			t.Errorf("empty %q must be omitted: %s", k, raw)
		}
	}
}
