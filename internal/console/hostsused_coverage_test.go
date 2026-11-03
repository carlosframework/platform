package console

// The history's coverage after activation (Astra branch r1, P1 3 and P2 7):
// a fleet the history recorded takes no new or reactivated box (Paul's
// ruling on #404), a region or fleet whose targets have grown since takes
// no data-kind create, and every create door, seed and import included,
// passes the whole admission (S5 and S4) through its real request.

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// activeAsNow makes the history active as activation would at this point:
// every region and fleet on the roster examined, its targets recorded, and
// the start-up check passed.
func activeAsNow(t *testing.T, srv *Server) {
	t.Helper()
	r, err := HostsActivation{Releases: srv.cfg.Releases, Registry: srv.cfg.Registry}.Roster(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	st := provision.HostsState{Mode: provision.HostsModeActive, FleetTargets: r.Fleets, RegionTargets: []string{}}
	for k, ts := range r.Regions {
		st.Examined = append(st.Examined, k)
		st.RegionTargets = append(st.RegionTargets, ts...)
	}
	for k := range r.Fleets {
		st.Examined = append(st.Examined, k)
	}
	forceHostsState(t, srv, st)
}

func activeFleetBoxes(t *testing.T, fx *consoleFixture, fleet string) []string {
	t.Helper()
	boxes, err := openTestReg(t, fx).ListFleetBoxes(fleet)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, b := range boxes {
		if b.Status == "active" {
			out = append(out, b.Label)
		}
	}
	return out
}

// TestFleetGrowthRefused: once active, add-box on a fleet the history
// recorded is refused (N9), a new label and a detached one alike, and
// nothing is written; an unreadable mode refuses; before activation and
// once invalidated (the way to grow a fleet) the box is added.
func TestFleetGrowthRefused(t *testing.T) {
	fx, token := placeFixture(t, "code-fleet-growth")
	bucket := wrapBucket(fx)
	add := func(label string) (int, map[string]any) {
		return postJSON(t, fleetsURL(fx, fx.sqid)+"/pi/boxes", map[string]string{"label": label}, token)
	}
	if status, out := add("pi-1"); status != http.StatusOK {
		t.Fatalf("add-box before activation = %d %v, want 200", status, out)
	}
	if err := openTestReg(t, fx).SetFleetBoxStatus("pi", "pi-1", "detached"); err != nil {
		t.Fatal(err)
	}
	activeAsNow(t, fx.srv)
	for _, label := range []string{"pi-2", "pi-1"} {
		if status, out := add(label); status != http.StatusConflict || out["error"] != msgFleetInventoried("pi") {
			t.Fatalf("add-box %s once active = %d %v, want 409 N9", label, status, out)
		}
	}
	if got := activeFleetBoxes(t, fx, "pi"); len(got) != 0 {
		t.Fatalf("active boxes after refusals = %v, want none", got)
	}
	// A closed fleet is recorded too.
	forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeActive, Closed: []string{"fleet:pi"}})
	if status, out := add("pi-3"); status != http.StatusConflict || out["error"] != msgFleetInventoried("pi") {
		t.Fatalf("add-box on a closed fleet = %d %v, want 409 N9", status, out)
	}
	// The mode cannot be read: refused, nothing added.
	fx.srv.hosts.reset()
	bucket.setHook(failNth("get", provision.HostsModeKey, 1, true))
	if status, out := add("pi-2"); status != http.StatusServiceUnavailable {
		t.Fatalf("add-box with the mode unreadable = %d %v, want 503", status, out)
	}
	bucket.setHook(nil)
	if got := activeFleetBoxes(t, fx, "pi"); len(got) != 0 {
		t.Fatalf("active boxes = %v, want none", got)
	}
	// Invalidated: the fleet can grow, ahead of completing the history again.
	forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeInvalidated, Examined: []string{"fleet:pi"}})
	if status, out := add("pi-1"); status != http.StatusOK {
		t.Fatalf("add-box once invalidated = %d %v, want 200", status, out)
	}
}

