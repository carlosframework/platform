package host

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// doorCall is one request the fake console door saw.
type doorCall struct {
	method, path, auth, tunnel, ctype string
	body                              map[string]any
}

// fakeSeedDoor is a console seeds door answering every call with code, and
// with the console's version header unless bare.
type fakeSeedDoor struct {
	mu    sync.Mutex
	calls []doorCall
	code  int
	bare  bool
}

func (f *fakeSeedDoor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.mu.Lock()
	f.calls = append(f.calls, doorCall{r.Method, r.URL.EscapedPath(), r.Header.Get("Authorization"),
		r.Header.Get("Carlos-Tunnel-Name"), r.Header.Get("Content-Type"), body})
	code, bare := f.code, f.bare
	f.mu.Unlock()
	if !bare {
		w.Header().Set("X-Carlos-Version", "v9.9.9")
	}
	w.WriteHeader(code)
}

func (f *fakeSeedDoor) seen() []doorCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]doorCall(nil), f.calls...)
}

func newFakeSeedDoor(t *testing.T, code int) (*fakeSeedDoor, fleetSeedDoor) {
	t.Helper()
	f := &fakeSeedDoor{code: code}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, fleetSeedDoor{base: srv.URL + "/", fleet: "pi", box: "box-a", token: "box-a-token", client: srv.Client()}
}

