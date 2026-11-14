package host

// #966: a bucketless fleet box speaks the hub's store door, whose ACL admits
// writes only under fleets/<own fleet>/** and lists no platform-root
// status/boxes/. These pin the two client fixes: a config ack goes into the
// fleet's own corner, and the alias pass does not issue the refused
// snapshot list (it still reports incomplete, ruling 966-b).

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/release"
)

// TestDoorBackedConfigAckLandsInTheFleetCorner: the ack configAckFunc and
// configAckWriter write on a door box goes on the wire as
// fleets/<fleet>/control/config-ack/<label>/<host>.json, the one place the
// door's write ACL admits it; a bucket-backed box (platform or fleet) still
// writes the platform-root key.
func TestDoorBackedConfigAckLandsInTheFleetCorner(t *testing.T) {
	ctx := context.Background()
	const want = "/store/o/fleets/pi/control/config-ack/pi-box/a.example.com.json"

	for _, c := range []struct {
		name  string
		write func(release.Store)
	}{
		{"configAckFunc", func(s release.Store) {
			configAckFunc(ctx, s, "agent")(appconfig.ConfigAck{Host: "a.example.com", Shape: "unit"})
		}},
		{"configAckWriter", func(s release.Store) {
			configAckWriter(s, "agent")(ctx, appconfig.ConfigAck{Host: "a.example.com", Shape: "unit"})
		}},
	} {
		t.Run("door/"+c.name, func(t *testing.T) {
			door := newDoorFake(t)
			for k, v := range fleetDoorEnv(door.url) {
				t.Setenv(k, v)
			}
			t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
			t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
			store, err := openDeployStoreEnv(ctx, os.Getenv)
			if err != nil {
				t.Fatalf("openDeployStoreEnv: %v", err)
			}
			c.write(store)
			hits := door.seen()
			if len(hits) == 0 {
				t.Fatal("door saw no request")
			}
			for _, h := range hits {
				if h.Path != want {
					t.Fatalf("door saw %s %s, want every ack request at %s", h.Method, h.Path, want)
				}
			}
		})
	}

	t.Run("bucket-backed boxes keep the root key", func(t *testing.T) {
		for _, fleet := range []string{"", "pi"} {
			dir := t.TempDir()
			t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
			t.Setenv("CARLOS_DEPLOYMENT_DIR", dir)
			t.Setenv("CARLOS_FLEET", fleet)
			t.Setenv("CARLOS_FLEET_BOX", "pi-box")
			store, err := openDeployStoreEnv(ctx, os.Getenv)
			if err != nil {
				t.Fatalf("openDeployStoreEnv: %v", err)
			}
			configAckFunc(ctx, store, "agent")(appconfig.ConfigAck{Host: "a.example.com", Shape: "unit"})
			key := appconfig.ConfigAckKey(BoxLabel(), "a.example.com")
			if _, _, err := store.Get(ctx, key); err != nil {
				t.Fatalf("fleet %q: root ack %s: %v", fleet, key, err)
			}
			if keys, _ := store.List(ctx, "fleets/"); len(keys) != 0 {
				t.Fatalf("fleet %q: a bucket-backed box wrote under fleets/: %v", fleet, keys)
			}
		}
	})
}

// listLog is a DirStore that records every List and ListMod prefix. With
// door set it refuses a status/boxes/ listing the way the store door does.
type listLog struct {
	*release.DirStore
	door  bool
	mu    sync.Mutex
	lists []string
}

func (s *listLog) record(prefix string) error {
	s.mu.Lock()
	s.lists = append(s.lists, prefix)
	s.mu.Unlock()
	if s.door && strings.HasPrefix(prefix, "status/boxes/") {
		return errors.New("fleetapi: list status/boxes/: unexpected status 404: 404 page not found")
	}
	return nil
}

func (s *listLog) List(ctx context.Context, prefix string) ([]string, error) {
	if err := s.record(prefix); err != nil {
		return nil, err
	}
	return s.DirStore.List(ctx, prefix)
}

// ListMod is recorded too: status.LoadBoxesComplete prefers it.
func (s *listLog) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	if err := s.record(prefix); err != nil {
		return nil, err
	}
	return s.DirStore.ListMod(ctx, prefix)
}