// TestGrownFleetRefusesCreates is the reviewer's scenario: fleet F is
// recorded, a box joins it without the door (an older console, a restored
// registry), and a create on F is refused (S4) with nothing written,
// lifetimes off and on.
func TestGrownFleetRefusesCreates(t *testing.T) {
	lifetimesFor(t, func(t *testing.T, on func(*testing.T, markCase)) {
		fx, token := placeFixture(t, "code-grown-fleet")
		on(t, markCase{fx: fx})
		m := titoManifest()
		m.Pool, m.Regions = "", nil
		enableInstances(t, fx, "titogo", m)
		if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/titogo/place", map[string]string{"target": "fleet/pi"}, token); status != http.StatusOK {
			t.Fatalf("place = %d %v", status, out)
		}
		activeAsNow(t, fx.srv)
		if err := openTestReg(t, fx).AddFleetBox(registry.FleetBox{Fleet: "pi", Label: "late", TokenHash: strings.Repeat("a", 64), Status: "active"}); err != nil {
			t.Fatal(err)
		}
		code, _, out := rawReq(t, http.MethodPost, instancesURL(fx, fx.sqid, "titogo"), token, `{"host":"fl.go.tito.io"}`)
		if code != http.StatusConflict || ltErr(out) != msgHostsTargetUnexamined("fleet pi") {
			t.Fatalf("create on a grown fleet = %d %s, want 409 S4", code, out)
		}
		if used, err := provision.HostIsUsed(context.Background(), fx.rel, "fl.go.tito.io"); err != nil || used {
			t.Fatalf("the refused create marked its host: %v %v", used, err)
		}
		if _, _, err := fx.rel.Get(context.Background(), provision.RecordKey(fx.sqid, "titogo", "fl.go.tito.io")); err == nil {
			t.Fatal("the refused create wrote its record")
		}
	})
}

// TestEveryDoorPassesTheWholeAdmission: through every data-kind create
// door's real request (instance, address-backed, canary, region, app
// region, seed, import, sidecar), lifetimes off and on: an active history
// whose start-up check has not passed refuses (S5), and once it has, a box
// that joined the door's region since activation refuses (S4). Nothing is
// written either time.
func TestEveryDoorPassesTheWholeAdmission(t *testing.T) {
	for _, d := range markDoors {
		t.Run(d.name, func(t *testing.T) {
			lifetimesFor(t, func(t *testing.T, on func(*testing.T, markCase)) {
				c := d.build(t)
				on(t, c)
				activeAsNow(t, c.fx.srv)
				c.fx.srv.hosts.mu.Lock()
				c.fx.srv.hosts.verified = false
				c.fx.srv.hosts.mu.Unlock()
				if code, out := c.create(t); code != http.StatusServiceUnavailable || ltErr(out) != msgHostsInvalidated {
					t.Fatalf("create before the start-up check = %d %s, want 503 S5", code, out)
				}
				if recordPresent(t, c, c.recordKey) || markOf(t, c) != nil {
					t.Fatal("the refused create wrote something")
				}
				// A target in every region that activation did not
				// record: as if a box had joined each since. (A new
				// edges file would also be one, but a box with no fresh
				// status fails the region's own checks first.)
				// A fixture with no box at home gets one, so the home has
				// a target to leave unrecorded.
				if r, err := (HostsActivation{Releases: c.fx.srv.cfg.Releases}).Roster(context.Background()); err != nil {
					t.Fatal(err)
				} else if _, ok := r.Regions["region:"]; !ok {
					putHostsEdges(t, c.bucket.Store, "home-1", "", "")
				}
				activeAsNow(t, c.fx.srv)
				st, err := c.fx.srv.hostsState(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				st.RegionTargets = []string{}
				forceHostsState(t, c.fx.srv, st)
				code, out := c.create(t)
				if code != http.StatusConflict || !strings.HasPrefix(ltErr(out), "New instances can't be created on ") {
					t.Fatalf("create in a region a box joined since = %d %s, want 409 S4", code, out)
				}
				if recordPresent(t, c, c.recordKey) || markOf(t, c) != nil {
					t.Fatal("the refused create wrote something")
				}
			})
		})
	}
}

// TestUnreadableEdgesRefuseCreates: once active, a data-kind create whose
// region's targets cannot be read (an edges file that does not parse) is
// refused at every door, with nothing written; the coverage check itself
// answers S5.
func TestUnreadableEdgesRefuseCreates(t *testing.T) {
	for _, d := range markDoors {
		t.Run(d.name, func(t *testing.T) {
			c := d.build(t)
			activeAsNow(t, c.fx.srv)
			if _, err := c.bucket.Store.Put(context.Background(), "control/edges/broken.json", []byte("{"), ""); err != nil {
				t.Fatal(err)
			}
			// 503, or an earlier refusal of the region's own.
			if code, out := c.create(t); code != http.StatusServiceUnavailable && code != http.StatusConflict {
				t.Fatalf("create with the edges unreadable = %d %s, want it refused", code, out)
			}
			if recordPresent(t, c, c.recordKey) || markOf(t, c) != nil {
				t.Fatal("the refused create wrote something")
			}
			if ref := c.fx.srv.hostsCoverageRefusal(context.Background(), ""); ref == nil || ref.Msg != msgHostsInvalidated {
				t.Fatalf("coverage with the edges unreadable = %+v, want S5", ref)
			}
		})
	}
}

// edgesReadCounter counts the reads a check makes.
type edgesReadCounter struct {
	release.Store
	lists, gets int
}

func (c *edgesReadCounter) List(ctx context.Context, prefix string) ([]string, error) {
	c.lists++
	return c.Store.List(ctx, prefix)
}

func (c *edgesReadCounter) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.gets++
	return c.Store.Get(ctx, key)
}

