package registry

import (
	"path/filepath"
	"testing"
)

// The born-HA mark is sticky (region HA P1a): a full-row Upsert that knows
// nothing of it never clears it, SetHA sets it on an existing row only, and
// a fresh row takes the incoming value.
func TestHAMarkIsSticky(t *testing.T) {
	reg, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	base := Route{Host: "shop.example.com", Kind: "instance", Status: "ready", App: "shop", Channel: "stable"}
	if err := reg.Upsert(base); err != nil {
		t.Fatal(err)
	}
	if got, _ := reg.Get(base.Host); got == nil || got.HA {
		t.Fatalf("fresh row: %+v", got)
	}
	if err := reg.SetHA(base.Host); err != nil {
		t.Fatal(err)
	}
	if got, _ := reg.Get(base.Host); got == nil || !got.HA {
		t.Fatalf("SetHA did not mark the row: %+v", got)
	}
	if err := reg.Upsert(base); err != nil { // HA false on the incoming row
		t.Fatal(err)
	}
	if got, _ := reg.Get(base.Host); got == nil || !got.HA {
		t.Fatalf("a full-row Upsert cleared the HA mark: %+v", got)
	}
	born := Route{Host: "born.example.com", Kind: "instance", Status: "ready", App: "shop", Channel: "stable", HA: true}
	if err := reg.Upsert(born); err != nil {
		t.Fatal(err)
	}
	if got, _ := reg.Get(born.Host); got == nil || !got.HA {
		t.Fatalf("a row minted HA: %+v", got)
	}
	if err := reg.SetHA("nope.example.com"); err == nil {
		t.Fatal("SetHA on an unknown host: want an error")
	}
}
