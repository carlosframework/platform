package provision

import (
	"strings"
	"testing"
)

// TestCensusScopeIsTheRootBinary: the census's scope is the root carlos
// binary's packages and embeds for linux on amd64 and arm64, asked of go
// list independently of how the scope was built; every file infra
// installs or a unit runs is fingerprinted; and no package of the root
// binary holds cgo files, which the census, scanning with cgo off, would
// not see.
func TestCensusScopeIsTheRootBinary(t *testing.T) {
	t.Parallel()
	root := censusRoot(t)
	scan, err := rootReadScopedShared(root)
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, check := range []func() ([]string, error){
		func() ([]string, error) { return checkRootScopeIsBinary(root, scan) },
		func() ([]string, error) { return checkRootExecInputs(root, scan) },
		func() ([]string, error) { return checkRootNoCgo(root) },
	} {
		errs, err := check()
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, errs...)
	}
	if len(all) != 0 {
		t.Fatal(strings.Join(all, "\n"))
	}
}