// TestCoverageRefusalReadsOneSnapshot (Astra branch r2, P2 1): refusing a
// create in a region whose targets grew costs one edges snapshot (one list,
// a GET per edges file), and names the place as placeOf does.
func TestCoverageRefusalReadsOneSnapshot(t *testing.T) {
	fx, _, _ := fillFixture(t, "uk")
	activeAsNow(t, fx.srv)
	st, err := fx.srv.hostsState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	st.RegionTargets = []string{}
	forceHostsState(t, fx.srv, st)
	want := msgHostsTargetUnexamined(fx.srv.placeOf("uk", fx.srv.candsOrHome(context.Background())))
	files, err := fx.srv.cfg.Releases.List(context.Background(), "control/edges/")
	if err != nil {
		t.Fatal(err)
	}
	counter := &edgesReadCounter{Store: fx.srv.cfg.Releases}
	fx.srv.cfg.Releases = counter
	ref := fx.srv.hostsCoverageRefusal(context.Background(), "uk")
	if ref == nil || ref.Msg != want {
		t.Fatalf("coverage refusal = %+v, want %q", ref, want)
	}
	if counter.lists != 1 || counter.gets > len(files) {
		t.Fatalf("reads = %d lists, %d gets, want 1 list and at most %d gets", counter.lists, counter.gets, len(files))
	}
}

