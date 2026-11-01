package host

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/release"
)

func TestParseMemAvailable(t *testing.T) {
	const meminfo = "MemTotal:       16000000 kB\nMemFree:          500000 kB\nMemAvailable:    2263040 kB\n"
	if got := parseMemAvailableMiB(meminfo); got != 2210 {
		t.Fatalf("got %d, want 2210", got)
	}
	if got := parseMemAvailableMiB("MemTotal: 1 kB\n"); got != 0 {
		t.Fatalf("no MemAvailable line: got %d, want 0", got)
	}
	if got := parseMemAvailableMiB("MemAvailable: lots kB\n"); got != 0 {
		t.Fatalf("unparseable: got %d, want 0", got)
	}
}

func TestAwakeAppsRideTimedPublication(t *testing.T) {
	previous := haAwakeSource.Load()
	t.Cleanup(func() { haAwakeSource.Store(previous) })
	count := 1
	setHAAwakeApps(func() map[string]int { return map[string]int{"acct/shop": count} })
	st := &egressCountingStore{Store: release.NewDirStore(t.TempDir())}
	reg := edgesTestRegistry(t)
	seedRoute(t, reg, "shop.example.com")
	ident := edgesFile{Box: "a", Capabilities: []string{capRegionHA1}}
	dataDir := t.TempDir()
	ident.Headroom = headroomFor(ident.Capabilities, dataDir, reg)
	var last []byte
	if err := edgesFileWrite(context.Background(), st, reg, ident, "203.0.113.1", &last, false); err != nil {
		t.Fatal(err)
	}
	st.seen = nil
	count = 2
	ident.Headroom = headroomFor(ident.Capabilities, dataDir, reg)
	if err := edgesFileWrite(context.Background(), st, reg, ident, "203.0.113.1", &last, false); err != nil {
		t.Fatal(err)
	}
	if len(st.seen) != 0 {
		t.Fatalf("ordinary pass calls = %v", st.seen)
	}
	if err := edgesFileWrite(context.Background(), st, reg, ident, "203.0.113.1", &last, true); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(st.seen, []string{"GET control/edges/a.json", "PUT control/edges/a.json"}) {
		t.Fatalf("timed pass calls = %v, want one conditional replacement", st.seen)
	}
	body, _, err := st.Store.Get(context.Background(), "control/edges/a.json")
	if err != nil {
		t.Fatal(err)
	}
	var published edgesFile
	if err := json.Unmarshal(body, &published); err != nil {
		t.Fatal(err)
	}
	if published.Headroom.Apps["acct/shop"] != 2 || published.Generation == "" {
		t.Fatalf("published = %+v", published)
	}
	if _, err := time.Parse(time.RFC3339, published.Generation); err != nil {
		t.Fatal(err)
	}
}

func TestAwakeAppsWireIsAdditive(t *testing.T) {
	previous := haAwakeSource.Load()
	t.Cleanup(func() { haAwakeSource.Store(previous) })
	setHAAwakeApps(nil)
	reg, dataDir := edgesTestRegistry(t), t.TempDir()
	h := headroomFor([]string{capRegionHA1}, dataDir, reg)
	oldBody, err := json.Marshal(edgesFile{V: 1, Box: "a", Headroom: h})
	if err != nil {
		t.Fatal(err)
	}
	setHAAwakeApps(func() map[string]int { return map[string]int{"acct/shop": 2} })
	h.Apps = headroomFor([]string{capRegionHA1}, dataDir, reg).Apps
	newBody, err := json.Marshal(edgesFile{V: 1, Box: "a", Headroom: h})
	if err != nil {
		t.Fatal(err)
	}
	var oldView, newView edgesfile.PlacementView
	if err := json.Unmarshal(oldBody, &oldView); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(newBody, &newView); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(oldView, newView) {
		t.Fatalf("console view changed: %+v vs %+v", oldView, newView)
	}
	converted := (edgesfile.Snapshot{Files: []edgesfile.PlacementView{newView}}).BoxChoice()
	if converted.Boxes[0].Headroom.Apps != nil {
		t.Fatal("console conversion started consuming Apps")
	}
	for _, tc := range []struct {
		body []byte
		want string
	}{{oldBody, ""}, {newBody, `{"acct/shop":2}`}} {
		var raw struct {
			Headroom map[string]json.RawMessage `json:"headroom"`
		}
		if err := json.Unmarshal(tc.body, &raw); err != nil {
			t.Fatal(err)
		}
		if got := string(raw.Headroom["apps"]); got != tc.want {
			t.Fatalf("apps = %q, want %q", got, tc.want)
		}
		var box boxchoice.Box
		if err := json.Unmarshal(tc.body, &box); err != nil {
			t.Fatal(err)
		}
		if tc.want != "" && box.Headroom.Apps["acct/shop"] != 2 {
			t.Fatalf("boxchoice wire lost apps: %+v", box.Headroom)
		}
	}
	setHAAwakeApps(nil)
	if got := haAwakeApps(); got != nil {
		t.Fatalf("unset source = %v", got)
	}
	if got := headroomFor([]string{capRegionHA1}, dataDir, reg); got.Apps != nil {
		t.Fatalf("unset source published Apps: %v", got.Apps)
	}
}

