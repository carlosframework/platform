package hostenv

import "testing"

func TestRoleChangeIndexAllowed(t *testing.T) {
	if !Allowed("CARLOS_CHANGE_INDEX") {
		t.Fatal("change index cannot be delivered")
	}
}
