package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http/httputil"
	"net/url"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAgentArmsHAPlacement(t *testing.T) {
	src, err := os.ReadFile("agent.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	call := "armHAPlacement(svc, PageOperator)"
	if strings.Count(body, call) != 1 {
		t.Fatal("agent must arm the same Service once")
	}
	at := strings.Index(body, call)
	for _, after := range []string{"startupDone = activatorStart{", "Start:   svc.Start,", "go edgesFileLoop("} {
		pos := strings.Index(body, after)
		if pos < 0 || pos < at {
			t.Fatalf("arming must precede %q", after)
		}
	}
	if at < strings.Index(body, "svc = activator.New(") {
		t.Fatal("armed before creation")
	}
}
func TestHAPlacementPageWiring(t *testing.T) {
	reg, _, svc, _ := wakeFixture(t, "shop.example.com", time.Hour, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	type page struct {
		level, subject, body string
		remaining            time.Duration
	}
	got := make(chan page, 2)
	armHAPlacementWitness(svc, func(ctx context.Context, level, subject, body string) error {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Error("no deadline")
		}
		got <- page{level, subject, body, time.Until(deadline)}
		return nil
	})
	t.Cleanup(func() { setHAAwakeApps(nil) })
	if haAwakeApps() == nil {
		t.Fatal("awake source not armed")
	}
	rt, err := reg.Get("shop.example.com")
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequest("GET", "http://shop.example.com/", nil), *rt, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	if rec.Code != 204 || haAwakeApps()["bab/app"] != 1 {
		t.Fatalf("source does not read the armed Service: status %d apps %v", rec.Code, haAwakeApps())
	}
	store := release.NewDirStore(t.TempDir())
	ident := edgesFile{Box: "box", Capabilities: []string{capRegionHA1}, Headroom: headroomFor([]string{capRegionHA1}, t.TempDir(), reg)}
	var last []byte
	if err := edgesFileWrite(context.Background(), store, reg, ident, "127.0.0.1", &last, true); err != nil {
		t.Fatal(err)
	}
	raw, _, err := store.Get(context.Background(), edgesFileKey("box"))
	if err != nil {
		t.Fatal(err)
	}
	var published edgesFile
	if err := json.Unmarshal(raw, &published); err != nil {
		t.Fatal(err)
	}
	if published.Headroom == nil || published.Headroom.Apps["bab/app"] != 1 {
		t.Fatalf("published Apps do not describe the armed Service: %s", raw)
	}

	if svc.OnHAOverCapacity == nil {
		t.Fatal("callback not armed")
	}
	svc.OnHAOverCapacity("ie", "shop.example.com", "b")
	select {
	case p := <-got:
		if p.level != "warning" || p.subject != "Region ie needs more capacity" || p.body != "Region ie is short on spare capacity. Instance shop.example.com is waking on b. Add capacity to the region." || p.remaining <= 0 || p.remaining > 5*time.Second {
			t.Fatalf("page %+v", p)
		}
	case <-time.After(time.Second):
		t.Fatal("no page")
	}
}

// TestHAPlacementLogsAFailedPage: a capacity page the sink refuses is
// logged, as the raw-secret page is (wireRawSecretPages). It used to be
// dropped with _ =, so a region could run short with no trace anywhere.
func TestHAPlacementLogsAFailedPage(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	t.Cleanup(func() { setHAAwakeApps(nil) })
	svc := &activator.Service{}
	armHAPlacement(svc, func(context.Context, string, string, string) error {
		return errors.New("sink unreachable")
	})
	svc.OnHAOverCapacity("ie", "shop.example.com", "b")
	if got := buf.String(); !strings.Contains(got, "shop.example.com") || !strings.Contains(got, "region ie capacity page failed: sink unreachable") {
		t.Fatalf("log = %q, want the failed capacity page", got)
	}
}

func armHAPlacementWitness(svc *activator.Service, sink func(context.Context, string, string, string) error) {
	if os.Getenv("RHASIM_MUTATE") == "placement-skips-arm" {
		return
	}
	armHAPlacement(svc, func(ctx context.Context, level, subject, body string) error {
		if os.Getenv("RHASIM_MUTATE") == "placement-drops-page-subject" {
			subject = ""
		}
		return sink(ctx, level, subject, body)
	})
}

// The ordinary fixture checks registration and accepted page copy. The rootrunner
// build additionally executes the complete nested-launch witness in this test.
var coldPlacementProductionLaunch func(*testing.T)

func TestColdPlacementProductionWiring(t *testing.T) {
	TestHAPlacementPageWiring(t)
	if coldPlacementProductionLaunch != nil {
		coldPlacementProductionLaunch(t)
	}
}

func TestColdPlacementRequestBudget(t *testing.T) {
	testColdPlacementBudgetRows(t)
	for _, holder := range []string{"none", ""} {
		t.Run("holder="+holder, func(t *testing.T) { testColdPlacementRequestBudget(t, holder) })
	}
}
func testColdPlacementRequestBudget(t *testing.T, holder string) {
	f := newColdPlacementProcesses(t)
	a, b := f.box("leo"), f.box("sophie")
	s := f.snapshot("leo", "sophie")
	d := a.call(coldCommand{Op: "forward", Snapshot: s}).Decision
	observed := time.Now()
	if d.Ref != "sophie" || d.Kind != edge.Placement || a.reads() != 1 {
		t.Fatalf("cold choice %+v, ingress reads %d", d, a.reads())
	}
	f.expiredOwner("other", "i-other")
	if answer := b.call(coldCommand{Op: "acquire"}); answer.Error == "" {
		t.Fatal("receiver took an unconfirmed expired owner")
	}
	a.call(coldCommand{Op: "note", Result: edge.ForwardResult{Ref: d.Ref, Gen: d.Gen, PeerGen: d.PeerGen, Kind: d.Kind, Outcome: edge.ForwardDone, Status: 503, Holder: holder}})
	for i := 0; i < 2; i++ {
		if next := a.call(coldCommand{Op: "forward", Snapshot: s}).Decision; next.Ref != "" || next.Refuse || next.Unavailable {
			t.Fatal("next request did not preserve Base recovery", next)
		}
		if answer := a.call(coldCommand{Op: "acquire"}); answer.Error == "" {
			t.Fatal("survivor took an unconfirmed expired owner")
		}
	}
	if a.reads() != 3 || b.reads() != 1 || f.writes() != 0 {
		t.Fatalf("refusal budget: ingress %d GET, receiver %d GET, %d PUT", a.reads(), b.reads(), f.writes())
	}

	time.Sleep(time.Until(observed.Add(10*time.Second + 100*time.Millisecond)))
	a.call(coldCommand{Op: "forward", Snapshot: s})
	if a.reads() != 4 {
		t.Fatalf("original observation deadline did not cause exactly one re-read: %d", a.reads())
	}
}

func TestColdPlacementConditionalAcquireProcessIsolation(t *testing.T) {
	f := newColdPlacementProcesses(t)
	a, b := f.box("leo"), f.box("sophie")
	s := f.snapshot("leo", "sophie")
	other := f.snapshot("sophie", "leo")
	if d := a.call(coldCommand{Op: "forward", Snapshot: s}).Decision; d.Ref != "sophie" {
		t.Fatal(d)
	}
	if d := b.call(coldCommand{Op: "forward", Snapshot: other}).Decision; d.Ref != "leo" {
		t.Fatal(d)
	}
	answers := make(chan coldAnswer, 2)
	go func() { answers <- a.call(coldCommand{Op: "acquire"}) }()
	go func() { answers <- b.call(coldCommand{Op: "acquire"}) }()
	first, second := <-answers, <-answers
	if (first.Error == "") == (second.Error == "") || !first.HA && !second.HA {
		t.Fatalf("conditional acquire did not elect one HA owner: %+v %+v", first, second)
	}
}

const coldPlacementHost = "shop.example.com"

type coldCommand struct {
	Op       string
	Legacy   bool
	Snapshot boxchoice.WakeSnapshot
	Result   edge.ForwardResult
}
type coldAnswer struct {
	Decision edge.ForwardDecision
	Error    string
	HA       bool
	Status   int
}
type coldPlacementProcesses struct {
	t         *testing.T
	store     string
	fixture   *locktest.LockFixture
	putCount  atomic.Int64
	listCount atomic.Int64
}
type coldGetPause struct {
	began, release chan struct{}
	once           sync.Once
}

type coldPlacementProcess struct {
	pause     atomic.Pointer[coldGetPause]
	t         *testing.T
	input     io.WriteCloser
	output    *json.Decoder
	getCount  atomic.Int64
	putCount  atomic.Int64
	listCount atomic.Int64
}

func newColdPlacementProcesses(t *testing.T) *coldPlacementProcesses {
	t.Helper()
	f := &coldPlacementProcesses{t: t, store: t.TempDir(), fixture: locktest.NewLockFixture(t)}
	rec := provision.Record{Schema: 1, Host: coldPlacementHost, Account: "bab", App: "shop", Channel: "stable", HA: true, CreatedAt: time.Now().UTC()}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := release.NewDirStore(f.store).Put(t.Context(), provision.RecordKey(rec.Account, rec.App, rec.Host), raw, ""); err != nil {
		t.Fatal(err)
	}
	return f
}
func (f *coldPlacementProcesses) snapshot(self, peer string) boxchoice.WakeSnapshot {
	s := boxchoice.WakeSnapshot{Enabled: true, Usable: true, Self: self, Region: "ie", Running: map[string]boxchoice.Load{}}
	for i, ref := range []string{self, peer} {
		s.Serving = append(s.Serving, boxchoice.Candidate{BoxID: ref, Generation: time.Now().UTC().Format(time.RFC3339), MemFreeMiB: int64(300 + 500*i), MemTotalMiB: 1000, DiskFreeMiB: 500, DiskTotalMiB: 1000})
	}
	return s
}
func (f *coldPlacementProcesses) expiredOwner(ref, iid string) {
	raw, err := json.Marshal(hafresh.Lock{Generation: 1, Owner: hafresh.OwnerFor(hafresh.Self{Ref: ref, IID: iid}, 123, true), ExpiresAt: time.Now().Add(-time.Minute)})
	if err != nil {
		f.t.Fatal(err)
	}
	f.fixture.PutLock("instances/"+coldPlacementHost, raw)
}
func (f *coldPlacementProcesses) writes() int64 { return f.putCount.Load() }
func (f *coldPlacementProcesses) box(ref string) *coldPlacementProcess {
	t := f.t
	t.Helper()
	b := &coldPlacementProcess{t: t}
	endpoint, err := url.Parse(f.fixture.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(endpoint)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/lock.json") {
			if r.Method == "GET" {
				b.getCount.Add(1)
				if paused := b.pause.Swap(nil); paused != nil {
					close(paused.began)
					select {
					case <-paused.release:
					case <-r.Context().Done():
						return
					}
					w.Header().Set("Content-Type", "application/xml")
					w.WriteHeader(400)
					_, _ = io.WriteString(w, "<Error><Code>InvalidRequest</Code></Error>")
					return
				}
			}
			if r.Method == "PUT" {
				f.putCount.Add(1)
				b.putCount.Add(1)
			}
		}
		if r.Method == "GET" && r.URL.Query().Get("list-type") == "2" {
			b.listCount.Add(1)
			f.listCount.Add(1)
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	root := t.TempDir()
	log, err := os.Create(filepath.Join(root, "child.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	cmd := exec.Command(os.Args[0], "-test.run=^TestColdPlacementProcess$", "-test.timeout=45s")
	cmd.Dir = root
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.Getenv("TMPDIR"), "HOME=" + root, "COLD_PLACEMENT_BOX=" + ref, "COLD_PLACEMENT_STORE=" + f.store, "COLD_PLACEMENT_ROOT=" + root, "CARLOS_S3_ENDPOINT=" + server.URL, "AWS_ACCESS_KEY_ID=test-key", "AWS_SECRET_ACCESS_KEY=test-secret", "AWS_EC2_METADATA_DISABLED=true", "AWS_CONFIG_FILE=/nonexistent", "AWS_SHARED_CREDENTIALS_FILE=/nonexistent", "AWS_REGION=eu-west-1"}
	cmd.Stderr = log
	b.input, err = cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	b.output = json.NewDecoder(output)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		b.input.Close()
		timer := time.AfterFunc(5*time.Second, func() { _ = cmd.Process.Kill() })
		err := cmd.Wait()
		timer.Stop()
		if err != nil {
			raw, _ := os.ReadFile(log.Name())
			t.Errorf("%s child: %v: %s", ref, err, raw)
		}
	})
	if answer := b.call(coldCommand{Op: "ready"}); answer.Error != "" {
		t.Fatal(answer.Error)
	}
	return b
}
func (b *coldPlacementProcess) reads() int64 { return b.getCount.Load() }
func (b *coldPlacementProcess) call(command coldCommand) coldAnswer {
	if err := json.NewEncoder(b.input).Encode(command); err != nil {
		b.t.Error(err)
		return coldAnswer{Error: err.Error()}
	}
	var answer coldAnswer
	if err := b.output.Decode(&answer); err != nil {
		b.t.Error(err)
		return coldAnswer{Error: err.Error()}
	}
	return answer
}
func TestColdPlacementProcess(t *testing.T) {
	ref := os.Getenv("COLD_PLACEMENT_BOX")
	if ref == "" {
		t.Skip("child process payload")
	}
	root := os.Getenv("COLD_PLACEMENT_ROOT")
	reg, err := registry.Open(filepath.Join(root, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	cfg := activator.Config{Bucket: locktest.FixtureBucket, Region: "eu-west-1", Prefix: "instances", Idle: time.Hour, Record: func(ctx context.Context, rt registry.Route) (activator.RecordFacts, error) {
		rec, _, err := provision.FindRecordByHost(ctx, release.NewDirStore(os.Getenv("COLD_PLACEMENT_STORE")), rt.Host)
		if err != nil {
			return activator.RecordFacts{}, err
		}
		if rec == nil {
			return activator.RecordFacts{}, os.ErrNotExist
		}
		return activator.RecordFactsOf(*rec)
	}}
	lease.SetSelf(hafresh.Self{Ref: ref, IID: "i-" + ref, Account: "111122223333", Region: "eu-west-1"})
	if err := lease.SetObligationDir(filepath.Join(root, "obligations")); err != nil {
		t.Fatal(err)
	}
	data, run := filepath.Join(root, "data"), filepath.Join(root, "run")
	rt := registry.Route{Host: coldPlacementHost, Kind: "instance", Account: "bab", App: "shop", Status: "ready", Channel: "stable", HA: true, Provisioned: true, Hibernate: true, DBPath: provision.NestedDBPath(data, coldPlacementHost), Socket: filepath.Join(run, "instances", provision.InstanceID(coldPlacementHost), "app.sock")}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	backend := &activator.ExecBackend{ServedPools: (provision.ReconcileConfig{}).ServedPools, Cfg: cfg, Registry: reg, DataDir: data, RunDirOverride: run, Control: instancectl.NewClient(filepath.Join(root, "unused-control.sock"))}
	svc := activator.New(cfg, &activator.SplitBackend{Exec: backend, Unit: &activator.UnitBackend{}}, reg)
	if _, err := edge.New(reg, svc); err != nil {
		t.Fatal(err)
	}
	armHAPlacementWitness(svc, func(context.Context, string, string, string) error { return nil })
	decoder, encoder := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	var wakeDone chan coldAnswer
	var held activator.Lease
	defer func() {
		if held != nil {
			_ = held.Release(context.Background())
		}
	}()
	for {
		var command coldCommand
		if err := decoder.Decode(&command); err == io.EOF {
			return
		} else if err != nil {
			t.Fatal(err)
		}
		var answer coldAnswer
		switch command.Op {
		case "ready":
		case "begin":
			wakeDone = make(chan coldAnswer, 1)
			go func() {
				recorder := httptest.NewRecorder()
				request := httptest.NewRequest("GET", "http://"+rt.Host+"/", nil)
				svc.ServeHTTP(recorder, request.WithContext(t.Context()), rt, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
				wakeDone <- coldAnswer{Status: recorder.Code}
			}()
		case "wait-wake":
			if wakeDone == nil {
				answer.Error = "no pending wake"
			} else {
				answer = <-wakeDone
				wakeDone = nil
			}
		case "forward":
			requestRoute := rt
			if command.Legacy {
				requestRoute.HA = false
			}
			answer.Decision = svc.ForwardTarget(t.Context(), requestRoute, func() boxchoice.WakeSnapshot { return command.Snapshot })
		case "note":
			svc.NoteForward(rt.Host, command.Result)
		case "release":
			if held != nil {
				err = held.Release(t.Context())
				held = nil
				if err != nil {
					answer.Error = err.Error()
				}
			}
		case "acquire":
			var acquired activator.Lease
			acquired, err = backend.Acquire(t.Context(), rt)
			if err == nil {
				held = acquired
			}
			if err != nil {
				answer.Error = err.Error()
			} else if ha, ok := held.(interface{ HA() bool }); ok {
				answer.HA = ha.HA()
			}
		default:
			answer.Error = fmt.Sprintf("unknown child operation %q", command.Op)
		}
		if err := encoder.Encode(answer); err != nil {
			t.Fatal(err)
		}
	}
}
