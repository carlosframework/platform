package host

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// ---- fakes -----------------------------------------------------------------

// failingListStore is a store whose control/edges/ LISTING is broken — the
// control-bucket blip that must never reach the converger as "no edges".
type failingListStore struct {
	release.Store
	err error
}

func (f failingListStore) List(context.Context, string) ([]string, error) { return nil, f.err }

// failingGetStore lists fine but refuses ONE named key — the half-read that
// would otherwise fold to a short desired set and delete the missing box's
// records.
type failingGetStore struct {
	release.Store
	bad string
	err error
}

func (f failingGetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == f.bad {
		return nil, "", f.err
	}
	return f.Store.Get(ctx, key)
}

// convergeRecorder captures what the pass handed the converger, and whether
// it was called at all — the assertion every fail-closed test makes.
type convergeRecorder struct {
	calls  int
	routes []registry.Route
	edges  [][]byte
	err    error
}

func (c *convergeRecorder) converge(_ context.Context, routes []registry.Route, edges [][]byte) error {
	c.calls++
	c.routes = routes
	c.edges = edges
	return c.err
}

func steeringTestStore(t *testing.T, files map[string][]byte) release.Store {
	t.Helper()
	s := release.NewDirStore(t.TempDir())
	for key, body := range files {
		if _, err := s.Put(context.Background(), key, body, ""); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func okRoutes(routes ...registry.Route) func() ([]registry.Route, error) {
	return func() ([]registry.Route, error) { return routes, nil }
}

// ---- the pass: fail-closed reads (H2) --------------------------------------

// A healthy pass hands the converger every edges file body under the prefix,
// in listing order, plus the registry's routes.
func TestSteeringPassReadsEdgesFilesAndRoutes(t *testing.T) {
	quietLog(t)
	s := steeringTestStore(t, map[string][]byte{
		"control/edges/dublin.json": []byte(`{"v":1,"box":"dublin"}`),
		"control/edges/oregon.json": []byte(`{"v":1,"box":"oregon"}`),
	})
	rec := &convergeRecorder{}

	if err := steeringPass(context.Background(), s, okRoutes(registry.Route{Host: "app.example.com"}), rec.converge); err != nil {
		t.Fatalf("steeringPass: %v", err)
	}
	if rec.calls != 1 {
		t.Fatalf("converge calls = %d, want 1", rec.calls)
	}
	if len(rec.edges) != 2 {
		t.Fatalf("edges = %d bodies, want 2", len(rec.edges))
	}
	// Listing order is sorted, so the fold is deterministic tick to tick.
	if !strings.Contains(string(rec.edges[0]), "dublin") || !strings.Contains(string(rec.edges[1]), "oregon") {
		t.Fatalf("edges = %q, want dublin then oregon (sorted)", rec.edges)
	}
	if len(rec.routes) != 1 || rec.routes[0].Host != "app.example.com" {
		t.Fatalf("routes = %+v, want the registry's one row", rec.routes)
	}
}

// H2, half one: a broken LISTING must not converge. A converger handed "no
// edges" folds to an empty desired set; Converge's own refusal would catch
// that particular case, but a listing that came back SHORT would not be
// caught at all — so the read fails the duty instead, before any of it.
func TestSteeringPassFailsClosedOnListError(t *testing.T) {
	quietLog(t)
	boom := errors.New("bucket down")
	s := failingListStore{Store: steeringTestStore(t, nil), err: boom}
	rec := &convergeRecorder{}

	err := steeringPass(context.Background(), s, okRoutes(), rec.converge)
	if err == nil {
		t.Fatal("steeringPass returned nil on a failed edges listing")
	}
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want it to wrap the store error", err)
	}
	if rec.calls != 0 {
		t.Fatalf("converge ran %d times after a failed listing, want 0 — never converge on a partial fold", rec.calls)
	}
}

// H2, half two, and the one the shrink guard was written for: the listing
// succeeded, so the pass KNOWS how many boxes there are — and one of their
// files would not come back. Converging on the rest is exactly the short read
// that deletes a live edge's records.
func TestSteeringPassFailsClosedOnGetError(t *testing.T) {
	quietLog(t)
	boom := errors.New("object unreadable")
	s := failingGetStore{
		Store: steeringTestStore(t, map[string][]byte{
			"control/edges/dublin.json": []byte(`{"v":1,"box":"dublin"}`),
			"control/edges/oregon.json": []byte(`{"v":1,"box":"oregon"}`),
		}),
		bad: "control/edges/oregon.json",
		err: boom,
	}
	rec := &convergeRecorder{}

	err := steeringPass(context.Background(), s, okRoutes(), rec.converge)
	if err == nil {
		t.Fatal("steeringPass returned nil with one edges file unreadable")
	}
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want it to wrap the store error", err)
	}
	if !strings.Contains(err.Error(), "control/edges/oregon.json") {
		t.Fatalf("err = %v, want the unreadable key named", err)
	}
	if rec.calls != 0 {
		t.Fatalf("converge ran %d times after a failed get, want 0", rec.calls)
	}
}

