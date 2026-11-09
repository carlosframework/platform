//go:build linux

package cgroup

import "testing"

// The journal integration lives in cgroup_test to avoid importing packages
// that depend on cgroup back into its internal test package.
func StrictRoleFixture(t *testing.T) (*Prepared, string, string) {
	p := strictFixture(t)
	return p, p.root.Name(), p.host
}