func testSeedID(t *testing.T) string {
	t.Helper()
	id, err := seeds.NewID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// The fleet reader streams the fleet snapshot key in the deployment store,
// the one the console wrote (design §3.3), and nothing else: not the region
// key for the same seed, and no key at all for an input that is not one.
func TestFleetSeedObjectsOpensFleetKey(t *testing.T) {
	ctx := context.Background()
	deploy := release.NewDirStore(t.TempDir())
	sqid, host, id := domains.Sqid(2), "shop-1.example.com", testSeedID(t)
	if _, err := deploy.Put(ctx, seeds.FleetSnapshotKey(sqid, "shop", host, id), []byte("fleet db"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := deploy.Put(ctx, seeds.SnapshotKey(host, id), []byte("region db"), ""); err != nil {
		t.Fatal(err)
	}
	o := fleetSeedObjects{deploy}
	rc, err := o.Open(ctx, sqid, "shop", host, id)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "fleet db" {
		t.Fatalf("read %q, want the fleet snapshot", got)
	}
	for name, args := range map[string][4]string{
		"another app":     {sqid, "blog", host, id},
		"a bad account":   {"../x", "shop", host, id},
		"a bad app":       {sqid, "", host, id},
		"a bad host":      {sqid, "shop", "../x", id},
		"a bad seed id":   {sqid, "shop", host, "nope"},
		"another account": {domains.Sqid(3), "shop", host, id},
	} {
		if rc, err := o.Open(ctx, args[0], args[1], args[2], args[3]); err == nil {
			rc.Close()
			t.Errorf("%s: opened a snapshot", name)
		}
	}
	if _, err := (fleetSeedObjects{noOpenerStore{deploy}}).Open(ctx, sqid, "shop", host, id); err == nil {
		t.Error("a store that cannot stream was read")
	}
}

// noOpenerStore hides DirStore's Open.
type noOpenerStore struct{ release.Store }

// The door client speaks the replica doors' authentication and the seeds
// door's body (plan Task 15): the bearer token, the channel name, and only
// the fields the op carries.
func TestFleetSeedDoorHeadersAndBody(t *testing.T) {
	ctx := context.Background()
	f, d := newFakeSeedDoor(t, http.StatusOK)
	sqid, host, id := domains.Sqid(2), "shop-1.example.com", testSeedID(t)
	for _, c := range []struct{ op, code, held string }{
		{provision.FleetSeedPlaced, "", ""},
		{provision.FleetSeedFailed, provision.SeedCodeNotADatabase, ""},
		{provision.FleetSeedFailed, provision.SeedCodeCopyInStorage, provision.SeedHeldBoth},
		{provision.FleetSeedRolledBack, "", ""},
	} {
		if err := d.report(ctx, sqid, "shop", host, id, c.op, c.code, c.held); err != nil {
			t.Fatalf("%s: %v", c.op, err)
		}
	}
	calls := f.seen()
	if len(calls) != 4 {
		t.Fatalf("%d calls, want 4", len(calls))
	}
	wantBodies := []map[string]any{
		{"id": id},
		{"id": id, "code": "not-a-database"},
		{"id": id, "code": "copy-in-storage", "held": "both"},
		{"id": id},
	}
	for i, op := range []string{"placed", "failed", "failed", "rolledback"} {
		c := calls[i]
		if c.method != http.MethodPost || c.path != "/api/fleet/seeds/"+sqid+"/shop/"+host+"/"+op {
			t.Errorf("call %d = %s %s", i, c.method, c.path)
		}
		if c.auth != "Bearer box-a-token" || c.tunnel != "pi/box-a" || c.ctype != "application/json" {
			t.Errorf("call %d headers: auth %q tunnel %q type %q", i, c.auth, c.tunnel, c.ctype)
		}
		if len(c.body) != len(wantBodies[i]) {
			t.Errorf("call %d body = %v, want %v", i, c.body, wantBodies[i])
		}
		for k, v := range wantBodies[i] {
			if c.body[k] != v {
				t.Errorf("call %d body = %v, want %v", i, c.body, wantBodies[i])
			}
		}
	}

	// Nothing a caller supplies outside the door's vocabulary is sent.
	for name, a := range map[string][7]string{
		"an unknown op":                {sqid, "shop", host, id, "deleted", "", ""},
		"a code on placed":             {sqid, "shop", host, id, "placed", "mismatch", ""},
		"failed with no code":          {sqid, "shop", host, id, "failed", "", ""},
		"an unknown code":              {sqid, "shop", host, id, "failed", "Disk full", ""},
		"held without copy-in-storage": {sqid, "shop", host, id, "failed", "mismatch", "replica"},
		"copy-in-storage without held": {sqid, "shop", host, id, "failed", "copy-in-storage", ""},
		"an unknown held":              {sqid, "shop", host, id, "failed", "copy-in-storage", "elsewhere"},
		"a bad host":                   {sqid, "shop", "../x", id, "placed", "", ""},
		"a bad seed id":                {sqid, "shop", host, "nope", "placed", "", ""},
		"a bad account":                {"a/b", "shop", host, id, "placed", "", ""},
		"a bad app":                    {sqid, "Shop/..", host, id, "placed", "", ""},
	} {
		if err := d.report(ctx, a[0], a[1], a[2], a[3], a[4], a[5], a[6]); err == nil {
			t.Errorf("%s: sent", name)
		}
	}
	if n := len(f.seen()); n != 4 {
		t.Errorf("%d calls after the refusals, want 4", n)
	}
}

// 409 is the console's record saying otherwise: logged, answered with
// provision.ErrFleetSeedNotAccepted so no caller takes it for the
// transition applied, and not asked again by the client; the next pass
// decides from the record.
// Every other answer that is not the console's 200 is an error the caller
// retries.
func TestFleetSeedDoor409IsNotRetried(t *testing.T) {
	ctx := context.Background()
	sqid, host, id := domains.Sqid(2), "shop-1.example.com", testSeedID(t)
	f, d := newFakeSeedDoor(t, http.StatusConflict)
	logs := captureLog(t)
	if err := d.report(ctx, sqid, "shop", host, id, provision.FleetSeedRolledBack, "", ""); !errors.Is(err, provision.ErrFleetSeedNotAccepted) {
		t.Fatalf("409 = %v, want ErrFleetSeedNotAccepted", err)
	}
	if n := len(f.seen()); n != 1 {
		t.Fatalf("%d calls on a 409, want 1", n)
	}
	if !strings.Contains(logs(), "409") {
		t.Errorf("the 409 was not logged: %q", logs())
	}

	for _, code := range []int{http.StatusNotFound, http.StatusBadRequest, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusTooManyRequests} {
		f, d := newFakeSeedDoor(t, code)
		if err := d.report(ctx, sqid, "shop", host, id, provision.FleetSeedPlaced, "", ""); err == nil {
			t.Errorf("HTTP %d = nil, want an error to retry", code)
		}
		if n := len(f.seen()); n != 1 {
			t.Errorf("HTTP %d: %d calls, want 1", code, n)
		}
	}
	// A 200 or a 409 that is not the console's (no version header: the hub,
	// or something in front of it) is not an answer.
	for _, code := range []int{http.StatusOK, http.StatusConflict} {
		f, d := newFakeSeedDoor(t, code)
		f.bare = true
		if err := d.report(ctx, sqid, "shop", host, id, provision.FleetSeedPlaced, "", ""); err == nil {
			t.Errorf("a bare %d = nil, want an error", code)
		}
	}
	unreachable := fleetSeedDoor{base: "http://127.0.0.1:1", fleet: "pi", box: "box-a", token: "t", client: &http.Client{}}
	if err := unreachable.report(ctx, sqid, "shop", host, id, provision.FleetSeedPlaced, "", ""); err == nil {
		t.Error("an unreachable console = nil, want an error")
	}
}

// fleetEnv is a fleet box's environment: CARLOS_FLEET, its box label and
// the tunnel the door is reached through.
func fleetEnv(url string) func(string) string {
	env := map[string]string{"CARLOS_FLEET": "pi", "CARLOS_FLEET_BOX": "box-a", "CARLOS_TUNNEL_URL": url, "CARLOS_TUNNEL_TOKEN": "box-a-token"}
	return func(k string) string { return env[k] }
}

// On a fleet box the seed hooks are the door's (design §3.5): the fleet
// reader, placed and failed to the console, the provision pass's fleet
// hooks, and a replica delete that refuses. Off a fleet they are today's.
func TestWireSeedPlacementFleetUsesDoor(t *testing.T) {
	ctx := context.Background()
	data, deploy := release.NewDirStore(t.TempDir()), release.NewDirStore(t.TempDir())
	reg := restartTestRegistry(t)
	sqid, host, id := domains.Sqid(2), "shop-1.example.com", testSeedID(t)
	box := func(getenv func(string) string) seedBox {
		return seedBox{Fence: &fakeFence{gens: map[string]uint64{}}, Prefix: "instances", Swept: func() bool { return true },
			NextFenceGen: fenceGenerations(reg), Getenv: getenv}
	}

	t.Run("fleet", func(t *testing.T) {
		resetArmedSeedHooks(t)
		f := &fakeSeedDoor{code: http.StatusOK}
		srv := httptest.NewServer(f)
		defer srv.Close()
		eb := &activator.ExecBackend{ServedPools: testSharedPoolEvidence, NestedOK: func() error { return nil }}
		wireSeedPlacement(eb, false, storeOpener(data), storeOpener(deploy), box(fleetEnv(srv.URL)))
		if !eb.CustomerFleet {
			t.Fatal("CustomerFleet not set on a fleet box")
		}
		if o, ok := eb.Seeds.(fleetSeedObjects); !ok || o.s != release.Store(deploy) {
			t.Fatalf("Seeds = %#v, want the fleet reader on the deployment store", eb.Seeds)
		}
		if eb.OnSeedPlaced == nil || eb.OnSeedFailed == nil {
			t.Fatal("the door's placed and failed hooks are not wired")
		}
		if err := eb.OnSeedPlaced(ctx, sqid, "shop", host, id); err != nil {
			t.Fatal(err)
		}
		if err := eb.OnSeedFailed(ctx, sqid, "shop", host, id, provision.SeedCodeMismatch); err != nil {
			t.Fatal(err)
		}
		h := armedSeedHooks.Load()
		if h == nil || h.Fleet == nil || h.Fleet.Report == nil || h.Fleet.ListPrefix == nil || h.Fleet.ReplicaPrefix != "instances" {
			t.Fatalf("fleet hooks = %+v", h)
		}
		if err := h.Fleet.Report(ctx, sqid, "shop", host, id, provision.FleetSeedFailed, provision.SeedCodeCopyInStorage, provision.SeedHeldReplica); err != nil {
			t.Fatal(err)
		}
		calls := f.seen()
		wantOps := []string{"placed", "failed", "failed"}
		if len(calls) != len(wantOps) {
			t.Fatalf("%d door calls, want %d", len(calls), len(wantOps))
		}
		for i, op := range wantOps {
			if !strings.HasSuffix(calls[i].path, "/"+host+"/"+op) || calls[i].tunnel != "pi/box-a" {
				t.Errorf("call %d = %s from %s, want %s", i, calls[i].path, calls[i].tunnel, op)
			}
		}
		if calls[1].body["code"] != "mismatch" || calls[2].body["held"] != "replica" {
			t.Errorf("failed bodies = %v, %v", calls[1].body, calls[2].body)
		}

		// ListPrefix is the fleet's own bucket, listed whole.
		replica := activator.HibernatePrefix("instances", host) + "/generations/g/x.ltx"
		if _, err := data.Put(ctx, replica, []byte("x"), ""); err != nil {
			t.Fatal(err)
		}
		if keys, err := h.Fleet.ListPrefix(ctx, provision.FleetSeedReplicaPrefix("instances", host)); err != nil || len(keys) != 1 || keys[0] != replica {
			t.Fatalf("ListPrefix = %v, %v", keys, err)
		}
		// The rollback's replica delete stays wired, so the rollback's hooks
		// are whole, and refuses: a fleet box never deletes a replica for a
		// seed (design §3.6).
		if h.DeleteReplica == nil {
			t.Fatal("DeleteReplica is nil: no rollback is armed")
		}
		if err := h.DeleteReplica(ctx, host); err == nil {
			t.Error("DeleteReplica succeeded on a fleet box")
		}
		if _, _, err := data.Get(ctx, replica); err != nil {
			t.Errorf("the refused DeleteReplica removed the replica: %v", err)
		}
		if h.FenceForRollback == nil || h.LiftFence == nil || h.RemoveLocal == nil || h.NextFenceGen == nil {
			t.Error("the rollback's box hooks are not wired on a fleet box")
		}
	})

	// The wake's two reports take a 409 as done; the rollback's hook is
	// handed the answer.
	t.Run("fleet, the record says otherwise", func(t *testing.T) {
		resetArmedSeedHooks(t)
		srv := httptest.NewServer(&fakeSeedDoor{code: http.StatusConflict})
		defer srv.Close()
		eb := &activator.ExecBackend{ServedPools: testSharedPoolEvidence, NestedOK: func() error { return nil }}
		wireSeedPlacement(eb, false, storeOpener(data), storeOpener(deploy), box(fleetEnv(srv.URL)))
		if err := eb.OnSeedPlaced(ctx, sqid, "shop", host, id); err != nil {
			t.Fatalf("placed on a 409 = %v, want nil", err)
		}
		if err := eb.OnSeedFailed(ctx, sqid, "shop", host, id, provision.SeedCodeMismatch); err != nil {
			t.Fatalf("failed on a 409 = %v, want nil", err)
		}
		h := armedSeedHooks.Load()
		if err := h.Fleet.Report(ctx, sqid, "shop", host, id, provision.FleetSeedRolledBack, "", ""); !errors.Is(err, provision.ErrFleetSeedNotAccepted) {
			t.Fatalf("the rollback's report on a 409 = %v, want ErrFleetSeedNotAccepted", err)
		}
	})

	t.Run("not a fleet", func(t *testing.T) {
		resetArmedSeedHooks(t)
		eb := &activator.ExecBackend{ServedPools: testSharedPoolEvidence, NestedOK: func() error { return nil }}
		wireSeedPlacement(eb, false, storeOpener(data), storeOpener(deploy), box(func(string) string { return "" }))
		if eb.CustomerFleet || eb.OnSeedFailed != nil {
			t.Fatalf("CustomerFleet %v, OnSeedFailed set %v off a fleet", eb.CustomerFleet, eb.OnSeedFailed != nil)
		}
		if _, ok := eb.Seeds.(storeSeedObjects); !ok || eb.OnSeedPlaced == nil {
			t.Fatalf("Seeds = %#v, want the region reader", eb.Seeds)
		}
		h := armedSeedHooks.Load()
		if h == nil || h.Fleet != nil || h.DeleteReplica == nil {
			t.Fatalf("hooks = %+v, want today's", h)
		}
	})

	// A box that says it is on a fleet but cannot say which box it is, or
	// cannot reach the door, places no seed: there is nobody to report to.
	for name, getenv := range map[string]func(string) string{
		"no box label": func(k string) string {
			if k == "CARLOS_FLEET" {
				return "pi"
			}
			return ""
		},
		"no tunnel": func(k string) string {
			if k == "CARLOS_TUNNEL_URL" {
				return ""
			}
			return fleetEnv("http://127.0.0.1:1")(k)
		},
	} {
		t.Run(name, func(t *testing.T) {
			resetArmedSeedHooks(t)
			eb := &activator.ExecBackend{ServedPools: testSharedPoolEvidence, NestedOK: func() error { return nil }}
			wireSeedPlacement(eb, false, storeOpener(data), storeOpener(deploy), box(getenv))
			if eb.Seeds != nil || eb.OnSeedPlaced != nil || eb.OnSeedFailed != nil || armedSeedHooks.Load() != nil {
				t.Fatal("seed placement armed on a fleet box with no door")
			}
			// Still a fleet box: the fleet rules hold, and the placement
			// fails at the missing reader. Never a region box's rules.
			if !eb.CustomerFleet {
				t.Fatal("CustomerFleet cleared on a fleet box whose door did not wire")
			}
		})
	}
}
