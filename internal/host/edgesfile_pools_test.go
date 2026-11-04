package host

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxroles"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func poolEvidenceIdentity(getenv func(string) string) edgesFile {
	shared, inbound, named := edgesFileEligibility(getenv)
	return edgesFile{Box: "leo", BoxID: "leo", ServesSharedPool: shared, AcceptsInbound: inbound, NamedPools: named}
}

func publishedNamedPools(t *testing.T, body []byte) []string {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	var pools []string
	if err := json.Unmarshal(raw["named_pools"], &pools); err != nil || pools == nil {
		t.Fatalf("named_pools = %s, error %v: want an explicit array", raw["named_pools"], err)
	}
	return pools
}

func TestEdgesNamedPoolsPublication(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		want         []string
	}{
		{"unset", "", []string{}},
		{"shared", "@shared", []string{}},
		{"shared-and-named", "@shared,hapair", []string{"hapair"}},
		{"named", "cohort1,hapair", []string{"cohort1", "hapair"}},
		{"duplicates", "hapair,cohort1,hapair,@shared,@shared", []string{"cohort1", "hapair"}},
		{"whitespace", " , hapair , cohort1 , , ", []string{"cohort1", "hapair"}},
		{"empty-tokens", " , , ", []string{}},
		{"invalid", "@Shared,UPPER,abcdefghijklmnopq", []string{}},
		{"mixed-invalid", "@Shared,hapair,UPPER,abcdefghijklmnopq,cohort1", []string{"cohort1", "hapair"}},
		{"grammar-boundaries", "a,0,-,abcdefghijklmnop", []string{"-", "0", "a", "abcdefghijklmnop"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
			getenv := func(k string) string {
				if k == "CARLOS_POOLS" {
					return tc.config
				}
				return ""
			}
			ident := poolEvidenceIdentity(getenv)
			var last []byte
			if err := edgesFilePass(ctx, s, reg, ident, "203.0.113.10", &last); err != nil {
				t.Fatal(err)
			}
			body, _, err := s.Get(ctx, edgesFileKey(ident.Box))
			if err != nil {
				t.Fatal(err)
			}
			got := publishedNamedPools(t, body)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("named_pools = %v, want %v", got, tc.want)
			}

			acct := domains.Sqid(2)
			account := []byte(`{"id":2,"sqid":"` + acct + `","name":"Pools","created_at":"2026-11-04T12:00:00Z"}`)
			if _, err := s.Put(ctx, "accounts/"+acct+"/account.json", account, ""); err != nil {
				t.Fatal(err)
			}
			candidates := []string{"", "hapair", "cohort1", "unserved", "a", "0", "-", "abcdefghijklmnop"}
			for i, pool := range candidates {
				app := fmt.Sprintf("app%d", i)
				if err := provision.PutManifest(ctx, s, acct, app, provision.Manifest{Schema: 1, App: app, Domain: "example.com", Pool: pool}); err != nil {
					t.Fatal(err)
				}
				if err := provision.CreateRecord(ctx, s, provision.Record{Schema: 1, Host: app + ".example.com", Slug: app, App: app, Account: acct, Pool: pool, Channel: "stable", CreatedAt: time.Now()}); err != nil {
					t.Fatal(err)
				}
			}
			cfg := provisionTickConfig(getenv)
			cfg.DataDir = t.TempDir()
			if err := provision.Reconcile(ctx, s, reg, cfg); err != nil {
				t.Fatal(err)
			}
			for i, pool := range candidates {
				route, err := reg.Get(fmt.Sprintf("app%d.example.com", i))
				if err != nil {
					t.Fatal(err)
				}
				published := slices.Contains(got, pool)
				if pool == "" {
					published = ident.ServesSharedPool
				}
				if published != (route != nil) {
					t.Errorf("pool %q: published %v, reconciler minted %v", pool, published, route != nil)
				}
			}
		})
	}
}

