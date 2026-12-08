package host

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// fakeSizeStater is the activator's live-size view over a fixed table:
// a host in states is awake with that state, any other host is not. It
// records every NoteSize.
type fakeSizeStater struct {
	states map[string]activator.SizeState
	// shared holds "<host>/<worker>" for each worker that runs shared, in
	// its copy's slice, while its row names a size for it (WorkerShared).
	shared map[string]bool

	mu    sync.Mutex
	noted []string
}

func (f *fakeSizeStater) SizeState(host string) (activator.SizeState, bool) {
	st, ok := f.states[host]
	return st, ok
}

func (f *fakeSizeStater) WorkerShared(host, worker string) bool {
	return f.shared[host+"/"+worker]
}

func (f *fakeSizeStater) NoteSize(host string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.noted = append(f.noted, host)
}

func (f *fakeSizeStater) notes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.noted...)
}

func mustSizeNamed(t *testing.T, name string) cgroup.Size {
	t.Helper()
	s, ok := cgroup.SizeByName(name)
	if !ok {
		t.Fatalf("no size %q", name)
	}
	return s
}

// writeMemoryMax writes a memory.max file under dir, creating dir.
func writeMemoryMax(t *testing.T, dir, value string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.max"), []byte(value+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSizeCell(t *testing.T) {
	t.Parallel()
	small, standard, large, xlarge := mustSizeNamed(t, "small"), mustSizeNamed(t, "standard"), mustSizeNamed(t, "large"), mustSizeNamed(t, "xlarge")
	for _, c := range []struct {
		name    string
		inForce cgroup.Size
		ok      bool
		st      activator.SizeState
		want    string
	}{
		{"raised", large, true, activator.SizeState{Raised: true, Want: large}, "swap"},
		{"raised and unreadable", cgroup.Size{}, false, activator.SizeState{Raised: true, Want: large}, "swap"},
		{"unreadable", cgroup.Size{}, false, activator.SizeState{Want: large}, "?"},
		{"in force", large, true, activator.SizeState{Want: large}, "large"},
		{"shrink pending", large, true, activator.SizeState{Want: small}, "large>small"},
		{"growth pending", standard, true, activator.SizeState{Want: xlarge}, "standard>xlarge"},
	} {
		if got := sizeCell(c.inForce, c.ok, c.st); got != c.want {
			t.Errorf("%s: sizeCell = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestReadSizeInForcePrefersTheServingUnit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const host = "shop-a.example.com"
	slice := filepath.Join(root, instancectl.SliceControlGroup(host))
	// A swap raised the slice to 2 GiB; generation 2's own unit holds 1 GiB.
	writeMemoryMax(t, slice, "2147483648")
	writeMemoryMax(t, filepath.Join(slice, instancectl.GenUnitName(host, 2)), "1073741824")

	for _, c := range []struct {
		name string
		gen  uint64
		want string
		ok   bool
	}{
		{"the serving unit", 2, "large", true},
		{"no unit directory: the slice", 3, "xlarge", true},
		{"no generation: the slice", 0, "xlarge", true},
	} {
		unit := instancectl.GenUnitName(host, c.gen)
		if c.gen == 0 {
			unit = instancectl.UnitName(instancectl.RoleRun, host)
		}
		got, ok := readSizeInForce(root, host, unit, execsandbox.FamilySystemd)
		if ok != c.ok || got.Name != c.want {
			t.Errorf("%s: readSizeInForce(gen %d) = %q, %v; want %q, %v", c.name, c.gen, got.Name, ok, c.want, c.ok)
		}
	}

	// "max" (no limit), a value that is no row, and no slice at all are
	// not a size in force.
	const unlimited, odd = "shop-b.example.com", "shop-c.example.com"
	writeMemoryMax(t, filepath.Join(root, instancectl.SliceControlGroup(unlimited)), "max")
	writeMemoryMax(t, filepath.Join(root, instancectl.SliceControlGroup(odd)), strconv.FormatInt(1536<<20, 10))
	for _, h := range []string{unlimited, odd, "shop-d.example.com"} {
		if got, ok := readSizeInForce(root, h, instancectl.UnitName(instancectl.RoleRun, h), execsandbox.FamilySystemd); ok {
			t.Errorf("%s: readSizeInForce = %q, true; want false", h, got.Name)
		}
	}

	// A serving unit whose cgroup exists but whose memory.max is missing or
	// malformed is unreadable, not the slice's size: the slice holds a
	// valid row (xlarge) and the answer is still false.
	if err := os.MkdirAll(filepath.Join(slice, instancectl.GenUnitName(host, 5)), 0o755); err != nil {
		t.Fatal(err)
	}
	writeMemoryMax(t, filepath.Join(slice, instancectl.GenUnitName(host, 6)), "not-a-number")
	for _, gen := range []uint64{5, 6} {
		if got, ok := readSizeInForce(root, host, instancectl.GenUnitName(host, gen), execsandbox.FamilySystemd); ok {
			t.Errorf("unreadable unit gen %d: readSizeInForce = %q, true; want false, not the slice's size", gen, got.Name)
		}
	}
}

// nestedRoute and flatRoute are activator-managed rows the layout pass
// classifies nested and flat under dd and sd.
func nestedRoute(dd, sd, host string) registry.Route {
	return registry.Route{Host: host, Kind: "instance", Hibernate: true, Status: "ready",
		DBPath: provision.NestedDBPath(dd, host),
		Socket: filepath.Join(sd, "instances", provision.InstanceID(host), "app.sock")}
}

func flatRoute(dd, sd, host string) registry.Route {
	return registry.Route{Host: host, Kind: "instance", Hibernate: true, Status: "ready",
		DBPath: provision.DefaultDBPath(dd, host), Socket: filepath.Join(sd, host+".sock")}
}

// TestLayoutReportCarriesSize: with a size source armed, every
// activator-managed row carries a size cell read from cgroupfs against the
// activator's SizeState; with none armed, no row carries one, so the report
// is what it was before sizes. Not parallel: it arms the layout pass and
// the size source.
func TestLayoutReportCarriesSize(t *testing.T) {
	resetLayoutGlobals(t)
	prev := armedSizeSource.Load()
	t.Cleanup(func() { armedSizeSource.Store(prev) })

	dd, sd, root := t.TempDir(), t.TempDir(), t.TempDir()
	armedLayoutPass.Store(&layout.Pass{DataDir: dd, SocketDir: sd})
	const (
		serving = "shop-a.example.com" // awake, generation 2, large in force
		growing = "shop-b.example.com" // awake, slice alone, standard in force, xlarge wanted
		asleep  = "shop-c.example.com"
		flat    = "shop-d.example.com" // awake but flat: no live size
		swapped = "shop-e.example.com" // a swap holds the parent
	)
	writeMemoryMax(t, filepath.Join(root, instancectl.SliceControlGroup(serving)), "2147483648")
	writeMemoryMax(t, filepath.Join(root, instancectl.SliceControlGroup(serving), instancectl.GenUnitName(serving, 2)), "1073741824")
	writeMemoryMax(t, filepath.Join(root, instancectl.SliceControlGroup(growing)), "536870912")
	writeMemoryMax(t, filepath.Join(root, instancectl.SliceControlGroup(growing), instancectl.UnitName(instancectl.RoleRun, growing)), "max")
	writeMemoryMax(t, filepath.Join(root, instancectl.SliceControlGroup(swapped)), "1610612736")
	large, xlarge, standard := mustSizeNamed(t, "large"), mustSizeNamed(t, "xlarge"), mustSizeNamed(t, "standard")
	svc := &fakeSizeStater{states: map[string]activator.SizeState{
		serving: {Gen: 2, Unit: instancectl.GenUnitName(serving, 2), Sandbox: execsandbox.FamilySystemd, Want: large},
		growing: {Unit: instancectl.UnitName(instancectl.RoleRun, growing), Sandbox: execsandbox.FamilySystemd, Want: xlarge},
		flat:    {Want: standard},
		swapped: {Gen: 4, Raised: true, Want: standard},
	}}
	routes := []registry.Route{
		nestedRoute(dd, sd, serving), nestedRoute(dd, sd, growing), nestedRoute(dd, sd, asleep),
		flatRoute(dd, sd, flat), nestedRoute(dd, sd, swapped),
		{Host: "external.example.com", Kind: "instance", Socket: "/elsewhere/external.sock"},
	}

	unarmed := layoutStatusReport(routes)
	for h, row := range unarmed.Rows {
		if row.Size != "" {
			t.Errorf("no source armed: %s carries size %q, want none", h, row.Size)
		}
	}

	armedSizeSource.Store(&sizeSource{svc: svc, cgroupRoot: root})
	report := layoutStatusReport(routes)
	want := map[string]string{
		serving: "large", growing: "standard>xlarge", asleep: "-", flat: "-", swapped: "swap",
		"external.example.com": "",
	}
	got := map[string]string{}
	for h, row := range report.Rows {
		got[h] = row.Size
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("size cells = %v, want %v", got, want)
	}
	if report.Rows[serving].Layout != string(activator.LayoutNested) || report.Rows[flat].Layout != string(activator.LayoutFlat) {
		t.Fatalf("fixture rows classify %+v, want nested and flat", report.Rows)
	}
}

func TestSizeCommittedSumsAwakeEffectiveSizes(t *testing.T) {
	t.Parallel()
	if got := sizeCommittedMiB(nil, nil); got != nil {
		t.Fatalf("no source armed: committed = %d, want nil", *got)
	}
	svc := &fakeSizeStater{states: map[string]activator.SizeState{
		"shop-a.example.com": {Want: mustSizeNamed(t, "small")},
		"shop-b.example.com": {Gen: 3, Want: mustSizeNamed(t, "xlarge")},
		// An awake entry of a row that is not an instance is not counted.
		"side.example.com": {Want: mustSizeNamed(t, "large")},
	}}
	src := &sizeSource{svc: svc, cgroupRoot: t.TempDir()}
	routes := []registry.Route{
		{Host: "shop-a.example.com", Kind: "instance", Size: "small"},
		{Host: "shop-b.example.com", Kind: "instance", Size: "xlarge"},
		{Host: "shop-c.example.com", Kind: "instance", Size: "large"}, // asleep
		{Host: "side.example.com", Kind: "sidecar"},
	}
	got := sizeCommittedMiB(src, routes)
	if got == nil || *got != 256+2048 {
		t.Fatalf("committed = %v, want 2304", got)
	}
	if got := sizeCommittedMiB(src, nil); got == nil || *got != 0 {
		t.Fatalf("nothing awake: committed = %v, want 0", got)
	}
}

// TestPolicyChangedNotesTheSize pins the hook both provisioning loops get
// through BoxProvisionConfig: a converge that moved a row's policy columns
// tells the armed activator, and before the activator is armed the hook
// does nothing. RunAgent arms the source where it builds the Service. Not
// parallel: it swaps the armed source.
func TestPolicyChangedNotesTheSize(t *testing.T) {
	prev := armedSizeSource.Load()
	t.Cleanup(func() { armedSizeSource.Store(prev) })

	armedSizeSource.Store(nil)
	reg, noEnv := testRegistry(t), func(string) string { return "" }
	cfg := BoxProvisionConfig(reg, noEnv, nil, nil)
	if cfg.PolicyChanged == nil {
		t.Fatal("BoxProvisionConfig sets no PolicyChanged")
	}
	cfg.PolicyChanged("shop-a.example.com") // nothing armed: no panic, nothing to tell

	svc := &fakeSizeStater{}
	armedSizeSource.Store(&sizeSource{svc: svc, cgroupRoot: t.TempDir()})
	BoxProvisionConfig(reg, noEnv, nil, nil).PolicyChanged("shop-a.example.com")
	if got := svc.notes(); !reflect.DeepEqual(got, []string{"shop-a.example.com"}) {
		t.Fatalf("NoteSize calls = %v, want [shop-a.example.com]", got)
	}

	src, err := os.ReadFile("agent.go")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(src), "armSizeSource(svc, "); n != 1 {
		t.Fatalf("agent.go arms the size source %d times, want once where it builds the Service", n)
	}
}
