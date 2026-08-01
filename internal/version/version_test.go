package version

import "testing"

func TestBuildDefaultsToDev(t *testing.T) {
	if Build != "dev" {
		t.Fatalf("Build = %q, want dev", Build)
	}
}
