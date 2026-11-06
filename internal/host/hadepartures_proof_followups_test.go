package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

func TestTerminationProofIdentityRefusals(t *testing.T) {
	for _, mode := range []string{"unbound", "read", "decode", "verification", "digest", "proof-bucket", "unknown", "placement-null", "other-region", "wrong-ref", "wrong-iid"} {
		t.Run(mode, func(t *testing.T) {
			t.Cleanup(lease.ProcessStateForTest())
			fx := locktest.NewLockFixture(t)
			a, _, describes := departureArmFixtureBucket(t, fx.Bucket)
			a.Backend.Registry = a.Registry
			a.Backend.Cfg.Record = func(context.Context, registry.Route) (activator.RecordFacts, error) {
				return activator.RecordFacts{LifetimeEntry: provision.LifetimeEntry{ID: "life", HA: true}}, nil
			}
			lease.SetSelf(hafresh.Self{Ref: a.Self.Ref, IID: a.Self.InstanceID, Account: a.Self.Account, Region: a.Self.Scope.CloudRegion})
			if err := lease.SetObligationDir(t.TempDir()); err != nil {
				t.Fatal(err)
			}
			if err := a.Registry.Upsert(registry.Route{Host: "shop.example.com", Kind: "instance", Provisioned: true, HA: true}); err != nil {
				t.Fatal(err)
			}
			c, l, err := armHADepartures(t.Context(), a)
			if err != nil {
				t.Fatal(err)
			}
			if err = l.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			ref, iid := "dead", "i-1123456789abcdef0"
			if mode != "unbound" {
				_, err = c.cfg.Identities.Observe(t.Context(), hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: ref, Scope: a.Self.Scope}, EdgesKey: "control/edges/dead.json", EdgesETag: "exact"})
				if err != nil {
					t.Fatal(err)
				}
				db, err := sql.Open("sqlite", a.Registry.Path())
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				var query string
				switch mode {
				case "read":
					query = `ALTER TABLE ha_box_identities RENAME TO unavailable_identities`
				case "decode":
					query = `UPDATE ha_box_identities SET body='{'`
				case "verification":
					query = `UPDATE ha_box_identities SET body=json_set(body,'$.Raw','e30=')`
				case "digest":
					query = `UPDATE ha_box_identities SET body=json_set(body,'$.Digest','bad')`
				case "proof-bucket":
					query = `UPDATE ha_box_identities SET observation=json_set(observation,'$.Box.Scope.DataBucket','')`
				case "unknown":
					query = `UPDATE ha_box_identities SET observation=json_set(observation,'$.Known',json('false'))`
				case "placement-null":
					query = `UPDATE ha_box_identities SET observation=json_set(observation,'$.PlacementNull',json('true'))`
				case "other-region":
					query = `UPDATE ha_box_identities SET observation=json_set(observation,'$.Box.Scope.CloudRegion','us-east-1')`
				case "wrong-ref":
					ref = "other"
				case "wrong-iid":
					iid = "i-2123456789abcdef0"
				}
				if query != "" {
					if _, err = db.Exec(query); err != nil {
						t.Fatal(err)
					}
				}
			}
			body, _ := json.Marshal(hafresh.Lock{Generation: 1, Owner: hafresh.OwnerFor(hafresh.Self{Ref: ref, IID: iid}, 1, true), ExpiresAt: time.Now().Add(-time.Hour)})
			fx.PutLock("instances/shop.example.com", body)
			observed := 0
			a.Backend.TerminationProofs.Observe = func(_ string, gone bool, err error) {
				observed++
				if mode != "unbound" && (gone || err == nil) {
					t.Errorf("refusal observation gone=%t err=%v", gone, err)
				}
			}
			held, err := lease.AcquireHA(lease.WithTerminationProof(t.Context(), a.Backend.TerminationProofs), fx.Bucket, "instances/shop.example.com", a.Self.Scope.CloudRegion, hafresh.Marker{Lifetime: "life"}, hafresh.Proofs{LocalEligible: func() bool { return true }, OwnerTerminated: func(iid string) (bool, error) { return a.Confirmer.Terminated(t.Context(), iid) }})
			if held != nil {
				defer held.Release(context.Background())
			}
			if mode == "unbound" {
				if err != nil || *describes != 1 {
					t.Fatalf("unbound: err=%v describes=%d", err, *describes)
				}
			} else {
				if err == nil || *describes != 0 {
					t.Errorf("identity %s: err=%v describes=%d", mode, err, *describes)
				}
				for _, request := range fx.Requests() {
					if strings.HasPrefix(request, "PUT ") {
						t.Errorf("refused identity wrote %s", request)
					}
				}
			}
			if observed != 1 {
				t.Errorf("observations=%d", observed)
			}
		})
	}
}