// TestNewFleetRecordedAtFirstBox (#519): once active, a fleet created since
// activation is recorded at its first add-box, examined with its bucket and
// that box as its targets, so an app can be created placed on it and a
// data-kind create there passes S4, with the console serving. Its next
// add-box is N9, and the record survives a console start.
func TestNewFleetRecordedAtFirstBox(t *testing.T) {
	fx, token := placeFixture(t, "code-new-fleet")
	activeAsNow(t, fx.srv)
	if status, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new", map[string]string{"name": "classic", "bucket": "classic-data"}, token); status != http.StatusOK {
		t.Fatalf("create fleet = %d %v", status, body)
	}
	if ref := fx.srv.hostsTargetRefusal(context.Background(), "fleet/classic"); ref == nil {
		t.Fatal("a create on a new fleet with no box was admitted")
	}
	add := func(label string) (int, map[string]any) {
		return postJSON(t, fleetsURL(fx, fx.sqid)+"/classic/boxes", map[string]string{"label": label}, token)
	}
	if status, out := add("box-1"); status != http.StatusOK {
		t.Fatalf("first add-box on a new fleet = %d %v, want 200", status, out)
	}
	check := func(when string) {
		t.Helper()
		st, err := fx.srv.hostsState(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode != provision.HostsModeActive || !slices.Contains(st.Examined, "fleet:classic") || !slices.Contains(st.Examined, "fleet:pi") {
			t.Fatalf("%s: state = %+v, want active with classic and pi examined", when, st)
		}
		if got, want := st.FleetTargets["fleet:classic"], []string{"box:fleet/classic/box-1", "bucket:classic-data"}; !slices.Equal(got, want) {
			t.Fatalf("%s: classic's targets = %v, want %v", when, got, want)
		}
		if _, ok := st.FleetTargets["fleet:pi"]; !ok {
			t.Fatalf("%s: pi's targets were dropped: %+v", when, st.FleetTargets)
		}
		if ref := fx.srv.gateDataCreate(context.Background(), "x.go.tito.io", "fleet/classic"); ref != nil {
			t.Fatalf("%s: a data-kind create on the recorded fleet = %+v, want admitted", when, ref)
		}
	}
	check("recorded")
	if status, out := add("box-2"); status != http.StatusConflict || out["error"] != msgFleetInventoried("classic") {
		t.Fatalf("second add-box = %d %v, want 409 N9", status, out)
	}
	if got := activeFleetBoxes(t, fx, "classic"); !slices.Equal(got, []string{"box-1"}) {
		t.Fatalf("active boxes = %v, want [box-1]", got)
	}
	status, _, out := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new", token, `{"name":"placed","place":"fleet/classic"}`)
	if status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("app create placed on the recorded fleet = %d %s, want it created", status, out)
	}
	// A console start reads the same record.
	fx.srv.hosts.reset()
	fx.srv.hosts.mu.Lock()
	fx.srv.hosts.verified = true
	fx.srv.hosts.mu.Unlock()
	check("after a start")
}

// TestNewFleetNotRecorded: a new fleet's first add-box leaves it
// unrecorded, as before #519, when its bucket is a closed fleet's (never
// scanned) and before the history is active; a write of the mode that
// fails adds no box, and the retry adds and records it.
func TestNewFleetNotRecorded(t *testing.T) {
	newFleet := func(t *testing.T, code, bucket string) (*consoleFixture, func(string) (int, map[string]any)) {
		fx, token := placeFixture(t, code)
		if status, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new", map[string]string{"name": "classic", "bucket": bucket}, token); status != http.StatusOK {
			t.Fatalf("create fleet = %d %v", status, body)
		}
		return fx, func(label string) (int, map[string]any) {
			return postJSON(t, fleetsURL(fx, fx.sqid)+"/classic/boxes", map[string]string{"label": label}, token)
		}
	}
	unrecorded := func(t *testing.T, fx *consoleFixture) {
		t.Helper()
		st, err := fx.srv.hostsState(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(st.Examined, "fleet:classic") || st.FleetTargets["fleet:classic"] != nil {
			t.Fatalf("classic was recorded: %+v", st)
		}
		if ref := fx.srv.hostsTargetRefusal(context.Background(), "fleet/classic"); st.Mode == provision.HostsModeActive && ref == nil {
			t.Fatal("a create on the unrecorded fleet was admitted")
		}
	}
	t.Run("closed bucket", func(t *testing.T) {
		fx, add := newFleet(t, "code-new-fleet-closed", "pi-fleet-data")
		st, err := HostsActivation{Releases: fx.srv.cfg.Releases, Registry: fx.srv.cfg.Registry}.Roster(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		delete(st.Fleets, "fleet:classic") // as if created since
		forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeActive, Closed: []string{"fleet:pi"}, FleetTargets: st.Fleets, RegionTargets: []string{}})
		for _, label := range []string{"box-1", "box-2"} {
			if status, out := add(label); status != http.StatusOK {
				t.Fatalf("add-box %s = %d %v, want 200", label, status, out)
			}
		}
		unrecorded(t, fx)
	})
	t.Run("not active", func(t *testing.T) {
		fx, add := newFleet(t, "code-new-fleet-incomplete", "classic-data")
		if status, out := add("box-1"); status != http.StatusOK {
			t.Fatalf("add-box = %d %v, want 200", status, out)
		}
		unrecorded(t, fx)
	})
	t.Run("write fails", func(t *testing.T) {
		fx, add := newFleet(t, "code-new-fleet-write", "classic-data")
		bucket := wrapBucket(fx)
		st, err := HostsActivation{Releases: fx.srv.cfg.Releases, Registry: fx.srv.cfg.Registry}.Roster(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		delete(st.Fleets, "fleet:classic")
		forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"fleet:pi"}, FleetTargets: st.Fleets, RegionTargets: []string{}})
		bucket.setHook(failNth("put", provision.HostsModeKey, 1, false))
		if status, out := add("box-1"); status != http.StatusServiceUnavailable || out["error"] != msgFleetBoxNotAdded {
			t.Fatalf("add-box with the mode write failing = %d %v, want 503", status, out)
		}
		bucket.setHook(nil)
		if got := activeFleetBoxes(t, fx, "classic"); len(got) != 0 {
			t.Fatalf("active boxes after the failed write = %v, want none", got)
		}
		unrecorded(t, fx)
		if status, out := add("box-1"); status != http.StatusOK {
			t.Fatalf("retried add-box = %d %v, want 200", status, out)
		}
		if got := activeFleetBoxes(t, fx, "classic"); !slices.Equal(got, []string{"box-1"}) {
			t.Fatalf("active boxes after the retry = %v, want [box-1]", got)
		}
		if ref := fx.srv.gateDataCreate(context.Background(), "x.go.tito.io", "fleet/classic"); ref != nil {
			t.Fatalf("a data-kind create after the retry = %+v, want admitted", ref)
		}
	})
}