func (s *listLog) listed(prefix string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.lists {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// TestDoorAliasPassSkipsTheSnapshotList: on a door box the alias pass issues
// no status/boxes/ list (the door refuses it, and it would read other
// tenants' snapshots if it did not) and logs no snapshot failure, but still
// reports incomplete, exactly as the failed list did. A bucket box still
// folds and, on a healthy store, reports complete.
func TestDoorAliasPassSkipsTheSnapshotList(t *testing.T) {
	aliasClaimCache.Reset()
	oldAuthority := boxAssetAuthority
	boxAssetAuthority = newAssetAuthority(nil)
	t.Cleanup(func() {
		aliasClaimCache.Reset()
		boxAssetAuthority = oldAuthority
	})
	t.Setenv("CARLOS_REGION_HA", "")
	ctx := context.Background()

	t.Run("door box", func(t *testing.T) {
		for k, v := range fleetDoorEnv("https://t.example.com") {
			t.Setenv(k, v)
		}
		t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
		t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
		store := &listLog{DirStore: release.NewDirStore(t.TempDir()), door: true}
		logs := captureLog(t)
		ok, err := aliasPassReportingComplete(ctx, store, edgesTestRegistry(t), &aliasClaimCache, boxAssetAuthority, "", false)
		if err != nil {
			t.Fatalf("alias pass: %v", err)
		}
		if store.listed("status/boxes/") {
			t.Fatalf("a door box listed status/boxes/ (lists %v)", store.lists)
		}
		if ok {
			t.Fatal("a door box's alias pass reported complete; ruling 966-b keeps it incomplete")
		}
		if got := logs(); strings.Contains(got, "could not load box snapshots") {
			t.Fatalf("log = %q, want no snapshot failure line", got)
		}
	})

	t.Run("bucket box", func(t *testing.T) {
		t.Setenv("CARLOS_FLEET", "")
		t.Setenv("CARLOS_DEPLOYMENT_DIR", t.TempDir())
		store := &listLog{DirStore: release.NewDirStore(t.TempDir())}
		ok, err := aliasPassReportingComplete(ctx, store, edgesTestRegistry(t), &aliasClaimCache, boxAssetAuthority, "", false)
		if err != nil || !ok {
			t.Fatalf("alias pass: complete=%v err=%v", ok, err)
		}
		if !store.listed("status/boxes/") {
			t.Fatalf("a bucket box did not fold the snapshots (lists %v)", store.lists)
		}
	})
}

// TestDoorRootAckReadsNothingFromTheFleetCorner (#966 census): the root
// adopt pass's ack writer (configAckRootFunc) on a door box sends only a
// DELETE and a PUT for the fleet-corner key, never a GET: any box of the
// fleet can write that key, and root must not query it. A bucket box's root
// ack is the read-then-CAS write it always was, at the root key.
func TestDoorRootAckReadsNothingFromTheFleetCorner(t *testing.T) {
	ctx := context.Background()
	door := newDoorFake(t)
	for k, v := range fleetDoorEnv(door.url) {
		t.Setenv(k, v)
	}
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
	store, err := openDeployStoreEnv(ctx, os.Getenv)
	if err != nil {
		t.Fatalf("openDeployStoreEnv: %v", err)
	}
	configAckRootFunc(ctx, store)(appconfig.ConfigAck{Host: "a.example.com", Shape: "unit"})
	const want = "/store/o/fleets/pi/control/config-ack/pi-box/a.example.com.json"
	put := false
	for _, h := range door.seen() {
		if h.Method != "DELETE" && h.Method != "PUT" {
			t.Fatalf("root sent %s %s, want only DELETE and PUT", h.Method, h.Path)
		}
		if h.Path != want {
			t.Fatalf("root sent %s %s, want %s", h.Method, h.Path, want)
		}
		put = put || h.Method == "PUT"
	}
	if !put {
		t.Fatalf("root sent no PUT: %+v", door.seen())
	}

	t.Run("bucket box", func(t *testing.T) {
		t.Setenv("CARLOS_FLEET", "")
		t.Setenv("CARLOS_DEPLOYMENT_DIR", t.TempDir())
		store, err := openDeployStoreEnv(ctx, os.Getenv)
		if err != nil {
			t.Fatal(err)
		}
		f := configAckRootFunc(ctx, store)
		f(appconfig.ConfigAck{Host: "a.example.com", Shape: "unit"})
		f(appconfig.ConfigAck{Host: "a.example.com", Shape: "unit", Restarted: true})
		body, _, err := store.Get(ctx, appconfig.ConfigAckKey(BoxLabel(), "a.example.com"))
		if err != nil || !strings.Contains(string(body), `"restarted":true`) {
			t.Fatalf("root ack = %s, %v; want the rewritten root key", body, err)
		}
	})
}