// H2, half three: the registry read is the other input, and the same rule
// holds — a routes query that failed is not "no steered hosts".
func TestSteeringPassFailsClosedOnRegistryError(t *testing.T) {
	quietLog(t)
	boom := errors.New("registry locked")
	s := steeringTestStore(t, map[string][]byte{"control/edges/dublin.json": []byte(`{"v":1,"box":"dublin"}`)})
	rec := &convergeRecorder{}

	err := steeringPass(context.Background(), s, func() ([]registry.Route, error) { return nil, boom }, rec.converge)
	if err == nil {
		t.Fatal("steeringPass returned nil on a failed registry read")
	}
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want it to wrap the registry error", err)
	}
	if rec.calls != 0 {
		t.Fatalf("converge ran %d times after a failed registry read, want 0", rec.calls)
	}
}

// The distinction H2 turns on: a file that READS but does not PARSE is a
// CONTENT problem, and the host loader must not pre-judge it — the body goes
// down to the fold, which skips it and says so (steering's own test). Only
// READ failures fail the duty.
func TestSteeringPassPassesUnparseableBodiesDown(t *testing.T) {
	quietLog(t)
	s := steeringTestStore(t, map[string][]byte{
		"control/edges/dublin.json": []byte("{not json"),
	})
	rec := &convergeRecorder{}

	if err := steeringPass(context.Background(), s, okRoutes(), rec.converge); err != nil {
		t.Fatalf("steeringPass: %v — an unparseable body is not a read failure", err)
	}
	if rec.calls != 1 {
		t.Fatalf("converge calls = %d, want 1 — parse failures are the fold's business", rec.calls)
	}
	if len(rec.edges) != 1 {
		t.Fatalf("edges = %d bodies, want the unparseable one delivered verbatim", len(rec.edges))
	}
}

// Objects under the prefix that this deployment's edges loop did not write
// are not read at all — the same key-shape filter internal/edge's homeMap
// applies. A stray object must not be able to fail the pass forever.
func TestSteeringPassIgnoresForeignKeysUnderThePrefix(t *testing.T) {
	quietLog(t)
	s := steeringTestStore(t, map[string][]byte{
		"control/edges/dublin.json":       []byte(`{"v":1,"box":"dublin"}`),
		"control/edges/README.txt":        []byte("hello"),
		"control/edges/nested/inner.json": []byte(`{"v":1,"box":"nested"}`),
	})
	rec := &convergeRecorder{}

	if err := steeringPass(context.Background(), s, okRoutes(), rec.converge); err != nil {
		t.Fatalf("steeringPass: %v", err)
	}
	if len(rec.edges) != 1 {
		t.Fatalf("edges = %d bodies, want only control/edges/<box>.json", len(rec.edges))
	}
}

// ---- the duty: dormancy and the housekeeper gate ---------------------------

// The dormancy proof: with no zone id the duty returns nil having called
// NOTHING — the pass closure holds every read and every AWS call, so "the
// pass never ran" is "zero reads, zero API calls" structurally.
func TestSteeringDutyDormantDoesNoWork(t *testing.T) {
	quietLog(t)
	ran := 0
	duty := steeringDuty("", func(context.Context) error { ran++; return nil })

	if err := duty.run(context.Background()); err != nil {
		t.Fatalf("dormant duty returned %v, want nil", err)
	}
	if ran != 0 {
		t.Fatalf("dormant duty ran the pass %d times, want 0", ran)
	}
}

