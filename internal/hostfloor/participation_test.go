package hostfloor

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParticipationPreservesFloorAndLegacyDirectoryRules(t *testing.T) {
	data := t.TempDir()
	if err := CheckParticipation(data, false); err != nil {
		t.Fatal("legacy directory absence refused", err)
	}
	if err := CheckControllersIdle(data); err == nil {
		t.Fatal("floor accepted a missing controller directory")
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(data, ".hostexec")); err != nil {
		t.Skip(err)
	}
	for _, strict := range []bool{false, true} {
		if err := CheckParticipation(data, strict); err == nil {
			t.Fatalf("symlink accepted with requireDirectory=%v", strict)
		}
	}
}
