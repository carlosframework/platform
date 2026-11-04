package release

import "testing"

func TestRoleScopeBudget(t *testing.T) {
	for _, k := range []string{"control/box-roles/box.json", "control/box-roles/@region-ie.json"} {
		if scope, ok := ChangeScope(k); !ok || scope != "control/box-roles" {
			t.Fatalf("scope %q %v", scope, ok)
		}
	}
}
