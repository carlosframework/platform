package apppolicy

import (
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
)

// TestSizeNamesAreCgroupSizes pins apppolicy's own size list to
// cgroup.Sizes: a size added, removed, renamed or reordered there must be
// made here too, or a policy would name a size no box knows (or refuse one
// every box knows).
func TestSizeNamesAreCgroupSizes(t *testing.T) {
	t.Parallel()
	if got, want := sizeNames, cgroup.SizeNames(); !slices.Equal(got, want) {
		t.Fatalf("apppolicy's size names %q, cgroup.Sizes' %q", got, want)
	}
	// #892 S2: the ten fleet sizes follow xlarge. A policy may name them;
	// whether a box runs one is root's and the console's to judge.
	if want := []string{"small", "standard", "large", "xlarge", "4g", "6g", "8g", "12g", "16g", "24g", "32g", "48g", "96g", "192g"}; !slices.Equal(sizeNames, want) {
		t.Errorf("apppolicy's size names %q, want %q", sizeNames, want)
	}
	for _, n := range cgroup.SizeNames() {
		if !validSize(n) {
			t.Errorf("validSize(%q) = false", n)
		}
	}
	for _, n := range []string{"", "Small", "medium", "standard ", "4G", "5g", "256g"} {
		if validSize(n) {
			t.Errorf("validSize(%q) = true", n)
		}
	}
}
