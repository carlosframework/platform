package host

import (
	"context"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/release"
)

// The group boot constructor admits named pools only. Steering has no
// identity snapshot, so that constructor and the publisher must agree that
// members never advertise shared-pool eligibility.
func TestG3GroupWriterPublishesNoSharedPool(t *testing.T) {
	for _, pools := range []string{"hapair", "hapair,cohort1"} {
		t.Run(pools, func(t *testing.T) {
			placement := ""
			cfg := hostenv.GroupConfig{V: 1, Account: "123456789012", AWSRegion: "eu-west-1", DeploymentAWSRegion: "eu-west-1", Region: "ie", Deployment: "dev", Bucket: "deploy", DataBucket: "data", Group: "dev-ie", Hook: "carlos-initial-launch", Placement: &placement, Pools: strings.Split(pools, ","), KnownReaders: []string{"fixed"}, Release: "v1.2.3", Floor: "absent-expected"}
			regional := map[string]string{}
			for _, key := range hostenv.Required {
				regional[key] = "value"
			}
			for key, value := range map[string]string{"CARLOS_REGION": "", "CARLOS_REGION_HA": "true", "CARLOS_GROUP_ADMISSION": "1", "CARLOS_CHANGE_INDEX": "read", "CARLOS_POOLS": pools, "AWS_REGION": "eu-west-1", "CARLOS_DEPLOYMENT_BUCKET": "deploy", "CARLOS_HIBERNATE_REGION": "eu-west-1", "CARLOS_HIBERNATE_BUCKET": "data"} {
				regional[key] = value
			}
			env, err := hostenv.AssembleGroup(nil, regional, cfg, "group-queue")
			if err != nil {
				t.Fatal(err)
			}
			getenv := func(k string) string { return env[k] }
			if !groupReferenced(getenv) {
				t.Fatal("fixture is not a group member")
			}
			shared, inbound, named := edgesFileEligibility(getenv)
			ident := edgesFile{Box: "g-bbbbbbbbbbbbbbbbbbbb", BoxID: "g-bbbbbbbbbbbbbbbbbbbb", ServesSharedPool: shared, AcceptsInbound: inbound, NamedPools: named, ServedPools: edgesFileServedPools(provisionTickConfig(getenv))}
			store, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
			var last []byte
			if err := edgesFileWriteClaims(context.Background(), store, reg, ident, "192.0.2.11", &last, true, nil, false, nil, nil); err != nil {
				t.Fatal(err)
			}
			snap, err := edgesfile.ReadSnapshot(context.Background(), store)
			if err != nil || len(snap.Files) != 1 {
				t.Fatalf("snapshot: %+v %v", snap, err)
			}
			f := snap.Files[0]
			if f.AcceptsInbound == nil || !*f.AcceptsInbound {
				t.Fatal("member did not accept inbound")
			}
			if f.ServesSharedPool == nil || *f.ServesSharedPool || f.ServedPools.Serves("") || !f.ServedPools.Serves("hapair") {
				t.Fatalf("group advertised shared-pool eligibility: %+v", f)
			}
		})
	}
}

func TestG3GroupBootRefusesSharedPool(t *testing.T) {
	for _, pools := range [][]string{nil, {""}, {"@shared"}, {"hapair", "@shared"}} {
		placement := ""
		cfg := hostenv.GroupConfig{V: 1, Account: "123456789012", AWSRegion: "eu-west-1", DeploymentAWSRegion: "eu-west-1", Region: "ie", Deployment: "dev", Bucket: "deploy", DataBucket: "data", Group: "dev-ie", Hook: "carlos-initial-launch", Placement: &placement, Pools: pools, KnownReaders: []string{"fixed"}, Release: "v1.2.3", Floor: "absent-expected"}
		if _, err := hostenv.AssembleGroup(nil, nil, cfg, "group-queue"); err != hostenv.ErrGroupConfig {
			t.Fatalf("shared pools %q: %v", pools, err)
		}
	}
}
