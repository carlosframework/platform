// approved_g6_fence_copy_test.go
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The G6 write fence's one user-facing string, approved verbatim in Paul's
// G6 copy review (wlbznpwwh6cd7eo3ginvljcveu, copy id
// cli.route.replication_ha_refusal).
const g6FenceApprovedRefusal = "route %s has high availability on: only the stream class is allowed"

func TestG6FenceRefusalCopyIsApproved(t *testing.T) {
	if routeReplicationHARefusalFmt != g6FenceApprovedRefusal {
		t.Fatalf("routeReplicationHARefusalFmt = %q, want the approved %q", routeReplicationHARefusalFmt, g6FenceApprovedRefusal)
	}
	if n := strings.Count(routeReplicationHARefusalFmt, "%s"); n != 1 {
		t.Fatalf("approved refusal has %d %%s, want exactly 1", n)
	}
	if strings.Contains(routeReplicationHARefusalFmt, "COPY-PENDING") {
		t.Fatal("refusal still carries COPY-PENDING")
	}
	if strings.ContainsAny(routeReplicationHARefusalFmt, "—–") {
		t.Fatal("refusal carries an em or en dash")
	}
}

func TestG6FenceNoPendingCopy(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "COPY-PENDING:cli.route.replication_ha_refusal") {
			t.Errorf("%s still holds the pending placeholder for cli.route.replication_ha_refusal", f)
		}
	}
}
