package console

// The history's coverage after activation (Astra branch r1, P1 3 and P2 7):
// a fleet the history recorded takes no new or reactivated box (Paul's
// ruling on #404), a region or fleet whose targets have grown since takes
// no data-kind create, and every create door, seed and import included,
// passes the whole admission (S5 and S4) through its real request.

import (
	"context"
	"net/http"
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
