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
	for _, n := range cgroup.SizeNames() {
		if !validSize(n) {
			t.Errorf("validSize(%q) = false", n)
		}
	}
	for _, n := range []string{"", "Small", "medium", "standard "} {
		if validSize(n) {
			t.Errorf("validSize(%q) = true", n)
		}
	}
}
