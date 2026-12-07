package awsmanaged

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fleetDataPolicySHA256 is testdata/fleet-data-policy.json as managed
// fleets 2b-1 committed it (97c70feb1).
const fleetDataPolicySHA256 = "ba8b981222e90af14b4a64508d7514d14470b6381de54ea3dce254e50a7bdc04"

// TestManaged2CFleetDataPolicyUnchanged (2b-1 carry C5): managed fleets
// 2c-lite removes boxes by moving their records (relabel), never by a
// snapshot or a version delete, so the fleet user's data policy still
// grants no s3:DeleteObjectVersion. The fixture is byte for byte 2b-1's,
// the renderer still produces it, and no object under the bucket is
// granted a version delete.
func TestManaged2CFleetDataPolicyUnchanged(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "fleet-data-policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != fleetDataPolicySHA256 {
		t.Fatalf("fleet-data-policy.json changed: sha256 %s, 2b-1's %s", got, fleetDataPolicySHA256)
	}
	if strings.Contains(string(raw), "DeleteObjectVersion") {
		t.Fatal("fleet-data-policy.json names s3:DeleteObjectVersion")
	}
	got, err := fleetDataPolicy(fixtureBucketARN)
	if err != nil {
		t.Fatal(err)
	}
	if got != loadFixture(t) {
		t.Fatalf("the renderer no longer produces fleet-data-policy.json:\n%s", got)
	}
	doc, err := canonicalPolicy(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"instances/h1/lock.json", "instances/h1/data/db", "moves/h1/x", "move-snapshots/h1/x", "_carlos/probes/p", "system/fleet-secrets-key.json", "other"} {
		if grants(doc, "s3:DeleteObjectVersion", fixtureBucketARN+"/"+key, nil) {
			t.Errorf("s3:DeleteObjectVersion granted on %s", key)
		}
	}
}