// modeFaults is a store whose writes of the mode can fail before they
// land, land with the reply lost, or be held and land later (after a read
// of the old value, or never), as an outstanding PUT can.
type modeFaults struct {
	release.Store
	rng  *rand.Rand
	on   bool
	held *heldPut
}

type heldPut struct {
	body    []byte
	ifMatch string
}

func (s *modeFaults) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key != provision.HostsModeKey || !s.on {
		return s.Store.Put(ctx, key, body, ifMatch)
	}
	switch s.rng.Intn(5) {
	case 0: // fails before it lands
		return "", errBucketDown
	case 1: // lands, the reply lost
		s.Store.Put(ctx, key, body, ifMatch)
		return "", errBucketDown
	case 2: // outstanding
		if s.held == nil {
			s.held = &heldPut{body: slices.Clone(body), ifMatch: ifMatch}
			return "", errBucketDown
		}
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

func (s *modeFaults) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key != provision.HostsModeKey || s.held == nil {
		return s.Store.Get(ctx, key)
	}
	switch s.rng.Intn(3) {
	case 0: // lands before the read
		s.land(ctx)
		return s.Store.Get(ctx, key)
	case 1: // the read sees the old value, then it lands
		b, e, err := s.Store.Get(ctx, key)
		s.land(ctx)
		return b, e, err
	}
	return s.Store.Get(ctx, key)
}

// land commits the held write as its PUT would: on its own ETag, so a
// write that landed since makes it lose.
func (s *modeFaults) land(ctx context.Context) {
	h := s.held
	s.held = nil
	s.Store.Put(ctx, provision.HostsModeKey, h.body, h.ifMatch)
}

// boxFaults is a registry whose box adds can fail before or after they
// land.
type boxFaults struct {
	consoleRegistry
	rng *rand.Rand
	on  bool
}

func (r *boxFaults) AddFleetBox(b registry.FleetBox) error {
	if r.on {
		switch r.rng.Intn(5) {
		case 0:
			return errBucketDown
		case 1:
			if err := r.consoleRegistry.AddFleetBox(b); err != nil {
				return err
			}
			return errBucketDown
		}
	}
	return r.consoleRegistry.AddFleetBox(b)
}

