package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func testRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	t.Cleanup(func() { reg.Close() })
	return reg
}

// --- WriteFleetBinding --------------------------------------------------------

func TestWriteFleetBindingRoundTrips(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	b := FleetBinding{Host: "one.example.com", Fleet: "pi", Box: "amber-gliding", BoundAt: 1700000000}

	if err := WriteFleetBinding(ctx, s, b); err != nil {
		t.Fatalf("WriteFleetBinding: %v", err)
	}

	body, _, err := s.Get(ctx, "fleets/pi/bindings/one.example.com.json")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	var got FleetBinding
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got != b {
		t.Fatalf("round-tripped binding = %+v, want %+v", got, b)
	}
}

// A box republishes to the SAME key on every wake and once more at agent
// startup — a bare create-only Put would fail every write after the first
// with ErrCASConflict, which is exactly the bug the read-etag-then-Put dance
// (mirroring status.WriteBox) exists to avoid.
func TestWriteFleetBindingOverwritesExistingKey(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	first := FleetBinding{Host: "one.example.com", Fleet: "pi", Box: "amber-gliding", BoundAt: 100}
	second := FleetBinding{Host: "one.example.com", Fleet: "pi", Box: "amber-gliding", BoundAt: 200}

	if err := WriteFleetBinding(ctx, s, first); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := WriteFleetBinding(ctx, s, second); err != nil {
		t.Fatalf("second write (must replace, not conflict): %v", err)
	}

	body, _, err := s.Get(ctx, "fleets/pi/bindings/one.example.com.json")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	var got FleetBinding
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.BoundAt != 200 {
		t.Fatalf("BoundAt = %d, want the second write's 200", got.BoundAt)
	}
}

// --- ReconcileFleetBindings ---------------------------------------------------

func TestReconcileFleetBindingsStampsMatchingRoute(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := testRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "one.example.com", Kind: "instance"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := WriteFleetBinding(ctx, s, FleetBinding{
		Host: "one.example.com", Fleet: "pi", Box: "amber-gliding", BoundAt: 1000,
	}); err != nil {
		t.Fatalf("WriteFleetBinding: %v", err)
	}

	if err := ReconcileFleetBindings(ctx, s, reg); err != nil {
		t.Fatalf("ReconcileFleetBindings: %v", err)
	}

	rt, err := reg.Get("one.example.com")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if rt.FleetBox != "amber-gliding" {
		t.Fatalf("FleetBox = %q, want amber-gliding", rt.FleetBox)
	}
}

// A route with no published binding at all — a non-fleet route, or a fleet
// route this platform box hasn't heard from yet — must be left completely
// alone: ReconcileFleetBindings only ever calls SetFleetBox for a host it
// found a binding for.
func TestReconcileFleetBindingsLeavesNonFleetRoutesAlone(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := testRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "static.example.com", Kind: "static"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	if err := ReconcileFleetBindings(ctx, s, reg); err != nil {
		t.Fatalf("ReconcileFleetBindings: %v", err)
	}

	rt, err := reg.Get("static.example.com")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if rt.FleetBox != "" {
		t.Fatalf("FleetBox = %q, want empty (untouched)", rt.FleetBox)
	}
}

// Two different fleets both naming the same host (a bare hostname collision
// the bucket layer itself never prevents) must resolve to the binding with
// the greater BoundAt, regardless of listing/iteration order — writing the
// OLDER one last (over a map, whose iteration order Go deliberately
// randomizes) is what actually exercises the "compare, don't just take the
// latest write" logic rather than an accidental last-one-wins.
func TestReconcileFleetBindingsPrefersNewestBoundAt(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := testRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "shared.example.com", Kind: "instance"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := WriteFleetBinding(ctx, s, FleetBinding{
		Host: "shared.example.com", Fleet: "pi", Box: "old-box", BoundAt: 500,
	}); err != nil {
		t.Fatalf("write pi binding: %v", err)
	}
	if err := WriteFleetBinding(ctx, s, FleetBinding{
		Host: "shared.example.com", Fleet: "eleven", Box: "new-box", BoundAt: 900,
	}); err != nil {
		t.Fatalf("write eleven binding: %v", err)
	}

	if err := ReconcileFleetBindings(ctx, s, reg); err != nil {
		t.Fatalf("ReconcileFleetBindings: %v", err)
	}

	rt, err := reg.Get("shared.example.com")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if rt.FleetBox != "new-box" {
		t.Fatalf("FleetBox = %q, want new-box (BoundAt 900 beats 500)", rt.FleetBox)
	}
}

