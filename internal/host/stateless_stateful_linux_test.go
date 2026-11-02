package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type statefulDeclarationStore struct {
	release.Store
	gets int
}

func (s *statefulDeclarationStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.gets++
	return s.Store.Get(ctx, key)
}

func TestStatelessStatefulRealDeclarationRecoveryAndConfigSwap(t *testing.T) {
	prev := activator.GenerationsEnabled()
	activator.SetGenerations(true)
	defer activator.SetGenerations(prev)
	_, _, reg := testBuildStates(t)
	path := filepath.Join(t.TempDir(), "app")
	const size = 16 << 20
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0755); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2100 * time.Millisecond)
	digest, err := release.FileSHA256Cached(path)
	if err != nil {
		t.Fatal(err)
	}
	id := release.StagedIdentity{Version: "v1", StagedPath: path, Digest: digest}
	if err := reg.SetGoodBuild(astraHost, registry.GoodBuild{}, registry.GoodBuild{Version: id.Version, Digest: id.Digest}); err != nil {
		t.Fatal(err)
	}
	be := &statefulDeclarationBackend{plannedBackend: &plannedBackend{socket: healthySocket(t), live: id.Version}}
	svc := activator.New(activator.Config{Bucket: "hib", Idle: time.Hour}, be, reg)
	defer svc.Shutdown(context.Background())
	svc.Planner = func(context.Context, registry.Route) activator.WakePlan {
		return activator.WakePlan{Boot: id, Mode: activator.ModeOverlap}
	}
	store := &statefulDeclarationStore{Store: release.NewDirStore(t.TempDir())}
	svc.StorageDeclaration = storageDeclaration(func(context.Context) (release.Store, error) { return store, nil })
	readBytes := func() uint64 {
		raw, err := os.ReadFile("/proc/self/io")
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "rchar:") {
				var n uint64
				if _, err := fmt.Sscanf(line, "rchar: %d", &n); err != nil {
					t.Fatal(err)
				}
				return n
			}
		}
		t.Fatal("no read count")
		return 0
	}
	for _, operation := range []string{"recovery", "config"} {
		before := readBytes()
		be.beforeAcquire = func() {
			if read := readBytes() - before; read >= size {
				t.Errorf("pre-lease artifact read: %d", read)
			}
		}
		if operation == "recovery" {
			if rec := serve(t, svc, reg); rec.Code != http.StatusOK {
				t.Fatalf("wake: %d %s", rec.Code, rec.Body.String())
			}
		} else {
			result := svc.Swap(context.Background(), activator.Attempt{Host: astraHost, Cause: activator.CauseConfig, Build: id.Version, StagedPath: id.StagedPath, Digest: id.Digest, Mode: activator.ModeOverlap, SchedRev: 1}, func(string) uint64 { return 1 })
			if result.Outcome != activator.SwapDone {
				t.Fatalf("swap: %+v", result)
			}
		}
		read := readBytes() - before
		if store.gets != 0 || read >= 2*size {
			t.Fatalf("%s: GETs=%d read=%d; want no GET or added artifact hash", operation, store.gets, read)
		}
		t.Logf("%s: zero GETs, %d bytes read (one baseline pre-exec hash of %d bytes)", operation, read, size)
	}
}

type statefulDeclarationBackend struct {
	*plannedBackend
	beforeAcquire func()
}

func (b *statefulDeclarationBackend) Acquire(ctx context.Context, rt registry.Route) (activator.Lease, error) {
	if b.beforeAcquire != nil {
		b.beforeAcquire()
	}
	return b.plannedBackend.Acquire(ctx, rt)
}

func TestStatelessStatefulUnplannedRealDeclarationNoGETs(t *testing.T) {
	prev := activator.GenerationsEnabled()
	activator.SetGenerations(false)
	defer activator.SetGenerations(prev)
	for _, canonical := range []string{"missing", "unreadable", "no-box-artifact", "stateful"} {
		t.Run(canonical, func(t *testing.T) {
			_, _, reg := testBuildStates(t)
			defer reg.Close()
			id := plannedStaged(t, t.TempDir(), "v1")
			base := release.NewDirStore(t.TempDir())
			platform := runtime.GOOS + "-" + runtime.GOARCH
			m := release.Manifest{Schema: 1, App: "km", Version: id.Version, Kind: "binary", Artifacts: map[string]release.Artifact{platform: {File: "km", SHA256: id.Digest}}}
			if canonical == "no-box-artifact" {
				m.Artifacts = nil
			}
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			if canonical != "missing" {
				if _, err := base.Put(t.Context(), release.ManifestKey(release.OpsAccount, m.App, m.Version), raw, ""); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(id.StagedPath+".manifest.json", raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			store := &unplannedDeclarationStore{statefulDeclarationStore: statefulDeclarationStore{Store: base}, unreadable: canonical == "unreadable"}
			for wake := 0; wake < 3; wake++ {
				rt, err := reg.Get(astraHost)
				if err != nil || rt == nil {
					t.Fatalf("route: %v", err)
				}
				if rt.Stateless || rt.GoodVersion != "" || rt.GoodDigest != "" {
					t.Fatalf("not an unknown stateful wake: %+v", rt)
				}
				be := &unplannedDeclarationBackend{plannedBackend: &plannedBackend{socket: healthySocket(t), live: id.Version}, id: id}
				svc := activator.New(activator.Config{Bucket: "hib", Idle: time.Hour}, be, reg)
				svc.StorageDeclaration = storageDeclaration(func(context.Context) (release.Store, error) { return store, nil })
				if svc.Planner != nil {
					t.Fatal("unexpected planner")
				}
				response := serve(t, svc, reg)
				svc.Shutdown(context.Background())
				if response.Code != http.StatusOK {
					t.Fatalf("wake %d: %d %s", wake, response.Code, response.Body.String())
				}
				if len(be.builds()) != 1 || be.builds()[0] != id.Version {
					t.Fatalf("wake %d did not start selected build", wake)
				}
			}
			if store.gets != 0 {
				t.Fatalf("three unplanned stateful wakes: GETs=%d, want 0", store.gets)
			}
		})
	}
}

type unplannedDeclarationStore struct {
	statefulDeclarationStore
	unreadable bool
}

func (s *unplannedDeclarationStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.unreadable {
		s.gets++
		return nil, "", errors.New("store unavailable")
	}
	return s.statefulDeclarationStore.Get(ctx, key)
}

type unplannedDeclarationBackend struct {
	*plannedBackend
	id release.StagedIdentity
}

func (b *unplannedDeclarationBackend) LiveIdentity(context.Context, registry.Route) (release.StagedIdentity, error) {
	return b.id, nil
}
func (b *unplannedDeclarationBackend) StartGenExe(ctx context.Context, rt registry.Route, n uint64, _ bool, id release.StagedIdentity) (activator.Proc, activator.Gen, error) {
	g, p, err := b.StartStaged(ctx, rt, activator.Gen{N: n, Build: id.Version, StagedPath: id.StagedPath, Digest: id.Digest})
	return p, g, err
}