func TestColdWakeCopiesApps(t *testing.T) {
	previous := haAwakeSource.Load()
	t.Cleanup(func() { haAwakeSource.Store(previous) })
	apps := map[string]int{"acct/shop": 2}
	setHAAwakeApps(func() map[string]int { return apps })
	reg, dataDir := edgesTestRegistry(t), t.TempDir()
	h := headroomFor([]string{capRegionHA1}, dataDir, reg)
	apps["acct/shop"] = 99
	if h.Apps["acct/shop"] != 2 {
		t.Fatal("caller mutation changed published snapshot")
	}
	h.Apps["acct/shop"] = 3
	if got := haAwakeApps(); got["acct/shop"] != 99 {
		t.Fatalf("snapshot mutation changed source: %v", got)
	}
}

func TestHeadroomOnlyPublishedWithTheCapability(t *testing.T) {
	reg := edgesTestRegistry(t)
	if got := headroomFor(nil, t.TempDir(), reg); got != nil {
		t.Fatalf("flag off: headroom = %+v, want nil", got)
	}
	if got := headroomFor([]string{capRegionHA1}, t.TempDir(), reg); got == nil {
		t.Fatal("flag on: headroom is nil")
	}
}

// Region HA spec 2 §7: the totals ride beside the free figures, and a
// failed reading is 0, never a guess.
func TestCapacityMiBReadsTotalsAndZeroesFailures(t *testing.T) {
	gib := int64(8 << 30)
	mem := func() (*int64, *int64) { return &gib, nil }
	disk := func() (uint64, uint64, error) { return 100 << 30, 1 << 30, nil }
	if m, d := capacityMiB(mem, disk); m != 8192 || d != 102400 {
		t.Fatalf("capacity = %d, %d; want 8192, 102400", m, d)
	}
	noMem := func() (*int64, *int64) { return nil, nil }
	noDisk := func() (uint64, uint64, error) { return 0, 0, errors.New("statfs") }
	if m, d := capacityMiB(noMem, noDisk); m != 0 || d != 0 {
		t.Fatalf("failed readings = %d, %d; want 0, 0", m, d)
	}
}

func TestHeadroomCarriesTheDataVolumeSize(t *testing.T) {
	h := headroomFor([]string{capRegionHA1}, t.TempDir(), edgesTestRegistry(t))
	if h == nil || h.DiskTotalMiB <= 0 {
		t.Fatalf("headroom %+v: want the data volume's size", h)
	}
}

func TestEdgesFileWireCarriesHeadroomTotals(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	var last []byte
	ident := edgesFile{Box: "annie", BoxID: "i-0abc", Capabilities: []string{"region-ha-1"},
		Headroom: &edgeHeadroom{MemFreeMiB: 2210, DiskFreeMiB: 31200, Awake: 14, MemTotalMiB: 7900, DiskTotalMiB: 61000}}
	if err := edgesFilePass(context.Background(), s, reg, ident, "1.2.3.4", &last); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(context.Background(), "control/edges/annie.json")
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	if want := `{"mem_free_mib":2210,"disk_free_mib":31200,"awake":14,"mem_total_mib":7900,"disk_total_mib":61000}`; string(raw["headroom"]) != want {
		t.Fatalf("headroom = %s, want %s", raw["headroom"], want)
	}
}
