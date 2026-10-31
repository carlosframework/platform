package registry

import (
	"errors"
	"path/filepath"
	"testing"
)

// Managed fleets 1b, rule 6: a fleet box's own row carries its record's
// assignment time and moved flag. A mint carries them; SetFleetAssignment
// rewrites both, both ways, on an existing row only and never on a forward
// row; a full-row Upsert that knows nothing of them keeps them, and a new
// tenant on the hostname takes the incoming values.
func TestFleetAssignmentColumns(t *testing.T) {
	reg, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	const at = "2026-10-30T09:00:00.000000001Z"
	base := Route{Host: "shop.example.com", Kind: "instance", Status: "ready", App: "shop", Account: "acct", Channel: "stable", Region: "fleet/pi"}
	minted := base
	minted.Assigned, minted.Moved = at, true
	if err := reg.Upsert(minted); err != nil {
		t.Fatal(err)
	}
	if got, _ := reg.Get(base.Host); got == nil || got.Assigned != at || !got.Moved {
		t.Fatalf("minted row: %+v", got)
	}
	if err := reg.Upsert(base); err != nil { // neither column on the incoming row
		t.Fatal(err)
	}
	if got, _ := reg.Get(base.Host); got == nil || got.Assigned != at || !got.Moved {
		t.Fatalf("a full-row Upsert dropped the assignment: %+v", got)
	}
	const later = "2026-10-30T10:00:00Z"
	if err := reg.SetFleetAssignment(base.Host, later, false); err != nil {
		t.Fatal(err)
	}
	if got, _ := reg.Get(base.Host); got == nil || got.Assigned != later || got.Moved {
		t.Fatalf("after SetFleetAssignment(%q, false): %+v", later, got)
	}
	if err := reg.SetFleetAssignment(base.Host, "", false); err != nil {
		t.Fatal(err)
	}
	if got, _ := reg.Get(base.Host); got == nil || got.Assigned != "" || got.Moved {
		t.Fatalf("SetFleetAssignment did not clear: %+v", got)
	}

	// A new tenant on the hostname is a new life: its values, not the old.
	if err := reg.SetFleetAssignment(base.Host, at, true); err != nil {
		t.Fatal(err)
	}
	other := base
	other.App = "cart"
	if err := reg.Upsert(other); err != nil {
		t.Fatal(err)
	}
	if got, _ := reg.Get(base.Host); got == nil || got.Assigned != "" || got.Moved {
		t.Fatalf("a re-tenanted row kept the old life's assignment: %+v", got)
	}

	if err := reg.SetFleetAssignment("nope.example.com", at, false); err == nil {
		t.Fatal("SetFleetAssignment on an unknown host: want an error")
	}
	fwd := Route{Host: "fwd.example.com", Kind: KindForward, App: "shop", Account: "acct", Channel: "stable", Region: "fleet/pi"}
	if err := reg.PutForward(fwd); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFleetAssignment(fwd.Host, at, true); !errors.Is(err, ErrForwardRow) {
		t.Fatalf("SetFleetAssignment on a forward row: %v, want ErrForwardRow", err)
	}
	if got, _ := reg.Get(fwd.Host); got == nil || got.Assigned != "" || got.Moved {
		t.Fatalf("forward row after a refused SetFleetAssignment: %+v", got)
	}
}