// TestNewFleetEnrollmentSimulation (Paul's ruling on Astra r2, 2026-11-02):
// a new fleet's first add-box under every ordering of mode-write and
// box-add faults, retries with the same or another label, and console
// starts. Every step: an add that answers success has its box recorded,
// and a recorded fleet's active boxes are all its recorded targets (no
// create is stuck behind S4). Once the faults stop: the same add-box
// again (the first-box label, or any label while unrecorded) leaves the
// fleet recorded with an active box and a data-kind create admitted,
// with no offline cycle. CARLOS_SIM_SEEDS runs more seeds.
func TestNewFleetEnrollmentSimulation(t *testing.T) {
	fx, _ := placeFixture(t, "code-new-fleet-sim")
	activeAsNow(t, fx.srv)
	ctx := context.Background()
	base := fx.srv.cfg.Releases
	creg, err := openRegistry(fx.srv.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	seeds := 150
	if n, err := strconv.Atoi(os.Getenv("CARLOS_SIM_SEEDS")); err == nil && n > 0 {
		seeds = n
	}
	start := func() {
		fx.srv.hosts.reset()
		fx.srv.hosts.mu.Lock()
		fx.srv.hosts.verified = true // the start-up check's own tests are elsewhere
		fx.srv.hosts.mu.Unlock()
	}
	for seed := 0; seed < seeds; seed++ {
		rng := rand.New(rand.NewSource(int64(seed)))
		store := &modeFaults{Store: base, rng: rng, on: true}
		reg := &boxFaults{consoleRegistry: creg, rng: rng, on: true}
		fx.srv.cfg.Releases = store
		start()
		fl := registry.Fleet{Name: fmt.Sprintf("sim-%d", seed), Account: fx.sqid, Bucket: fmt.Sprintf("sim-%d-data", seed)}
		if _, err := creg.CreateFleet(fl); err != nil {
			t.Fatal(err)
		}
		key := "fleet:" + fl.Name
		check := func(step string) {
			t.Helper()
			st, _, err := provision.ReadHostsState(ctx, base)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(st.Examined, key) {
				return
			}
			boxes, err := creg.ListFleetBoxes(fl.Name)
			if err != nil {
				t.Fatal(err)
			}
			for _, b := range boxes {
				if b.Status == "active" && !slices.Contains(st.FleetTargets[key], "box:fleet/"+fl.Name+"/"+b.Label) {
					t.Fatalf("seed %d %s: active box %s of recorded %s is not a recorded target %v", seed, step, b.Label, fl.Name, st.FleetTargets[key])
				}
			}
		}
		add := func(step, label string) bool {
			t.Helper()
			box := registry.FleetBox{Fleet: fl.Name, Label: label, TokenHash: fmt.Sprintf("%064x", rng.Int63()), Status: "active"}
			ref, err := fx.srv.addFleetBoxRecorded(ctx, reg, fl, box)
			ok := ref == nil && err == nil
			if ok {
				st, _, rerr := provision.ReadHostsState(ctx, base)
				if rerr != nil {
					t.Fatal(rerr)
				}
				if !slices.Contains(st.FleetTargets[key], "box:fleet/"+fl.Name+"/"+label) {
					t.Fatalf("seed %d %s: add of %s answered success, but it is not recorded: %+v", seed, step, label, st)
				}
			}
			check(step)
			return ok
		}
		for i, n := 0, 1+rng.Intn(6); i < n; i++ {
			if rng.Intn(4) == 0 {
				start()
			}
			add(fmt.Sprintf("step %d", i), []string{"a", "b"}[rng.Intn(2)])
		}
		// The faults stop; an outstanding write lands or never does.
		store.on, reg.on = false, false
		if store.held != nil && rng.Intn(2) == 0 {
			store.land(ctx)
		}
		store.held = nil
		check("settled")
		if rng.Intn(2) == 0 {
			start()
		}
		// The way back: the same add-box again.
		for i := 0; i < 2; i++ {
			st, err := fx.srv.hostsState(ctx)
			if err != nil {
				t.Fatal(err)
			}
			label := "a"
			if l, ok := st.FirstBox[key]; ok {
				label = l
			}
			add(fmt.Sprintf("recovery %d", i), label)
		}
		st, err := fx.srv.hostsState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		label := st.FirstBox[key]
		if !slices.Contains(st.Examined, key) || !slices.Contains(activeFleetBoxes(t, fx, fl.Name), label) {
			t.Fatalf("seed %d: after recovery %s is %+v with active boxes %v, want it recorded with its first box %q active", seed, fl.Name, st, activeFleetBoxes(t, fx, fl.Name), label)
		}
		if ref := fx.srv.gateDataCreate(ctx, fmt.Sprintf("x%d.go.tito.io", seed), "fleet/"+fl.Name); ref != nil {
			t.Fatalf("seed %d: a data-kind create after recovery = %+v, want admitted", seed, ref)
		}
	}
	fx.srv.cfg.Releases = base
}

// TestNewFleetLateModeWrite is Astra r2's ordering through the real door:
// the first mode write is outstanding, the retry's read sees the old value
// and then it lands. No box is added on a write that errs, so the first
// label is completed by the same add-box again; another label is N9.
func TestNewFleetLateModeWrite(t *testing.T) {
	fx, token := placeFixture(t, "code-new-fleet-late")
	if status, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new", map[string]string{"name": "classic", "bucket": "classic-data"}, token); status != http.StatusOK {
		t.Fatalf("create fleet = %d %v", status, body)
	}
	r, err := HostsActivation{Releases: fx.srv.cfg.Releases, Registry: fx.srv.cfg.Registry}.Roster(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	delete(r.Fleets, "fleet:classic")
	forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"fleet:pi"}, FleetTargets: r.Fleets, RegionTargets: []string{}})
	add := func(label string) (int, map[string]any) {
		return postJSON(t, fleetsURL(fx, fx.sqid)+"/classic/boxes", map[string]string{"label": label}, token)
	}
	base := fx.srv.cfg.Releases
	late := &lateModeWrite{Store: base}
	fx.srv.cfg.Releases = late
	if status, out := add("box-1"); status != http.StatusServiceUnavailable {
		t.Fatalf("add-box with its mode write outstanding = %d %v, want 503", status, out)
	}
	if got := activeFleetBoxes(t, fx, "classic"); len(got) != 0 {
		t.Fatalf("active boxes = %v, want none", got)
	}
	// The retry with another label reads the old value; then box-1's
	// write lands, so this one loses.
	if status, out := add("box-2"); status != http.StatusServiceUnavailable {
		t.Fatalf("add-box box-2 as box-1's write lands = %d %v, want 503", status, out)
	}
	if status, out := add("box-2"); status != http.StatusConflict || out["error"] != msgFleetInventoried("classic") {
		t.Fatalf("add-box box-2 once classic is recorded = %d %v, want 409 N9", status, out)
	}
	if status, out := add("box-1"); status != http.StatusOK || out["token"] == nil {
		t.Fatalf("add-box box-1 again = %d %v, want 200 with a token", status, out)
	}
	if got := activeFleetBoxes(t, fx, "classic"); !slices.Equal(got, []string{"box-1"}) {
		t.Fatalf("active boxes = %v, want [box-1]", got)
	}
	if status, out := add("box-1"); status != http.StatusConflict {
		t.Fatalf("add-box box-1 while active = %d %v, want 409", status, out)
	}
	if ref := fx.srv.gateDataCreate(context.Background(), "x.go.tito.io", "fleet/classic"); ref != nil {
		t.Fatalf("a data-kind create = %+v, want admitted", ref)
	}
}

// lateModeWrite holds the first write of the mode and answers an error;
// the next read of the mode returns the old value and then lands it.
type lateModeWrite struct {
	release.Store
	held *heldPut
	done bool
}

func (s *lateModeWrite) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key == provision.HostsModeKey && !s.done {
		s.done = true
		s.held = &heldPut{body: slices.Clone(body), ifMatch: ifMatch}
		return "", errBucketDown
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

func (s *lateModeWrite) Get(ctx context.Context, key string) ([]byte, string, error) {
	b, e, err := s.Store.Get(ctx, key)
	if key == provision.HostsModeKey && s.held != nil {
		h := s.held
		s.held = nil
		s.Store.Put(ctx, key, h.body, h.ifMatch)
	}
	return b, e, err
}
