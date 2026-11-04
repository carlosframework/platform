package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/termfence"
)

func TestTerminationFinalizerPagesThroughWiring(t *testing.T) {
	for _, mode := range []string{"identity", "missing-proof", "invalid-proof", "ec2"} {
		t.Run(mode, func(t *testing.T) {
			t.Cleanup(lease.ProcessStateForTest())
			fx := locktest.NewLockFixture(t)
			a, _, _ := departureArmFixtureBucket(t, fx.Bucket)
			a.Backend.Registry = a.Registry
			a.Backend.DataDir = filepath.Join(t.TempDir(), "data")
			a.Backend.RunDirOverride = filepath.Join(t.TempDir(), "run")
			a.Backend.Control = instancectl.NewClient("/unused/control.sock")
			a.Backend.Cfg.Record = func(context.Context, registry.Route) (activator.RecordFacts, error) {
				return activator.RecordFacts{LifetimeEntry: provision.LifetimeEntry{ID: "life", HA: true}}, nil
			}
			files, err := lease.NewFilesStore(t.Context(), fx.Bucket, a.Self.Scope.CloudRegion)
			if err != nil {
				t.Fatal(err)
			}
			a.Backend.FilesStore = files
			rt := registry.Route{Host: "shop.example.com", Kind: "instance", Account: "bab", App: "shop", Status: "ready", HA: true, Provisioned: true, Hibernate: true, DBPath: provision.NestedDBPath(a.Backend.DataDir, "shop.example.com"), Socket: filepath.Join(a.Backend.RunDirOverride, "instances", provision.InstanceID("shop.example.com"), "app.sock")}
			if err = a.Registry.Upsert(rt); err != nil {
				t.Fatal(err)
			}
			stored, err := a.Registry.Get(rt.Host)
			if err != nil {
				t.Fatal(err)
			}
			rt = *stored
			a.Service = activator.New(a.Backend.Cfg, a.Backend, a.Registry)
			t.Cleanup(func() { a.Service.Shutdown(context.Background()) })
			a.Service.DutyStore = a.Registry
			lease.SetSelf(hafresh.Self{Ref: a.Self.Ref, IID: a.Self.InstanceID, Account: a.Self.Account, Region: a.Self.Scope.CloudRegion})
			if err = lease.SetObligationDir(t.TempDir()); err != nil {
				t.Fatal(err)
			}
			pub, err := hostfiles.Open(t.Context(), files, "instances/"+rt.Host+"/files/0/")
			if err != nil {
				t.Fatal(err)
			}
			if err = hostfiles.StageWake(t.Context(), pub, hostfiles.WakeState{V: 1, Host: rt.Host, NextDue: 9999999999}); err != nil {
				t.Fatal(err)
			}
			if _, err = pub.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			c, lifecycle, err := armHADepartures(t.Context(), a)
			if err != nil {
				t.Fatal(err)
			}
			if err = lifecycle.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			if mode != "ec2" {
				if _, err = c.cfg.Identities.Observe(t.Context(), hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: "dead", Scope: a.Self.Scope}, EdgesKey: "control/edges/dead.json", EdgesETag: "exact"}); err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "identity":
				db, err := sql.Open("sqlite", a.Registry.Path())
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				if _, err = db.Exec(`UPDATE ha_box_identities SET body=json_set(body,'$.Digest','bad')`); err != nil {
					t.Fatal(err)
				}
			case "invalid-proof":
				binding, err := a.Backend.TerminationProofs.Resolve(t.Context(), "dead", "i-1123456789abcdef0")
				if err != nil {
					t.Fatal(err)
				}
				if _, err = files.Put(t.Context(), binding.Key(), []byte(`{}`), ""); err != nil {
					t.Fatal(err)
				}
			}
			a.Confirmer.API = func(context.Context, string) (termfence.EC2, error) {
				if mode == "ec2" {
					return describeInstances(func(context.Context, *ec2.DescribeInstancesInput, ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
						return &ec2.DescribeInstancesOutput{}, nil
					}), nil
				}
				return nil, errors.New("unavailable")
			}
			a.Backend.OwnerTerminated = a.Confirmer.Terminated
			body, _ := json.Marshal(hafresh.Lock{Generation: 5, Owner: hafresh.OwnerFor(hafresh.Self{Ref: "dead", IID: "i-1123456789abcdef0"}, 1, true), ExpiresAt: time.Now().Add(-time.Hour)})
			fx.PutLock("instances/"+rt.Host, body)
			type page struct{ Level, Subject, Body string }
			var pages []page
			armPaging(newAlertSinks("http://example.test/hook", func(_ string, raw []byte) error {
				var p page
				if err := json.Unmarshal(raw, &p); err != nil {
					return err
				}
				pages = append(pages, p)
				return nil
			}, "", nil, &alertCounters{}))
			t.Cleanup(func() { armPaging(nil) })
			held, err := a.Backend.Acquire(t.Context(), rt)
			if held != nil {
				_ = held.Release(t.Context())
			}
			if err == nil {
				t.Fatal("visitor acquired")
			}
			if len(pages) != 0 {
				t.Fatal("visitor paged", pages)
			}
			observed, err := lease.ReadLock(t.Context(), fx.Bucket, "instances/"+rt.Host, a.Self.Scope.CloudRegion)
			if err != nil {
				t.Fatal(err)
			}
			duty, err := a.Registry.LoadDuty(t.Context(), rt.Host, "life")
			if err != nil {
				t.Fatal(err)
			}
			req := activator.Adoption{Departure: "departure-dead", Ref: "dead", IID: "i-1123456789abcdef0", Lifetime: "life", Pair: registry.Pair{Incarnation: rt.Incarnation, ServingSeq: rt.ServingSeq}, Revision: duty.Revision, Observed: observed}
			for range 2 {
				result, err := a.Service.AdoptHost(t.Context(), rt, req)
				if result != activator.Deferred || err == nil {
					t.Fatalf("adoption=%v err=%v", result, err)
				}
			}
			if len(pages) != 1 {
				t.Fatalf("pages=%+v, want one finalizer warning", pages)
			}
			if pages[0].Level != "warning" || !strings.Contains(pages[0].Body, rt.Host) || !strings.Contains(pages[0].Subject, "dead") {
				t.Fatalf("page=%+v", pages[0])
			}
			for _, request := range fx.Requests() {
				if request == "PUT instances/"+rt.Host+"/lock.json" {
					t.Fatal("refused finalizer wrote lock")
				}
			}
		})
	}
}
