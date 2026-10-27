package version

import "testing"

func TestBuildDefaultsToDev(t *testing.T) {
	if Build != "dev" {
		t.Fatalf("Build = %q, want dev", Build)
	}
}

// TestRevisionPrefersTheStampedCommit (#442): a release build made with
// -buildvcs=false carries no vcs.revision, so the commit stamped with
// -ldflags is what Revision answers. Unstamped, it falls back to Go's own
// build setting, which a test binary does not carry.
func TestRevisionPrefersTheStampedCommit(t *testing.T) {
	old := Commit
	t.Cleanup(func() { Commit = old })
	Commit = ""
	if got := Revision(); got != "" {
		t.Fatalf("Revision of an unstamped test binary = %q, want empty", got)
	}
	Commit = "0123456789abcdef0123456789abcdef01234567"
	if got := Revision(); got != Commit {
		t.Fatalf("Revision = %q, want the stamped %q", got, Commit)
	}
}
