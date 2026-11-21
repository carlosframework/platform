package activator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

type replicaAdmissionReadStore struct {
	release.Store
	releaseReads atomic.Int64
}

func (s *replicaAdmissionReadStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.Contains(key, "/releases/") || strings.Contains(key, "/channels/") || strings.HasPrefix(key, "releases/") {
		s.releaseReads.Add(1)
	}
	return s.Store.Get(ctx, key)
}

func TestReplicaReconcileMemberWakeVerifiesGeneration(t *testing.T) {
	for _, mode := range []string{"stateless-starts", "stateful-fenced", "legacy-stateful-starts"} {
		stateless := mode == "stateless-starts"
		legacy := mode == "legacy-stateful-starts"
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			r := newWakeRelRig(t)
			coordinator := wireStatelessRig(r)
			store := &replicaAdmissionReadStore{Store: release.NewDirStore(t.TempDir())}
			rec := provision.Record{Schema: 1, Account: "bab", App: "shop", Host: "shop.example.com", Slug: "shop", Channel: "edge", Region: "fleet/pi", CreatedAt: time.Now().UTC(), Hibernate: new(bool)}
			account, _ := json.Marshal(map[string]any{"id": 1, "sqid": rec.Account, "name": "shop", "created_at": rec.CreatedAt})
			if _, err := store.Put(ctx, domains.AccountManifestKey(rec.Account), account, ""); err != nil {
				t.Fatal(err)
			}
			if err := provision.CreateRecord(provision.WithRecordSequence(ctx), store, rec); err != nil {
				t.Fatal(err)
			}
			observed, err := provision.GetRecord(ctx, store, rec.Account, rec.App, rec.Host)
			if err != nil {
				t.Fatal(err)
			}
			rec = *observed
			// The trusted console writer admitted the previous stateless selection.
			// The next selection is verified independently at wake, after projection.
			admitted := &release.Manifest{Schema: 1, App: rec.App, Version: r.good.Version, Kind: "binary", Stateless: true}
			writeCtx, err := provision.WithReplicaAssignmentManifest(ctx, rec, admitted)
			if err != nil {
				t.Fatal(err)
			}
			inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
			if err != nil {
				t.Fatal(err)
			}
			observed, err = provision.SetRecordReplicaAssignment(writeCtx, store, replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}, replicas.Expect{Incarnation: inc, Region: rec.Region, RecordSeq: rec.RecordSeq}, replicas.Assignment{Desired: 2, Boxes: []string{"a", "b"}})
			if err != nil {
				t.Fatal(err)
			}
			rec = *observed
			data, err := os.ReadFile(r.next.StagedPath)
			if err != nil {
				t.Fatal(err)
			}
			platform := runtime.GOOS + "-" + runtime.GOARCH
			m := release.Manifest{Schema: 1, App: rec.App, Version: r.next.Version, Kind: "binary", Stateless: stateless, Artifacts: map[string]release.Artifact{platform: {File: "shop"}}}
			if err := release.Ship(ctx, store, rec.Account, m, map[string][]byte{platform: data}); err != nil {
				t.Fatal(err)
			}
			reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			index := &provision.LifetimeIndex{}
			cfg := provision.ReconcileConfig{Region: rec.Region, FleetBox: "a", DataDir: t.TempDir(), Lifetimes: index}
			store.releaseReads.Store(0)
			if err := provision.Reconcile(ctx, store, reg, cfg); err != nil {
				t.Fatal(err)
			}
			rt, err := reg.Get(rec.Host)
			if err != nil || rt == nil {
				t.Fatalf("member did not reconcile: %+v %v", rt, err)
			}
			if !rt.ValidReplicaProjection() || rt.FleetBoxes != `["a","b"]` || rt.ReplicaIncarnation != inc {
				t.Fatalf("projection: %+v", rt)
			}
			if got := store.releaseReads.Load(); got != 0 {
				t.Fatalf("admission read %d releases", got)
			}

			if legacy {
				id := replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}
				recp, err := provision.SetRecordReplicaAssignment(writeCtx, store, id, replicas.Expect{Incarnation: inc, Region: rec.Region, RecordSeq: rec.RecordSeq, Revision: rec.ReplicaAssignment.Revision}, replicas.Assignment{Revision: rec.ReplicaAssignment.Revision, Desired: 1, Boxes: []string{"a"}, Retiring: []string{"b"}})
				if err != nil {
					t.Fatal(err)
				}
				recp, err = provision.RecordReplicaRetired(ctx, store, id, recp.ReplicaAssignment.Revision, "b")
				if err != nil {
					t.Fatal(err)
				}
				_, err = provision.ClearRecordReplicaAssignment(writeCtx, store, id, replicas.Expect{Incarnation: inc, Region: recp.Region, RecordSeq: recp.RecordSeq, Revision: recp.ReplicaAssignment.Revision})
				if err != nil {
					t.Fatal(err)
				}
				if err := provision.Reconcile(ctx, store, reg, cfg); err != nil {
					t.Fatal(err)
				}
				rt, err = reg.Get(rec.Host)
				if err != nil || rt.FleetBoxes != "" {
					t.Fatalf("legacy projection: %+v %v", rt, err)
				}
			}

			// Keep the production projection; move only its socket into this
			// fixture's scratch directory before asking the real wake service.
			if err := reg.SetInstancePaths(rt.Host, rt.DBPath, rt.Socket, rt.DBPath, filepath.Join(t.TempDir(), "app.sock")); err != nil {
				t.Fatal(err)
			}
			// The pointer installed the build the wake boots (Task 2: a copy
			// never releases a build its row does not name).
			if err := reg.SetVersions(rt.Host, r.next.Version, ""); err != nil {
				t.Fatal(err)
			}
			rt, err = reg.Get(rec.Host)
			if err != nil || rt == nil {
				t.Fatalf("route paths: %v", err)
			}
			r.rt = *rt
			r.a.Routes = reg

			r.b.procs[r.next.Version] = nil
			r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap})
			r.a.StorageDeclaration = func(ctx context.Context, rt registry.Route, id release.StagedIdentity) (bool, string, error) {
				selection, err := release.CanonicalRuntimeSelection(ctx, store, rt.Account, rt.App, id.Version, id.StagedPath, rt.Stateless)
				return selection.Stateless, selection.ManifestDigest, err
			}
			r.a.cfg.ReplicaRecord = func(_ context.Context, rt registry.Route) (RecordFacts, error) {
				current, ok := index.ReplicaRecord(rt.Host)
				if !ok {
					return RecordFacts{}, ErrFenced
				}
				current.ReplicaDeploy = permittedDeploy(coordinator.snapshot())
				return RecordFactsOf(current)
			}
			r.a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "a", Record: func(ctx context.Context, rt registry.Route) (*provision.Record, error) {
				current, err := provision.GetRecord(ctx, store, rt.Account, rt.App, rt.Host)
				if err == nil {
					current.ReplicaDeploy = permittedDeploy(coordinator.snapshot())
				}
				return current, err
			}}
			done, err := r.a.beginRequest(ctx, *rt)
			if err == nil {
				done()
			}
			starts := r.b.started()
			if stateless {
				if err != nil || len(starts) != 1 || !starts[0].Stateless {
					t.Fatalf("stateless wake: %v starts=%+v", err, starts)
				}
			} else if legacy {
				if err != nil || len(starts) != 1 || starts[0].Stateless {
					t.Fatalf("legacy stateful wake: %v starts=%+v", err, starts)
				}
			} else if !errors.Is(err, ErrFenced) || len(starts) != 0 {
				t.Fatalf("stateful wake: %v starts=%+v", err, starts)
			}
			if acquired, restored, _ := r.b.counts(); !legacy && (acquired != 0 || restored != 0) {
				t.Fatalf("set used database path: acquired=%d restored=%d", acquired, restored)
			}
			wantReads := int64(1)
			if stateless {
				wantReads = 2
			} // initial selection and the existing planned-wake recheck
			if store.releaseReads.Load() != wantReads {
				t.Fatalf("wake declaration reads: %d", store.releaseReads.Load())
			}
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer stopCancel()
			r.a.Shutdown(stopCtx)
		})
	}
}