func TestEdgesNamedPoolsRearmPublication(t *testing.T) {
	ctx := context.Background()
	base, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	base.EnableChangeIndex()
	s := &egressCountingStore{Store: base}
	pools, reads := "hapair", 0
	getenv := func(k string) string {
		if k == "CARLOS_POOLS" {
			reads++
			return pools
		}
		return ""
	}
	ident := poolEvidenceIdentity(getenv)
	var last []byte
	pass := func() {
		t.Helper()
		if err := edgesFilePass(ctx, s, reg, ident, "203.0.113.10", &last); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	wantRequests := []string{"GET " + edgesFileKey(ident.Box), "PUT " + edgesFileKey(ident.Box)}
	if !slices.Equal(s.seen, wantRequests) {
		t.Fatalf("first publication requests = %v", s.seen)
	}
	pools = "hapair,cohort1"
	pass()
	if !slices.Equal(s.seen, wantRequests) || reads != 1 {
		t.Fatalf("unchanged armed identity: requests %v, config reads %d", s.seen, reads)
	}
	index, _, err := release.ReadChangeIndex(ctx, base)
	if err != nil || index.Entries["control/edges"] != 1 {
		t.Fatalf("first index = %+v, %v", index, err)
	}
	last = seedEdgesFileGate(ctx, base, ident.Box)
	ident = poolEvidenceIdentity(getenv)
	pass()
	pass()
	if !slices.Equal(s.seen, append(slices.Clone(wantRequests), wantRequests...)) || reads != 2 {
		t.Fatalf("rearmed publication: requests %v, config reads %d", s.seen, reads)
	}
	index, _, err = release.ReadChangeIndex(ctx, base)
	if err != nil || index.Entries["control/edges"] != 2 {
		t.Fatalf("rearmed index = %+v, %v", index, err)
	}
	body, _, err := base.Get(ctx, edgesFileKey(ident.Box))
	if err != nil {
		t.Fatal(err)
	}
	if got := publishedNamedPools(t, body); !slices.Equal(got, []string{"cohort1", "hapair"}) {
		t.Fatalf("rearmed named_pools = %v", got)
	}
	pools = "cohort1,hapair,cohort1"
	ident = poolEvidenceIdentity(getenv)
	pass()
	if s.total() != 4 {
		t.Fatalf("reordered membership caused requests: %v", s.seen)
	}
	pools = "UPPER"
	ident = poolEvidenceIdentity(getenv)
	pass()
	pass()
	body, _, err = base.Get(ctx, edgesFileKey(ident.Box))
	if err != nil {
		t.Fatal(err)
	}
	if got := publishedNamedPools(t, body); len(got) != 0 {
		t.Fatalf("removed named pools = %v", got)
	}
	index, _, err = release.ReadChangeIndex(ctx, base)
	if err != nil || index.Entries["control/edges"] != 3 || s.total() != 6 || reads != 4 {
		t.Fatalf("removed pools: index %+v, error %v, requests %v, reads %d", index, err, s.seen, reads)
	}
}

func TestEdgesNamedPoolsGolden(t *testing.T) {
	ctx := context.Background()
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	ident := poolEvidenceIdentity(func(k string) string {
		if k == "CARLOS_POOLS" {
			return "hapair,cohort1,hapair"
		}
		return ""
	})
	role := &rolePublication{role: boxroles.Serve, admitted: true}
	ident.RoleSource = role
	ident.Region = "eu-west-1"
	ident.DataBucket, ident.DataBucketRegion = "test-data", "eu-west-1"
	ident.HibernationConfigured = true
	ident.Capabilities = []string{capRegionHA1}
	ident.SecretsKeyFP = "sha256:" + strings.Repeat("a", 64)
	ident.Headroom = &edgeHeadroom{MemFreeMiB: 512, MemTotalMiB: 1024, DiskFreeMiB: 2048, DiskTotalMiB: 4096}
	var last []byte
	if err := edgesFilePass(ctx, s, reg, ident, "203.0.113.10", &last); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(ctx, edgesFileKey(ident.Box))
	if err != nil {
		t.Fatal(err)
	}
	if role.reads != 1 || role.acks != 1 || role.publishedRole != boxroles.Serve || !role.publishedAdmitted || role.publishedDrained {
		t.Fatalf("role source = %+v", role)
	}
	if got := publishedNamedPools(t, body); !slices.Equal(got, []string{"cohort1", "hapair"}) {
		t.Fatalf("golden named_pools = %v", got)
	}
	var stamped struct{ Generation string }
	if err := json.Unmarshal(body, &stamped); err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse(time.RFC3339, stamped.Generation); err != nil {
		t.Fatal(err)
	}
	body = bytes.Replace(body, []byte(`"generation":"`+stamped.Generation+`"`), []byte(`"generation":"2026-11-04T12:00:00Z"`), 1)
	path := filepath.Join("testdata", "edges-p2b-golden.json")
	if *updateGoldens {
		if err := os.WriteFile(path, body, 0644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, want) {
		t.Fatalf("body = %s, want golden %s", body, want)
	}
	decoded, err := edgesfile.Parse(want)
	if err != nil || !decoded.HomeEligible() || decoded.Box != ident.Box || decoded.Hosts["app.example.com"].Role != edgesfile.RoleHome {
		t.Fatalf("existing reader: %+v, %v", decoded, err)
	}
	withoutPools := bytes.Replace(want, []byte(`,"named_pools":["cohort1","hapair"]`), nil, 1)
	legacy, err := edgesfile.Parse(withoutPools)
	if err != nil || !reflect.DeepEqual(decoded, legacy) {
		t.Fatalf("additive field changed old-reader result: %+v, %v", legacy, err)
	}
	if err := putReplacing(ctx, s, edgesFileKey(ident.Box), want); err != nil {
		t.Fatal(err)
	}
	snapshot, err := edgesfile.ReadSnapshot(ctx, s)
	if err != nil || !snapshot.Complete || len(snapshot.Files) != 1 {
		t.Fatalf("snapshot reader: %+v, %v", snapshot, err)
	}
}