// A corrupt binding object must be logged and skipped, never fatal — the
// loadBoxes precedent (internal/status/fleet.go) — and must not stop the
// pass from stamping every OTHER host's valid binding.
func TestReconcileFleetBindingsSkipsCorruptJSON(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := testRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "good.example.com", Kind: "instance"}); err != nil {
		t.Fatalf("upsert good: %v", err)
	}
	if err := reg.Upsert(registry.Route{Host: "bad.example.com", Kind: "instance"}); err != nil {
		t.Fatalf("upsert bad: %v", err)
	}
	if _, err := s.Put(ctx, "fleets/pi/bindings/bad.example.com.json", []byte("{ not json"), ""); err != nil {
		t.Fatalf("seed corrupt object: %v", err)
	}
	if err := WriteFleetBinding(ctx, s, FleetBinding{
		Host: "good.example.com", Fleet: "pi", Box: "amber-gliding", BoundAt: 1000,
	}); err != nil {
		t.Fatalf("WriteFleetBinding: %v", err)
	}

	if err := ReconcileFleetBindings(ctx, s, reg); err != nil {
		t.Fatalf("ReconcileFleetBindings: %v", err)
	}

	good, err := reg.Get("good.example.com")
	if err != nil {
		t.Fatalf("Get good: %v", err)
	}
	if good.FleetBox != "amber-gliding" {
		t.Fatalf("good.FleetBox = %q, want amber-gliding despite the corrupt sibling", good.FleetBox)
	}
	bad, err := reg.Get("bad.example.com")
	if err != nil {
		t.Fatalf("Get bad: %v", err)
	}
	if bad.FleetBox != "" {
		t.Fatalf("bad.FleetBox = %q, want empty (corrupt binding never stamped)", bad.FleetBox)
	}
}

// Already-stamped, matching FleetBox must not trigger a needless SetFleetBox
// call — proven indirectly by asserting the value survives a second
// reconcile pass unchanged (a broken idempotence bug would show up as a
// SetFleetBox call against a host with a matching value, which is harmless
// here but would be loud with a fake registry; this pins the observable
// behavior instead).
func TestReconcileFleetBindingsIdempotent(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := testRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "one.example.com", Kind: "instance"}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := WriteFleetBinding(ctx, s, FleetBinding{
		Host: "one.example.com", Fleet: "pi", Box: "amber-gliding", BoundAt: 1000,
	}); err != nil {
		t.Fatalf("WriteFleetBinding: %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := ReconcileFleetBindings(ctx, s, reg); err != nil {
			t.Fatalf("ReconcileFleetBindings pass %d: %v", i, err)
		}
	}
	rt, err := reg.Get("one.example.com")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if rt.FleetBox != "amber-gliding" {
		t.Fatalf("FleetBox = %q, want amber-gliding", rt.FleetBox)
	}
}

// --- publishResidentFleetBindings (agent-startup pass) ------------------------

func TestPublishResidentFleetBindingsCoversEveryLocalRoute(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := testRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "one.example.com", Kind: "instance"}); err != nil {
		t.Fatalf("upsert one: %v", err)
	}
	if err := reg.Upsert(registry.Route{Host: "two.example.com", Kind: "instance"}); err != nil {
		t.Fatalf("upsert two: %v", err)
	}

	publishResidentFleetBindings(s, "pi", "amber-gliding", reg)

	for _, host := range []string{"one.example.com", "two.example.com"} {
		body, _, err := s.Get(ctx, fleetBindingKey("pi", host))
		if err != nil {
			t.Fatalf("Get %s: %v", host, err)
		}
		var b FleetBinding
		if err := json.Unmarshal(body, &b); err != nil {
			t.Fatalf("unmarshal %s: %v", host, err)
		}
		if b.Host != host || b.Fleet != "pi" || b.Box != "amber-gliding" || b.BoundAt == 0 {
			t.Fatalf("binding for %s = %+v, want host/fleet/box populated and a nonzero BoundAt", host, b)
		}
	}
}

// A registry with no routes at all must not error or panic — a startup pass
// on a freshly-provisioned fleet box, before any host has been assigned.
func TestPublishResidentFleetBindingsEmptyRegistryIsNoop(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	reg := testRegistry(t)
	publishResidentFleetBindings(s, "pi", "amber-gliding", reg)
	keys, err := s.List(context.Background(), "fleets/")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(keys) != 0 {
		t.Fatalf("keys = %v, want none written for an empty registry", keys)
	}
}

// --- fleetBindingHook (fire-and-forget wake publish) --------------------------

// errPutStore fails every Put while otherwise behaving like a normal
// DirStore (Get/List/ListDirs/Delete pass through) — enough to exercise
// WriteFleetBinding's error path without a broken embedded nil Store.
type errPutStore struct{ release.Store }

func (errPutStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	return "", errors.New("boom: put refused")
}

func TestFleetBindingHookLogsErrorWithoutPanicking(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

	store := errPutStore{Store: release.NewDirStore(t.TempDir())}
	hook := fleetBindingHook(store, "pi", "amber-gliding")

	hook("one.example.com") // must not panic even though every Put fails

	if !strings.Contains(buf.String(), "fleet binding") {
		t.Fatalf("expected the Put failure to be logged, got: %q", buf.String())
	}
}

func TestFleetBindingHookWritesBinding(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	hook := fleetBindingHook(s, "pi", "amber-gliding")

	hook("woken.example.com")

	body, _, err := s.Get(ctx, fleetBindingKey("pi", "woken.example.com"))
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	var b FleetBinding
	if err := json.Unmarshal(body, &b); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if b.Host != "woken.example.com" || b.Fleet != "pi" || b.Box != "amber-gliding" {
		t.Fatalf("binding = %+v, want host/fleet/box populated from the hook's closure", b)
	}
}