func TestSteeringDutyRunsThePassWhenZoneSet(t *testing.T) {
	quietLog(t)
	ran := 0
	boom := errors.New("converge failed")
	duty := steeringDuty("Z0ABCDEF1234", func(context.Context) error { ran++; return boom })

	if err := duty.run(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("duty error = %v, want the pass's error propagated to the housekeeper log", err)
	}
	if ran != 1 {
		t.Fatalf("pass ran %d times, want 1", ran)
	}
}

// The housekeeper contract: one box converges the deployment's zone, not
// every box. A non-holder does nothing and says nothing.
func TestSteeringDutyRunsOnlyOnTheHousekeeper(t *testing.T) {
	quietLog(t)
	ran := 0
	duty := steeringDuty("Z0ABCDEF1234", func(context.Context) error { ran++; return nil })

	runHousekeeperDuties(noGate, duty)
	if ran != 0 {
		t.Fatalf("pass ran %d times on a non-holder, want 0", ran)
	}
	runHousekeeperDuties(heldGate, duty)
	if ran != 1 {
		t.Fatalf("pass ran %d times on the holder, want 1", ran)
	}
}

// ---- the loop: arming ------------------------------------------------------

// Mirrors TestMintMeshKeyLoopIsAPlatformBoxJob: a fleet box must skip before
// ever opening a store.
func TestSteeringLoopIsAPlatformBoxJob(t *testing.T) {
	const skipLine = "agent: steering loop is a platform-box job — skipped on a fleet box"

	logs := captureLog(t)
	door := newDoorFake(t)
	for k, v := range fleetDoorEnv(door.url) {
		t.Setenv(k, v)
	}
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", "")

	steeringLoop(nil) // must return; a fleet box never reaches the loop

	if got := logs(); !strings.Contains(got, skipLine) {
		t.Fatalf("log = %q, want the skip line verbatim", got)
	}
	if hits := door.seen(); len(hits) != 0 {
		t.Fatalf("door saw %+v, want zero — the skip must land BEFORE the store opens", hits)
	}
}

// Arming independence, the mesh-key loop's own regression guard applied here:
// a box missing CARLOS_RELEASE_PUBKEY (retentionLoop's gate, unrelated to
// steering) still WINS the housekeeper election, so a steering duty gated on
// that var would silently never converge fleet-wide.
func TestSteeringLoopArmsWithoutReleasePubkey(t *testing.T) {
	t.Setenv("CARLOS_FLEET", "")
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", t.TempDir())
	t.Setenv("CARLOS_RELEASE_PUBKEY", "") // deliberately unset — the whole point
	t.Setenv("CARLOS_STEERING_ZONE_ID", "")

	buf := captureRacyLog(t)
	go steeringLoop(nil)

	waitFor(t, "the steering loop to arm despite no CARLOS_RELEASE_PUBKEY", func() bool {
		return strings.Contains(buf.String(), "agent: steering loop armed")
	})
}

// Today's boxes: the env is unset, so the loop arms and says so ONCE, and its
// duty is the dormant one — no store reads, no registry reads, no AWS client
// ever constructed.
func TestSteeringLoopDormantWhenZoneUnset(t *testing.T) {
	t.Setenv("CARLOS_FLEET", "")
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", t.TempDir())
	t.Setenv("CARLOS_STEERING_ZONE_ID", "")

	buf := captureRacyLog(t)
	go steeringLoop(nil)

	waitFor(t, "the dormant line", func() bool {
		return strings.Contains(buf.String(), "steering: zone unset — dormant")
	})
	if n := strings.Count(buf.String(), "steering: zone unset — dormant"); n != 1 {
		t.Fatalf("dormant line logged %d times, want exactly 1 (at arm)", n)
	}
}

// A malformed zone id is dormancy too, not a crash loop: SteeringZoneID logs
// it loudly and returns "", and the loop arms dormant on that.
func TestSteeringLoopDormantWhenZoneMalformed(t *testing.T) {
	t.Setenv("CARLOS_FLEET", "")
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", t.TempDir())
	t.Setenv("CARLOS_STEERING_ZONE_ID", "/hostedzone/Z0ABCDEF1234")

	buf := captureRacyLog(t)
	go steeringLoop(nil)

	waitFor(t, "the dormant line for a malformed zone id", func() bool {
		return strings.Contains(buf.String(), "steering: zone unset — dormant")
	})
	if !strings.Contains(buf.String(), "is not a bare hosted-zone id") {
		t.Fatalf("log = %q, want the malformed id named loudly", buf.String())
	}
}
