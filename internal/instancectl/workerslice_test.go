//go:build linux

package instancectl

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The process sizes fixture (#1743): the rootfs fixture for the copy
// shop-a.example.com of app shop, whose release declares the workers
// sidekiq and mail-jobs.
const processSizeHost = "shop-a.example.com"

func processSizeBox(t *testing.T) *rootfsBox {
	t.Helper()
	f := rootfsFixture(t)
	f.host = processSizeHost
	f.srv.HostApp = func(host string) (string, string, error) {
		if host != processSizeHost {
			return "", "", errors.New("no such route")
		}
		return rootfsAcct, rootfsApp, nil
	}
	f.srv.HostRuntime = func(host string) (string, error) {
		if host != processSizeHost {
			return "", errors.New("no such route")
		}
		return registry.RuntimeRootfsV1, nil
	}
	f.restageManifest(t, func(m *release.Manifest) {
		m.Processes["sidekiq"] = release.Process{Command: []string{"/app/bin/sidekiq"}}
		m.Processes["mail-jobs"] = release.Process{Command: []string{"/app/bin/jobs", "mail"}}
	})
	return f
}

// workerQuery is a worker's /start query at the copy's tier.
func (f *rootfsBox) workerQuery(worker string, memoryMax int64) url.Values {
	q := f.startQuery(RoleWorker, worker, 0)
	q.Set("worker", worker)
	q.Set("memory_max", strconv.FormatInt(memoryMax, 10))
	return q
}

// Spec §9, goal 5: a worker start with no worker_memory_max makes the
// systemctl calls and writes the drop-in bytes it did before process
// sizes. The golden was captured from this test at the parent commit
// (5e9f782fa); UPDATE_WORKER_START_GOLDEN=1 rewrites it, which only a
// deliberate change of the plain start should need.
func TestUncappedWorkerStartIsByteIdentical(t *testing.T) {
	f := processSizeBox(t)
	f.warm(t)
	unit := WorkerUnitName(f.host, "sidekiq")
	if status, body := f.post(t, "/start", f.workerQuery("sidekiq", cgroup.TierChildren.MemoryMax)); status != 200 {
		t.Fatalf("worker start: %d %s", status, body)
	}
	dropIn, err := os.ReadFile(filepath.Join(f.srv.DropInDir, unit+".d", DropInName))
	if err != nil {
		t.Fatal(err)
	}
	got := "# systemctl\n" + strings.Join(f.ctl.snapshot(), "\n") + "\n# drop-in\n" + string(dropIn)
	golden := filepath.Join("testdata", "worker_start_plain.golden")
	if os.Getenv("UPDATE_WORKER_START_GOLDEN") != "" {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("an uncapped worker start changed:\n%s\nwant\n%s", got, want)
	}
}

const (
	size4g  = int64(4) << 30
	size12g = int64(12) << 30
)

// cappedWorkerBox is processSizeBox on an owned fleet box with room for a
// 12g worker, its web already started, and an egress asserter over src
// whose systemctl calls land in the fixture's transcript through an
// egressLayer (a set-property of an allow is what show then reads back).
func cappedWorkerBox(t *testing.T, src EgressSource) (*rootfsBox, *egressLayer) {
	t.Helper()
	f := processSizeBox(t)
	f.srv.Fleet = cgroup.FleetGate{Fleet: true, MemTotal: func() (int64, error) { return 64 << 30, nil }}
	layer := &egressLayer{next: f.ctl.run}
	f.srv.Egress = startPathAsserter(layer.run, src)
	f.srv.Egress.CgroupRoot = f.srv.CgroupRoot
	f.srv.Egress.Logf = t.Logf
	f.warm(t)
	return f, layer
}

// cappedQuery is the /start query of worker at 12g beside a 4g copy.
func (f *rootfsBox) cappedQuery(worker string) url.Values {
	q := f.workerQuery(worker, size4g)
	q.Set("worker_memory_max", strconv.FormatInt(size12g, 10))
	return q
}

// answerCappedStart answers a capped worker's view and post-start shows as
// systemd does once its drop-in applied: the unit sits in its worker slice.
func (f *rootfsBox) answerCappedStart(t *testing.T, worker string) (unit, slice string) {
	t.Helper()
	unit, slice = WorkerUnitName(f.host, worker), WorkerSliceName(f.host, worker)
	f.ctl.set(rootfsViewShow+" "+unit+" "+slice, strings.Replace(rootfsViewAnswer(f.host, unit, true), "Slice="+SliceName(f.host), "Slice="+slice, 1))
	f.ctl.set(rootfsPostStartShow+" "+unit, "InvocationID="+strings.Repeat("ab", 16)+"\nSlice="+slice+"\nControlGroup=/carlos.slice/carlos-instances.slice/"+slice+"/"+unit+"\nMemoryDenyWriteExecute=yes\n")
	return unit, slice
}

// copyLockFree reports whether nothing holds host's copy lock.
func (e *EgressAsserter) copyLockFree(host string) bool {
	e.mu.Lock()
	m := e.busy[SliceName(host)]
	e.mu.Unlock()
	if m == nil {
		return true
	}
	if !m.TryLock() {
		return false
	}
	m.Unlock()
	return true
}

func allowShow(slice string) string { return "show -p IPAddressAllow --value " + slice }

func TestWorkerMemoryMaxParses(t *testing.T) {
	f, _ := cappedWorkerBox(t, allowOneSource)
	parse := func(q url.Values) (request, error) {
		return f.srv.parseTierRequest(httptest.NewRequest(http.MethodPost, "/start?"+q.Encode(), nil), startVerb)
	}
	req, err := parse(f.cappedQuery("sidekiq"))
	if err != nil || req.workerTier.MemoryMax != 12<<30 || req.tier.MemoryMax != 4<<30 {
		t.Fatalf("a capped worker start parsed as %+v, %v", req, err)
	}
	if req, err := parse(f.workerQuery("sidekiq", size4g)); err != nil || req.workerTier != (cgroup.Limit{}) {
		t.Fatalf("a worker start with no worker_memory_max parsed as %+v, %v", req, err)
	}

	with := func(q url.Values, v string) url.Values {
		q.Set("worker_memory_max", v)
		return q
	}
	notFleet := f.cappedQuery("sidekiq")
	for name, c := range map[string]struct {
		path string
		q    url.Values
		text string
		box  func(*Server)
	}{
		"on role=run":       {path: "/start", q: with(f.startQuery(RoleRun, release.ProcessWeb, 0), "12884901888"), text: "worker_memory_max"},
		"on /stop":          {path: "/stop", q: with(rootfsStopValues(f.host, RoleWorker, 0, "sidekiq", false), "12884901888"), text: "worker_memory_max"},
		"no size row":       {path: "/start", q: with(f.cappedQuery("sidekiq"), "12884901889"), text: "worker_memory_max 12884901889 is not a fleet size"},
		"not a number":      {path: "/start", q: with(f.cappedQuery("sidekiq"), "12g"), text: "worker_memory_max"},
		"a shared size":     {path: "/start", q: with(f.cappedQuery("sidekiq"), "2147483648"), text: "worker_memory_max 2147483648 is not a fleet size"},
		"12g off any fleet": {path: "/start", q: notFleet, text: "fleet", box: func(s *Server) { s.Fleet.Fleet = false }},
	} {
		t.Run(name, func(t *testing.T) {
			g, _ := cappedWorkerBox(t, allowOneSource)
			if c.box != nil {
				// The copy's own tier is a shared size here, so only the
				// worker's is the fleet gate's to refuse.
				c.q.Set("memory_max", strconv.FormatInt(cgroup.TierChildren.MemoryMax, 10))
				c.box(g.srv)
			}
			status, body := g.post(t, c.path, c.q)
			if status != 400 || !strings.Contains(body, c.text) {
				t.Errorf("%s answered %d %s, want 400 naming %q", c.path, status, body, c.text)
			}
			if n := g.ctl.callCount(); n != 0 {
				t.Errorf("a refused request made %d systemctl calls:\n%s", n, g.ctl.joined())
			}
		})
	}
}

func TestCappedWorkerDropIn(t *testing.T) {
	got := CappedWorkerDropIn(processSizeHost, "mail-jobs")
	copySlice, slice := "Slice="+SliceName(processSizeHost)+"\n", "Slice="+WorkerSliceName(processSizeHost, "mail-jobs")+"\n"
	if want := strings.Replace(WorkerDropIn(processSizeHost, "mail-jobs", cgroup.TierChildren), copySlice, slice, 1); got != want {
		t.Errorf("CappedWorkerDropIn =\n%s\nwant WorkerDropIn's bytes with its Slice= line changed:\n%s", got, want)
	}
	if strings.Count(got, "Slice=") != 1 || !strings.Contains(got, "\n"+slice) {
		t.Errorf("not exactly one Slice= line, the worker slice's:\n%s", got)
	}
	if strings.Contains(got, "MemoryMax=") || strings.Contains(got, "IPAddressAllow") {
		t.Errorf("a capped worker's drop-in carries a memory line or an allow; both belong to its slice:\n%s", got)
	}
}

// Spec §6.3: the worker slice's properties, then the copy's one egress
// allow written and read back on the copy's slice and on the worker's
// (review A P1-1), then the drop-in and its view, then the start, then the
// placement check. An ordered subsequence (C18); the drop-in is new and
// its view applies, so no reload runs.
func TestCappedWorkerStartOrder(t *testing.T) {
	f, _ := cappedWorkerBox(t, allowOneSource)
	unit, slice := f.answerCappedStart(t, "sidekiq")
	status, body := f.post(t, "/start", f.cappedQuery("sidekiq"))
	if status != 200 {
		t.Fatalf("capped worker start: %d %s", status, body)
	}
	f.ctl.mustHaveCallsInOrder(t,
		"set-property --runtime "+slice+" MemoryMax=12884901888 MemoryHigh=11596411692 MemorySwapMax=12884901888 CPUWeight=200 CPUQuota=2400% IOWeight=200",
		allowShow(SliceName(f.host)),
		"set-property --runtime "+SliceName(f.host)+" IPAddressAllow= IPAddressAllow=10.0.5.20/32",
		allowShow(SliceName(f.host)),
		allowShow(slice),
		"set-property --runtime "+slice+" IPAddressAllow= IPAddressAllow=10.0.5.20/32",
		allowShow(slice),
		rootfsViewShow+" "+unit+" "+slice,
		"start "+unit,
		rootfsPostStartShow+" "+unit,
	)
	f.ctl.mustNotHaveCall(t, "daemon-reload")
	calls := f.ctl.snapshot()
	if want := "set-property --runtime " + slice + " MemoryMax=12884901888 MemoryHigh=11596411692 MemorySwapMax=12884901888 CPUWeight=200 CPUQuota=2400% IOWeight=200"; calls[0] != want {
		t.Errorf("the first call is %q, want the worker slice's properties", calls[0])
	}
	// The copy's slice is named for its allow alone: a worker start
	// never writes the copy's tier.
	for _, c := range calls {
		if strings.Contains(c, SliceName(f.host)) && !strings.Contains(c, "IPAddressAllow") {
			t.Errorf("a capped worker start named the copy's slice for more than its allow: %s", c)
		}
	}
	got, err := os.ReadFile(filepath.Join(f.srv.DropInDir, unit+".d", DropInName))
	if err != nil || string(got) != CappedWorkerDropIn(f.host, "sidekiq") {
		t.Errorf("drop-in:\n%s\n%v\nwant\n%s", got, err, CappedWorkerDropIn(f.host, "sidekiq"))
	}
	if n := strings.Count(string(got), "Slice="); n != 1 {
		t.Errorf("the drop-in has %d Slice= lines, want one", n)
	}
	var resp StartResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil || resp.Slice != slice || resp.Unit != unit {
		t.Errorf("response %s (%v), want slice %s", body, err, slice)
	}
}

// Absent is no; populated and unreadable are both yes.
func TestCappedWorkerStartRefusedWhenItsSliceIsPopulated(t *testing.T) {
	for name, plant := range map[string]func(t *testing.T, events string){
		"populated": func(t *testing.T, events string) {
			if err := os.WriteFile(events, []byte("populated 1\nfrozen 0\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"unreadable": func(t *testing.T, events string) {
			if err := os.Mkdir(events, 0o755); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := cappedWorkerBox(t, allowOneSource)
			unit, slice := f.answerCappedStart(t, "sidekiq")
			dir := filepath.Join(f.srv.CgroupRoot, parentSlices, slice)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			plant(t, filepath.Join(dir, "cgroup.events"))
			if !f.srv.workerSlicePopulated(f.host, "sidekiq") {
				t.Fatal("workerSlicePopulated says no")
			}
			status, body := f.post(t, "/start", f.cappedQuery("sidekiq"))
			if status != 409 || !strings.Contains(body, slice) {
				t.Fatalf("a start into a populated worker slice answered %d %s, want 409", status, body)
			}
			f.ctl.mustNotHaveCall(t, "set-property")
			f.ctl.mustNotHaveCall(t, "start "+unit)
			if _, err := os.Stat(filepath.Join(f.srv.DropInDir, unit+".d", DropInName)); err == nil {
				t.Error("the refused start wrote a drop-in")
			}
		})
	}
	f, _ := cappedWorkerBox(t, allowOneSource)
	if f.srv.workerSlicePopulated(f.host, "sidekiq") {
		t.Error("an absent worker slice reads populated")
	}
	if err := os.MkdirAll(filepath.Join(f.srv.CgroupRoot, parentSlices, WorkerSliceName(f.host, "sidekiq")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.srv.CgroupRoot, parentSlices, WorkerSliceName(f.host, "sidekiq"), "cgroup.events"), []byte("populated 0\nfrozen 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if f.srv.workerSlicePopulated(f.host, "sidekiq") {
		t.Error("an empty worker slice reads populated")
	}
}

// The slice reads back another address after the write: no start.
func TestCappedWorkerStartRefusedWhenEgressReadBackDiffers(t *testing.T) {
	f, _ := cappedWorkerBox(t, allowOneSource)
	unit, slice := f.answerCappedStart(t, "sidekiq")
	// Past the layer: every read of the worker slice's allow answers this.
	// The copy's own slice reads as wanted.
	f.srv.Egress.Systemctl = f.ctl.run
	f.ctl.set(allowShow(SliceName(f.host)), "10.0.5.20/32\n")
	f.ctl.set(allowShow(slice), "10.9.9.9/32\n")
	status, body := f.post(t, "/start", f.cappedQuery("sidekiq"))
	if status != 502 || !strings.Contains(body, "10.9.9.9") {
		t.Fatalf("a read-back that differs answered %d %s, want 502 naming what the slice holds", status, body)
	}
	f.ctl.mustHaveCallsInOrder(t, allowShow(slice), "set-property --runtime "+slice+" IPAddressAllow= IPAddressAllow=10.0.5.20/32", allowShow(slice))
	f.ctl.mustNotHaveCall(t, "start "+unit)
	if _, err := os.Stat(filepath.Join(f.srv.DropInDir, unit+".d", DropInName)); err == nil {
		t.Error("the refused start wrote a drop-in")
	}
}

// Astra P1-6 and ruling C4: a capped start needs a successful read-back
// with no exception. With nothing wanted, nothing owed and no runtime
// drop-in on disk, a copy's start goes ahead on an unreadable slice
// (startMayHold); a capped worker's does not.
func TestCappedWorkerStartRefusedWhenAllowUnreadable(t *testing.T) {
	nothing := staticSource(EgressPolicy{}, nil)
	t.Run("nothing wanted", func(t *testing.T) {
		f, layer := cappedWorkerBox(t, nothing)
		unit, slice := f.answerCappedStart(t, "sidekiq")
		layer.failShow = errors.New("exit status 1")
		status, body := f.post(t, "/start", f.cappedQuery("sidekiq"))
		if status != 502 || !strings.Contains(body, "read back") {
			t.Fatalf("an unreadable worker slice answered %d %s, want 502", status, body)
		}
		f.ctl.mustHaveCall(t, allowShow(slice))
		f.ctl.mustNotHaveCall(t, "start "+unit)
		f.ctl.mustNotHaveCall(t, "set-property --runtime "+slice+" IPAddressAllow")
		// Today's rule for the copy's own slice, unchanged: it starts.
		if err := f.srv.Egress.AssertStart(context.Background(), f.host); err != nil {
			t.Errorf("AssertStart of the copy's slice on the same fixture: %v, want nil", err)
		}
		if err := f.srv.Egress.Assert(context.Background(), f.host); err == nil {
			t.Error("Assert of the copy's slice on the same fixture: nil, want the read's error")
		}
	})
	t.Run("an allow wanted", func(t *testing.T) {
		// A copy's start writes the allow blind and lets the read after
		// it decide; a capped start refuses at the first failed read.
		f, layer := cappedWorkerBox(t, allowOneSource)
		unit, slice := f.answerCappedStart(t, "sidekiq")
		layer.failShow = errors.New("exit status 1")
		if status, body := f.post(t, "/start", f.cappedQuery("sidekiq")); status != 502 {
			t.Fatalf("an unreadable worker slice answered %d %s, want 502", status, body)
		}
		f.ctl.mustNotHaveCall(t, "start "+unit)
		f.ctl.mustNotHaveCall(t, "set-property --runtime "+slice+" IPAddressAllow")
	})
	t.Run("unreadable after the write", func(t *testing.T) {
		f, layer := cappedWorkerBox(t, allowOneSource)
		unit, _ := f.answerCappedStart(t, "sidekiq")
		// The reads fail from the allow's write on.
		inner := layer.next
		layer.next = func(ctx context.Context, args ...string) (string, error) {
			if len(args) > 3 && args[0] == "set-property" && strings.HasPrefix(args[3], "IPAddressAllow=") {
				layer.mu.Lock()
				layer.failShow = errors.New("exit status 1")
				layer.mu.Unlock()
			}
			return inner(ctx, args...)
		}
		if status, body := f.post(t, "/start", f.cappedQuery("sidekiq")); status != 502 || !strings.Contains(body, "read back after the write") {
			t.Fatalf("a read that fails after the write answered %d %s, want 502", status, body)
		}
		f.ctl.mustNotHaveCall(t, "start "+unit)
	})
	t.Run("no asserter", func(t *testing.T) {
		f, _ := cappedWorkerBox(t, nothing)
		unit, _ := f.answerCappedStart(t, "sidekiq")
		f.srv.Egress = nil
		if status, body := f.post(t, "/start", f.cappedQuery("sidekiq")); status != 502 || !strings.Contains(body, "egress") {
			t.Fatalf("a capped start with no egress asserter answered %d %s, want 502", status, body)
		}
		f.ctl.mustNotHaveCall(t, "start "+unit)
		var none *EgressAsserter
		none.LockCopy(f.host)() // a no-op, not a panic
		if err := none.AssertWorkerStart(context.Background(), f.host, "sidekiq"); err == nil {
			t.Error("AssertWorkerStart on a nil asserter answered nil")
		}
	})
}

// The copy's lock is held from before the worker slice's first write
// through systemctl start, so the sweep and any other start path of the
// copy wait behind it.
func TestCappedStartHoldsTheCopyLock(t *testing.T) {
	f, _ := cappedWorkerBox(t, allowOneSource)
	f.answerCappedStart(t, "sidekiq")
	if !f.srv.Egress.copyLockFree(f.host) {
		t.Fatal("the copy's lock is held before any start")
	}
	parked, release := make(chan struct{}), make(chan struct{})
	f.ctl.mu.Lock()
	f.ctl.before = map[string]func(){"start": func() { close(parked); <-release }}
	f.ctl.mu.Unlock()
	done := make(chan int, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		status, _ := f.post(t, "/start", f.cappedQuery("sidekiq"))
		done <- status
	}()
	<-parked
	if f.srv.Egress.copyLockFree(f.host) {
		t.Error("the copy's lock is free while the capped start is in systemctl start")
	}
	close(release)
	if status := <-done; status != 200 {
		t.Errorf("the capped start answered %d", status)
	}
	wg.Wait()
	if !f.srv.Egress.copyLockFree(f.host) {
		t.Error("the copy's lock is still held after the handler returned")
	}
}

// A capped worker that systemd placed under the copy's slice is ended as
// a misplaced unit.
func TestCappedWorkerPlacementRefusedElsewhere(t *testing.T) {
	f, _ := cappedWorkerBox(t, allowOneSource)
	unit, slice := f.answerCappedStart(t, "sidekiq")
	elsewhere := "/carlos.slice/carlos-instances.slice/" + SliceName(f.host) + "/" + unit
	f.ctl.set(rootfsPostStartShow+" "+unit, "InvocationID="+strings.Repeat("ab", 16)+"\nSlice="+SliceName(f.host)+"\nControlGroup="+elsewhere+"\nMemoryDenyWriteExecute=yes\n")
	status, body := f.post(t, "/start", f.cappedQuery("sidekiq"))
	if status != 502 || !strings.Contains(body, "not serving "+unit) || !strings.Contains(body, slice+"/"+unit) {
		t.Fatalf("a capped worker in the copy's slice answered %d %s, want 502 naming its own group", status, body)
	}
	f.ctl.mustHaveCallsInOrder(t, "start "+unit, rootfsPostStartShow+" "+unit, "stop "+unit)
	if _, err := os.Stat(filepath.Join(f.srv.DropInDir, unit+".d", DropInName)); err == nil {
		t.Error("the misplaced worker kept its drop-in")
	}
}

// Review A P1-1: the policy changes after web's last assert and before
// the next sweep. A capped start reads it once and brings the copy's own
// slice and the worker's to that one allow before the worker execs, so
// the worker never runs under an allow its web does not hold; the host's
// report says what both now hold.
func TestWorkerStartBringsTheCopyToTheSameAllowBeforeExec(t *testing.T) {
	// A sibling worker, mail-jobs, already runs in its own slice. The
	// policy goes from .19 and .20 to .20 and .21: one address revoked,
	// one granted.
	const oldAllow, newAllow = "10.0.5.19/32 10.0.5.20/32", "10.0.5.20/32 10.0.5.21/32"
	var sibling, siblingUnit string
	changing := func(t *testing.T) (*rootfsBox, *egressLayer, string, string) {
		var mu sync.Mutex
		pol := EgressPolicy{Allow: []string{"10.0.5.19", "10.0.5.20"}, Account: rootfsAcct, App: rootfsApp}
		f, layer := cappedWorkerBox(t, func(context.Context, string) (EgressPolicy, error) {
			mu.Lock()
			defer mu.Unlock()
			return pol, nil
		})
		unit, slice := f.answerCappedStart(t, "sidekiq")
		sibling, siblingUnit = WorkerSliceName(f.host, "mail-jobs"), WorkerUnitName(f.host, "mail-jobs")
		cgroupSlice(t, f.srv.CgroupRoot, sibling, true)
		cgroupService(t, f.srv.CgroupRoot, sibling, siblingUnit, true)
		if err := f.srv.Egress.Assert(context.Background(), f.host); err != nil {
			t.Fatal(err)
		}
		if before := f.srv.Egress.Reports()[f.host]; !reflect.DeepEqual(before.Allowed, []string{"10.0.5.19", "10.0.5.20"}) {
			t.Fatalf("the copy's report before: %+v", before)
		}
		layer.mu.Lock()
		siblingHeld := layer.held[sibling]
		layer.mu.Unlock()
		if siblingHeld != oldAllow {
			t.Fatalf("fixture: the running sibling holds %q before the change, want %s", siblingHeld, oldAllow)
		}
		mu.Lock()
		pol.Allow = []string{"10.0.5.20", "10.0.5.21"}
		mu.Unlock()
		f.ctl.reset()
		return f, layer, unit, slice
	}
	held := func(l *egressLayer, slice string) string {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.held[slice]
	}
	t.Run("both slices, then the start", func(t *testing.T) {
		f, layer, unit, slice := changing(t)
		if status, body := f.post(t, "/start", f.cappedQuery("sidekiq")); status != 200 {
			t.Fatalf("capped worker start: %d %s", status, body)
		}
		f.ctl.mustHaveCallsInOrder(t,
			"set-property --runtime "+SliceName(f.host)+" IPAddressAllow= IPAddressAllow="+newAllow,
			"set-property --runtime "+sibling+" IPAddressAllow= IPAddressAllow="+newAllow,
			"set-property --runtime "+siblingUnit+" IPAddressAllow=",
			"set-property --runtime "+slice+" IPAddressAllow= IPAddressAllow="+newAllow,
			"start "+unit)
		for _, s := range []string{SliceName(f.host), sibling, slice} {
			if got := held(layer, s); got != newAllow {
				t.Errorf("%s holds %q after the start, want %s", s, got, newAllow)
			}
		}
		if after := f.srv.Egress.Reports()[f.host]; !reflect.DeepEqual(after.Allowed, []string{"10.0.5.20", "10.0.5.21"}) || after.State != "" {
			t.Errorf("the host's report after the start: %+v, want the one allow both slices hold", after)
		}
	})
	t.Run("refused when the copy's slice cannot be brought to it", func(t *testing.T) {
		f, layer, unit, slice := changing(t)
		inner := f.srv.Egress.Systemctl
		f.srv.Egress.Systemctl = func(ctx context.Context, args ...string) (string, error) {
			if len(args) > 3 && args[0] == "set-property" && args[2] == SliceName(f.host) {
				return "Failed to set unit properties", errors.New("exit status 1")
			}
			return inner(ctx, args...)
		}
		status, body := f.post(t, "/start", f.cappedQuery("sidekiq"))
		if status != 502 || !strings.Contains(body, "egress") || !strings.Contains(body, SliceName(f.host)) {
			t.Fatalf("a start whose copy's slice kept the old allow answered %d %s, want 502 naming it", status, body)
		}
		f.ctl.mustNotHaveCall(t, "start "+unit)
		if got := held(layer, SliceName(f.host)); got != oldAllow {
			t.Fatalf("fixture: the copy's slice holds %q", got)
		}
		// Review A round 2: web kept the old allow, so the running
		// sibling gains nothing new, and still loses what was revoked,
		// with its running unit told (the nudge).
		if got := held(layer, sibling); strings.Contains(got, "10.0.5.21") {
			t.Errorf("the running sibling was granted 10.0.5.21 while web lacks it: it holds %q", got)
		} else if got != "10.0.5.20/32" {
			t.Errorf("the running sibling holds %q, want 10.0.5.20/32 alone (10.0.5.19 revoked, nothing new)", got)
		}
		f.ctl.mustHaveCallsInOrder(t,
			"set-property --runtime "+sibling+" IPAddressAllow= IPAddressAllow=10.0.5.20/32",
			"set-property --runtime "+siblingUnit+" IPAddressAllow=")
		for _, c := range f.ctl.snapshot() {
			if strings.HasPrefix(c, "set-property") && !strings.Contains(c, SliceName(f.host)) && strings.Contains(c, "10.0.5.21") {
				t.Errorf("a refused start wrote the new address to a worker slice: %s", c)
			}
		}
		// The refused worker's own slice is bounded by web's too: the
		// address web's slice still holds and the policy keeps, no more.
		if got := held(layer, slice); got != "10.0.5.20/32" {
			t.Errorf("the slice of the worker that was refused holds %q, want 10.0.5.20/32", got)
		}
		if after := f.srv.Egress.Reports()[f.host]; after.State != EgressFailing {
			t.Errorf("the host's report after the refusal: %+v, want failing", after)
		}
	})
	t.Run("refused when the copy's slice cannot be read", func(t *testing.T) {
		// Nothing wanted now: a copy's own start would go ahead on an
		// unreadable slice it knows holds nothing; parity needs the read.
		f, _ := cappedWorkerBox(t, staticSource(EgressPolicy{}, nil))
		unit, _ := f.answerCappedStart(t, "sidekiq")
		inner := f.srv.Egress.Systemctl
		f.srv.Egress.Systemctl = func(ctx context.Context, args ...string) (string, error) {
			if len(args) == 5 && args[0] == "show" && args[2] == "IPAddressAllow" && args[4] == SliceName(f.host) {
				return "Failed to get properties", errors.New("exit status 1")
			}
			return inner(ctx, args...)
		}
		if status, body := f.post(t, "/start", f.cappedQuery("sidekiq")); status != 502 || !strings.Contains(body, "read back") {
			t.Fatalf("a start whose copy's slice could not be read answered %d %s, want 502", status, body)
		}
		f.ctl.mustNotHaveCall(t, "start "+unit)
	})
}

func TestReadyRootfsAdvertisesWorkerSlices(t *testing.T) {
	f := processSizeBox(t)
	status, body := f.do(t, http.MethodGet, RootfsReadyPath, nil)
	if status != 200 || !strings.Contains(body, `"worker_slices":true`) {
		t.Errorf("GET %s answered %d %s, want \"worker_slices\":true", RootfsReadyPath, status, body)
	}
	if ok, err := f.client(t).RootfsWorkerSlices(context.Background()); err != nil || !ok {
		t.Errorf("RootfsWorkerSlices = %v, %v, want true", ok, err)
	}
	// A box that is not ready says it as well.
	f.srv.setRootfsReport(ProbeReport{Ready: false, Lines: []VerdictLine{{Check: "root-image", Verdict: "fail"}}})
	status, body = f.do(t, http.MethodGet, RootfsReadyPath, nil)
	if status != 503 || !strings.Contains(body, `"worker_slices":true`) {
		t.Errorf("a box not ready answered %d %s, want 503 with \"worker_slices\":true", status, body)
	}
	if ok, err := f.client(t).RootfsWorkerSlices(context.Background()); err != nil || !ok {
		t.Errorf("RootfsWorkerSlices on a box not ready = %v, %v, want true", ok, err)
	}
	// A control service from before process sizes: no field, no capability.
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"sandbox":"systemd","ready":true,"lines":[]}`)
	}))
	defer old.Close()
	addr := old.Listener.Addr().String()
	c := &Client{Path: addr, Dial: func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}}
	if ok, err := c.RootfsWorkerSlices(context.Background()); err != nil || ok {
		t.Errorf("RootfsWorkerSlices against a body without the field = %v, %v, want false", ok, err)
	}
}

// The agent's verb: worker_memory_max on the wire, the slice in the answer.
func TestCappedWorkerClientStart(t *testing.T) {
	f, _ := cappedWorkerBox(t, allowOneSource)
	unit, slice := f.answerCappedStart(t, "sidekiq")
	resp, err := f.client(t).StartRootfsWorkerSized(context.Background(), f.host, "sidekiq", size4g, size12g, f.img("sidekiq"))
	if err != nil || resp.Slice != slice || resp.Unit != unit {
		t.Fatalf("StartRootfsWorkerSized = %+v, %v, want slice %s", resp, err, slice)
	}
	// A refusal before systemctl start is typed as StartRootfsWorker's is.
	f.srv.Fleet.Fleet = false
	if _, err := f.client(t).StartRootfsWorkerSized(context.Background(), f.host, "sidekiq", cgroup.TierChildren.MemoryMax, size12g, f.img("sidekiq")); !errors.Is(err, ErrStartRefused) {
		t.Errorf("a refused capped start = %v, want ErrStartRefused", err)
	}
}
