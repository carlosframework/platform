package console

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	lsfile "github.com/benbjohnson/litestream/file"
)

func TestDemoClaimReservationBornHA(t *testing.T) {
	for _, tc := range []struct {
		name            string
		ha              bool
		pools           []string
		invalid, refuse bool
	}{
		{name: "non-HA"},
		{name: "region-wide", ha: true, refuse: true},
		{name: "named-only", ha: true, pools: []string{"ha"}},
		// The parser rejects this configuration; the predicate also refuses it
		// if an in-memory scope ever contains the shared pool.
		{name: "shared-pool", ha: true, pools: []string{""}, refuse: true},
		{name: "invalid-scope", ha: true, pools: []string{"ha"}, invalid: true, refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, token := claimTestServer(t)
			f, _ := claimProved(t, s, token, "shop@example.com")
			a := claimAccount(t, s, 501, f.Person, RoleOwner)
			claimActivationFixture(t, s)
			s.cfg.HomeRegion = "ie"
			if tc.ha {
				s.cfg.HARegions = []string{"ie"}
			}
			s.haPools = map[string][]string{"ie": tc.pools}
			s.haScopeInvalid = tc.invalid
			gates, err := s.demoClaimReadinessGates(t.Context())
			if slices.Contains(gates, "ha-region") != tc.refuse || (err != nil) != tc.refuse {
				t.Fatalf("readiness HA gate: %q, %v; refuse=%v", gates.names(), err, tc.refuse)
			}
			if err := s.demoClaimSeedReady(t.Context(), s.cfg.Region); (err != nil) != tc.refuse {
				t.Fatalf("seed HA gate: %v; refuse=%v", err, tc.refuse)
			} else if err != nil && err.Error() != demoClaimUnavailable {
				t.Fatalf("seed refusal changed: %v", err)
			}
			// Reach the placement gate even when readiness would refuse admission.
			s.demoClaimTestEnabled = true
			op, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{})
			if tc.refuse {
				if !errors.Is(err, errDemoClaimPlacement) {
					t.Fatalf("reservation refusal: %v", err)
				}
				var count int
				if err = s.store.db.QueryRow(`SELECT count(*) FROM demo_claim_ops`).Scan(&count); err != nil || count != 0 {
					t.Fatalf("refused placement reserved an operation: %d %v", count, err)
				}
				apps, err := s.store.AppsIn(a.ID)
				if err != nil || len(apps) != 0 {
					t.Fatalf("refused placement created an app: %v %v", apps, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			s.dbReplica = rootReplica(func(_ context.Context, prefix string) (replicaReader, error) {
				return lsfile.NewReplicaClient(filepath.Join(root, prefix)), nil
			})
			rec, err := s.createDemoClaimSeed(t.Context(), testSigninHold(s), op)
			if err != nil {
				t.Fatal(err)
			}
			if rec.HA || rec.Pool != "" {
				t.Fatalf("destination born HA or pooled: %+v", rec)
			}
			stored, _, err := s.readRecord(t.Context(), op.Target.Sqid, op.Target.App, op.Target.Host)
			if err != nil {
				t.Fatal(err)
			}
			if stored.HA || stored.Pool != "" {
				t.Fatalf("stored destination born HA or pooled: %+v", stored)
			}
		})
	}
}

func TestDemoClaimSeedHAPoolScopeParsing(t *testing.T) {
	raw := strings.Replace(haTestConfig, `"aws_region":"eu-west-1"`, `"aws_region":"eu-west-1","ha_pools":[""]`, 1)
	if _, err := parseHACapacityConfig(raw, []string{"ie"}, "ie"); err == nil {
		t.Fatal("shared pool unexpectedly representable in HA config")
	}
	raw = strings.Replace(haTestConfig, `"aws_region":"eu-west-1"`, `"aws_region":"eu-west-1","ha_pools":["ha"]`, 1)
	if _, err := parseHACapacityConfig(raw, []string{"ie"}, "ie"); err != nil {
		t.Fatal(err)
	}
}
