package registry

import (
	"path/filepath"
	"testing"
)

func TestUpdateSettingsColumn(t *testing.T) {
	reg, err := Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(Route{Host: "a.example.com", Kind: "instance", App: "km"}); err != nil {
		t.Fatal(err)
	}
	rt, _ := reg.Get("a.example.com")
	if rt.UpdateSettings != "" {
		t.Fatalf("a new row has settings %q", rt.UpdateSettings)
	}
	before, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	col := `{"updates":"manual","channel":"stable"}`
	if err := reg.SetUpdateSettings("a.example.com", col); err != nil {
		t.Fatal(err)
	}
	if rt, _ = reg.Get("a.example.com"); rt.UpdateSettings != col {
		t.Fatalf("column = %q", rt.UpdateSettings)
	}
	after, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatal("update settings changed the edge's fingerprint")
	}
	// A full-row Upsert that does not carry the column keeps it.
	if err := reg.Upsert(Route{Host: "a.example.com", Kind: "instance", App: "km"}); err != nil {
		t.Fatal(err)
	}
	if rt, _ = reg.Get("a.example.com"); rt.UpdateSettings != col {
		t.Fatalf("Upsert cleared the column: %q", rt.UpdateSettings)
	}
	if err := reg.SetUpdateSettings("a.example.com", ""); err != nil {
		t.Fatal(err)
	}
	if rt, _ = reg.Get("a.example.com"); rt.UpdateSettings != "" {
		t.Fatal("the narrow setter could not clear the column")
	}
	if err := reg.SetUpdateSettings("nobody.example.com", col); err == nil {
		t.Fatal("an unknown host was not an error")
	}
}

func TestUpdateSettingsMovesSnapshotFingerprint(t *testing.T) {
	reg, err := Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(Route{Host: "s.example.com", Kind: "instance", App: "km"}); err != nil {
		t.Fatal(err)
	}
	// SnapshotFingerprint with unset update_settings
	before, err := reg.SnapshotFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	col := `{"updates":"manual","channel":"stable"}`
	if err := reg.SetUpdateSettings("s.example.com", col); err != nil {
		t.Fatal(err)
	}
	// SnapshotFingerprint with set update_settings must be different
	// (restores must reproduce the column value)
	after, err := reg.SnapshotFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if after == before {
		t.Fatal("setting update_settings did not move SnapshotFingerprint, so a restore would miss the column")
	}
}
