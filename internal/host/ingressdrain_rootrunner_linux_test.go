//go:build linux && rootrunner

package host

// W6 ingress drain, root runner witness (spec §9 "Root runner, real
// systemd", §5.2, §5.3). It runs the region HA terminate fixture
// (haterminate_rootrunner_linux_test.go, newColdRootHarness "terminate"):
// the real agent under the production carlos-edge.service and guard, a real
// HA tenant in a carlos-instance-gen@ unit, and the production
// carlos-edge-drain.service with its edge Upholds= and tenant Before=. The
// agent is a fixed box (CARLOS_GROUP_ADMISSION=1, not a group member) with
// region HA on and CARLOS_INGRESS_TARGET_GROUPS naming two syntactically
// valid target groups in the runner's own account and region, read from
// IMDS.
//
// The runner has no NLB. The agent process is this test binary, so the
// fake target health reader replaces the package's newIngressReader seam
// in that process only (ingressRootArmFake, armed by an environment key the
// fixture writes into host.env); no production code changes. The fake
// reports the box healthy with one healthy peer until 10 s after the drain
// builds its reader (the drain's start), then unhealthy; both target
// groups keep unhealthy connections (termination off, 300 s draining).
//
// Evidence comes from the journal (PID 1's structured unit messages and the
// drain unit's own output) and from a request loop this process runs
// against the edge on 127.0.0.1:443. Network: IMDS only, plus loopback.
//
// Run each top-level test alone, on a fresh runner: each claims the
// fixture's exclusive paths and units.

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/ingresshealth"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

const (
	ingressRootMode      = "ingress-drain"
	ingressRootFakeEnv   = "W6_INGRESS_ROOT_FAKE"
	ingressRootDrainUnit = "carlos-edge-drain.service"
	ingressRootEdgeUnit  = "carlos-edge.service"
	// The fake turns the box unhealthy this long after the drain starts.
	ingressRootUnhealthyAfter = 10 * time.Second
)

// systemd's catalogue message ids for unit job messages.
const (
	sdUnitStopping = "de5b426a63be47a7b6ac3eaac82e2f6f"
	sdUnitStopped  = "9d1aaa27d60140bd96365438aad20286"
	sdUnitSuccess  = "7ad2d189f7e94e70a38c781354912448"
	sdUnitFailed   = "d9b373ed55a64feb8242e02dbe79a49c"
)

// The drain unit's ExecStop runs /opt/carlos/carlos __ingress-drain, and
// /opt/carlos/carlos is this test binary in the fixture: dispatch the
// production entry before the testing package parses anything.
func init() {
	if len(os.Args) >= 2 && os.Args[1] == "__ingress-drain" {
		os.Exit(RunIngressDrain(os.Args[2:], os.Stdout))
	}
}

// ingressRootFake is the target health the runner's agent reads.
type ingressRootFake struct {
	start  time.Time
	groups []string
}

func (f *ingressRootFake) Withdrawn(_ context.Context, self ingresshealth.Self) (ingresshealth.Verdict, error) {
	state := ingresshealth.StateHealthy
	if time.Since(f.start) >= ingressRootUnhealthyAfter {
		state = ingresshealth.StateUnhealthy
	}
	var v ingresshealth.Verdict
	for _, tg := range f.groups {
		g := ingresshealth.Group{TargetGroup: tg, OtherHealthy: 1}
		for _, port := range self.Ports {
			g.Self = append(g.Self, ingresshealth.Entry{Port: port, State: state})
		}
		v.Groups = append(v.Groups, g)
	}
	return v, nil
}

func (f *ingressRootFake) Retention(context.Context) ([]ingresshealth.Retention, error) {
	var out []ingresshealth.Retention
	for _, tg := range f.groups {
		out = append(out, ingresshealth.Retention{TargetGroup: tg, TerminationOff: true, DrainingInterval: 300 * time.Second})
	}
	return out, nil
}

// ingressRootQueue is an empty termination queue: no box in the fixture
// is ever terminated. Receive waits like a short long poll, so the
// consumer does not spin.
type ingressRootQueue struct{}

func (ingressRootQueue) Receive(ctx context.Context, _ time.Duration) ([]hadeparture.Message, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(time.Second):
		return nil, nil
	}
}

func (ingressRootQueue) Delete(context.Context, string) error { return nil }

// ingressRootArmFake runs in the agent process (terminateRootAgent). Fixed
// admission waits for the termination consumer's first receive
// (TerminationStarted); production reads SQS through
// CARLOS_TERMINATION_QUEUE_URL, which the runner cannot have, so the
// rootrunner-tagged seam supplies an empty queue. The consumer's journal and
// proof-store checks still run against the fixture's stores.
func ingressRootArmFake() {
	// The departure controller needs a deployment bucket name, which this
	// agent (on a deployment directory) clears; the seam gives it the
	// fixture's control bucket, to the controller only.
	rootrunnerDepartureBucket = os.Getenv("CARLOS_DEPLOYMENT_BUCKET")
	if rootrunnerDepartureBucket == "" {
		rootrunnerDepartureBucket = "deployment"
	}
	var asked atomic.Int64
	rootrunnerDepartureQueue = func(context.Context) (hadeparture.Queue, error) {
		if asked.Add(1) == 1 {
			log.Printf("ingress root fixture: termination queue asked for; answering an empty queue")
		}
		return ingressRootQueue{}, nil
	}
	go ingressRootWatchDepartures(time.Now(), &asked)
	newIngressReader = func(_ context.Context, region string, groups []string) (ingresshealth.Reader, error) {
		log.Printf("ingress root fixture: fake target health for %d group(s) in %s: healthy until %s from now, then unhealthy", len(groups), region, ingressRootUnhealthyAfter)
		return &ingressRootFake{start: time.Now(), groups: groups}, nil
	}
}

// ingressRootDepartureBound is how long after the agent's start the
// termination consumer has to start (fixed admission's TerminationStarted).
// Arming waits for the activator, about 30 s in on the runner.
const ingressRootDepartureBound = 75 * time.Second

// ingressRootWatchDepartures runs in the agent process and says, once, in
// the journal whether the termination consumer started, and if not why:
// never armed (armHADepartures stored no controller), or armed and not
// started (its last notice, and whether it got as far as the queue). The
// test fails at once on the negative lines.
func ingressRootWatchDepartures(began time.Time, asked *atomic.Int64) {
	for {
		c := metricsDepartures.Load()
		if c != nil {
			select {
			case <-c.consumer.Started():
				log.Printf("ingress root fixture: termination consumer started")
				return
			default:
			}
		}
		if time.Since(began) > ingressRootDepartureBound {
			if c == nil {
				log.Printf("ingress root fixture: termination consumer never armed: no departure controller after %s (CARLOS_REGION_HA=%q, self %+v)", ingressRootDepartureBound, os.Getenv("CARLOS_REGION_HA"), lease.CurrentSelf())
				return
			}
			c.telemetry.mu.Lock()
			notice := c.telemetry.sample.Error
			c.telemetry.mu.Unlock()
			// The consumer logs every failed start; silence means a call that
			// never returned. Its goroutines' stacks name the call.
			stacks := make([]byte, 4<<20)
			stacks = stacks[:runtime.Stack(stacks, true)]
			var keep []string
			for _, g := range strings.Split(string(stacks), "\n\n") {
				if strings.Contains(g, "hadeparture") || strings.Contains(g, "departure") {
					keep = append(keep, g)
				}
			}
			dump := strings.Join(keep, "\n\n")
			if len(dump) > 16<<10 {
				dump = dump[:16<<10]
			}
			log.Printf("ingress root fixture: termination consumer armed but not started after %s: last notice %q, queue asked %d time(s), running %t; departure goroutines:\n%s", ingressRootDepartureBound, notice, asked.Load(), c.consumer.Running(), dump)
			return
		}
		time.Sleep(time.Second)
	}
}

// ingressRootEnv arms the drain in the fixture's host.env (spec §4.1): a
// fixed box (tenant admission the fixed kind), region HA on (the fixture
// already sets it), and target groups in the runner's own account and
// region. Fixed admission needs the change index and the protected region
// config its role reader reads (boxroles.go); with no role records the box
// serves.
func ingressRootEnv(t *testing.T, env map[string]string) {
	t.Helper()
	_, account, region, err := readIdentity(&http.Client{Timeout: 5 * time.Second}, imdsBase)
	lifecycleCheck(t, "runner identity", err)
	groups := []string{
		fmt.Sprintf("arn:aws:elasticloadbalancing:%s:%s:targetgroup/w6-root-https/0123456789abcdef", region, account),
		fmt.Sprintf("arn:aws:elasticloadbalancing:%s:%s:targetgroup/w6-root-http/fedcba9876543210", region, account),
	}
	parsed, err := ingresshealth.ParseTargetGroups(strings.Join(groups, ","), account, region)
	lifecycleCheck(t, "fixture target groups", err)
	if len(parsed) != 2 {
		t.Fatalf("fixture target groups: %v", parsed)
	}
	// terminateRootAgent is the agent entry for this fixture.
	env["COLD_ROOT_MODE"] = "terminate"
	env[ingressRootFakeEnv] = "1"
	env["CARLOS_GROUP_ADMISSION"] = "1"
	env["CARLOS_CHANGE_INDEX"] = "read"
	env[ingressTargetGroupsKey] = strings.Join(groups, ",")
	path := roleRegionConfigPath
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	lifecycleCheck(t, "exclusive region config", err)
	_, err = f.WriteString(`{"v":1,"region_code":"ie","placement":"ie"}` + "\n")
	lifecycleCheck(t, "region config", errors.Join(err, f.Close()))
}

// ingressRootPrereqs checks what the witness decides (spec §5.2): the
// drain unit is kept started by the edge's Upholds=, which needs systemd
// 249 or later.
func ingressRootPrereqs(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("requires the designated throwaway root runner")
	}
	out, err := exec.Command("systemctl", "--version").Output()
	lifecycleCheck(t, "systemd version", err)
	fields := strings.Fields(string(out))
	if len(fields) < 2 || fields[0] != "systemd" {
		t.Fatalf("systemd version: %q", out)
	}
	v, err := strconv.Atoi(fields[1])
	lifecycleCheck(t, "systemd version number", err)
	t.Logf("systemd %d", v)
	if v < 249 {
		t.Fatalf("systemd %d has no Upholds=; spec §5.2 needs Wants= on this image", v)
	}
}

// ingressRootFixture is the running fixture: the agent, its tenant awake
// and the drain unit up.
type ingressRootFixture struct {
	t       *testing.T
	f       *coldRootHarness
	request *http.Request
}

func newIngressRootFixture(t *testing.T) *ingressRootFixture {
	ingressRootPrereqs(t)
	f := newColdRootHarness(t, ingressRootMode)
	req, err := http.NewRequest("GET", "https://"+lifecycleHost+"/", nil)
	lifecycleCheck(t, "request template", err)
	coldRootAuthorize(t, req)
	x := &ingressRootFixture{t: t, f: f, request: req}
	x.awaitServing("first wake", time.Time{})
	return x
}

// awaitServing waits for the tenant to answer through the edge (admission
// open, tenant awake), and for the drain unit to be active.
func (x *ingressRootFixture) awaitServing(why string, since time.Time) {
	t := x.t
	t.Helper()
	ingressRootAwaitAdmission(t, why, since)
	client := coldRootClient(t, "127.0.0.1:443")
	defer client.CloseIdleConnections()
	deadline := time.Now().Add(3 * time.Minute)
	last := ""
	for {
		ok, detail := ingressRootGet(client, x.request)
		if ok {
			break
		}
		last = detail
		if time.Now().After(deadline) {
			t.Fatalf("%s: tenant never served through the edge: %s\n%s", why, last, ingressRootAdmissionLog())
		}
		time.Sleep(time.Second)
	}
	ingressRootAwaitDrainActive(t, why)
	t.Logf("%s: tenant serving, drain unit active", why)
}

// ingressRootAwaitDrainActive waits for the drain unit to be active, which
// Upholds= on the edge brings about after every start of the edge.
func ingressRootAwaitDrainActive(t *testing.T, why string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		out, _ := exec.Command("systemctl", "is-active", ingressRootDrainUnit).Output()
		if strings.TrimSpace(string(out)) == "active" {
			break
		}
		if time.Now().After(deadline) {
			status, _ := exec.Command("systemctl", "status", "--no-pager", ingressRootDrainUnit).CombinedOutput()
			t.Fatalf("%s: drain unit not active (Upholds=): %s\n%s", why, out, status)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// ingressRootAwaitAdmission fails fast when fixed admission does not open
// within 90 s of the agent's start (since; zero for this boot's first
// start), naming the admission's last waiting line.
func ingressRootAwaitAdmission(t *testing.T, why string, since time.Time) {
	t.Helper()
	deadline := time.Now().Add(ingressRootDepartureBound + 45*time.Second)
	for {
		args := []string{"-b", "--no-pager", "-o", "cat", "-u", ingressRootEdgeUnit}
		if !since.IsZero() {
			args = append(args, "--since", since.UTC().Format("2006-01-02 15:04:05")+" UTC")
		}
		out, _ := exec.Command("journalctl", args...).Output()
		open, waiting := false, ""
		for _, l := range strings.Split(string(out), "\n") {
			switch {
			case strings.Contains(l, "tenant admission is open"):
				open = true
			case strings.Contains(l, "tenant admission is closed for shutdown"):
				open = false
			case strings.Contains(l, "tenant admission is still closed") || strings.Contains(l, "tenant admission is closed."):
				waiting = l
			case strings.Contains(l, "ingress root fixture: termination consumer never armed") || strings.Contains(l, "ingress root fixture: termination consumer armed but not started"):
				// The line is followed by the consumer's goroutine stacks.
				tail, _ := exec.Command("journalctl", "-b", "--no-pager", "-o", "cat", "-u", ingressRootEdgeUnit, "-n", "300").CombinedOutput()
				t.Fatalf("%s: fixed admission cannot open: %s\n%s\nedge journal tail:\n%s", why, l, ingressRootAdmissionLog(), tail)
			}
		}
		if open {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: fixed admission did not open within %s; last: %q\n%s", why, ingressRootDepartureBound+45*time.Second, waiting, ingressRootAdmissionLog())
		}
		time.Sleep(time.Second)
	}
}

func ingressRootAdmissionLog() string {
	out, _ := exec.Command("journalctl", "-b", "--no-pager", "-u", ingressRootEdgeUnit, "-n", "400").CombinedOutput()
	var keep []string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.Contains(l, "admission") || strings.Contains(l, "ingress") || strings.Contains(l, "change index") || strings.Contains(l, "role") || strings.Contains(l, "Termination") || strings.Contains(l, "departure") {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}

func ingressRootGet(client *http.Client, tmpl *http.Request) (bool, string) {
	resp, err := client.Do(tmpl.Clone(context.Background()))
	if err != nil {
		return false, err.Error()
	}
	return ingressRootRead(resp)
}

// tenantUnits is every unit bound to the edge other than the drain unit:
// the spec's tenant units (§5.2). The awake tenant's generation unit must
// be among them, and the drain unit must be bound too.
func (x *ingressRootFixture) tenantUnits() map[string]bool {
	t := x.t
	t.Helper()
	out, err := exec.Command("systemctl", "show", ingressRootEdgeUnit, "-p", "BoundBy", "--value").Output()
	lifecycleCheck(t, "edge BoundBy", err)
	units := map[string]bool{}
	drain, gen := false, false
	for _, u := range strings.Fields(string(out)) {
		if u == ingressRootDrainUnit {
			drain = true
			continue
		}
		units[u] = true
		if strings.HasPrefix(u, "carlos-instance-gen@") {
			if active, _ := exec.Command("systemctl", "is-active", u).Output(); strings.TrimSpace(string(active)) == "active" {
				gen = true
			}
		}
	}
	if !drain || !gen {
		t.Fatalf("edge BoundBy %q: want the drain unit and an active tenant generation unit", out)
	}
	for u := range units {
		before, err := exec.Command("systemctl", "show", u, "-p", "Before", "--value").Output()
		lifecycleCheck(t, "tenant Before", err)
		if !slices.Contains(strings.Fields(string(before)), ingressRootDrainUnit) {
			t.Fatalf("tenant unit %s is not Before= the drain unit: %q", u, before)
		}
	}
	t.Logf("tenant units: %v", ingressRootKeys(units))
	return units
}

func ingressRootKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// IngressRootSample is one request of the loop. Wrote is when the client
// first finished writing the request without error (httptrace
// WroteRequest): the dispatch evidence for a request that spans step 3.
// Client write completion is the closest observable to the server's
// dispatch that this process has; the server's own read is not visible
// from here. Unfinished marks a request
// still outstanding when the loop's bounded wait ran out.
type IngressRootSample struct {
	Start      time.Time `json:"start"`
	Wrote      time.Time `json:"wrote,omitzero"`
	End        time.Time `json:"end,omitzero"`
	OK         bool      `json:"ok"`
	Close      bool      `json:"close"`
	Unfinished bool      `json:"unfinished,omitempty"`
	Detail     string    `json:"detail,omitempty"`
}

// ingressRootBody is the most of a response body the loop reads; the
// tenant answers 16 bytes.
const ingressRootBody = 4096

// ingressRootRead reads a response to EOF (bounded) and says whether it is
// the tenant's answer, and if not why.
func ingressRootRead(resp *http.Response) (bool, string) {
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, ingressRootBody+1))
	switch {
	case err != nil:
		return false, fmt.Sprintf("%d: reading the body: %v", resp.StatusCode, err)
	case len(body) > ingressRootBody:
		return false, fmt.Sprintf("%d: body over %d bytes", resp.StatusCode, ingressRootBody)
	case resp.StatusCode != 200 || string(body) != "lifecycle tenant":
		return false, fmt.Sprintf("%d %q", resp.StatusCode, body)
	}
	return true, ""
}

// ingressRootLoop is the request loop through the edge: two workers, each
// one request at a time. Stopping it stops new requests only: every
// request already sent is waited for (bounded), so none drops out of the
// record.
type ingressRootLoop struct {
	mu       sync.Mutex
	samples  []IngressRootSample
	inflight map[int]*ingressRootFlight
	stopping chan struct{}
	once     sync.Once
	wg       sync.WaitGroup
}

// ingressRootFlight is a request in flight. wrote (Unix ns, 0 until the
// client has written the request) is set from the transport's goroutine.
type ingressRootFlight struct {
	start time.Time
	wrote atomic.Int64
}

// noteWrote keeps the first successful write only. A failed write sets
// nothing, and a later write (the transport's retry on a new connection,
// which may come after step 3) never replaces an earlier one, so a
// request written before step 3 stays counted whatever its retry did.
func (f *ingressRootFlight) noteWrote(info httptrace.WroteRequestInfo, at time.Time) {
	if info.Err == nil {
		f.wrote.CompareAndSwap(0, at.UnixNano())
	}
}

func (f *ingressRootFlight) wroteAt() time.Time {
	if ns := f.wrote.Load(); ns != 0 {
		return time.Unix(0, ns)
	}
	return time.Time{}
}

// ingressRootLoopWait bounds the wait for outstanding requests: past the
// clients' own 40 s timeout.
const ingressRootLoopWait = 45 * time.Second

func (x *ingressRootFixture) startLoop() *ingressRootLoop {
	l := &ingressRootLoop{inflight: map[int]*ingressRootFlight{}, stopping: make(chan struct{})}
	for w := range 2 {
		client := coldRootClient(x.t, "127.0.0.1:443")
		client.Timeout = 40 * time.Second
		l.wg.Add(1)
		go func() {
			defer l.wg.Done()
			defer client.CloseIdleConnections()
			for {
				select {
				case <-l.stopping:
					return
				default:
				}
				f := &ingressRootFlight{start: time.Now()}
				l.mu.Lock()
				l.inflight[w] = f
				l.mu.Unlock()
				trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) { f.noteWrote(info, time.Now()) }}
				// Not the stop's context: a request already sent runs to
				// its answer or the client's timeout.
				req := x.request.Clone(httptrace.WithClientTrace(context.Background(), trace))
				resp, err := client.Do(req)
				done := IngressRootSample{Start: f.start}
				if err != nil {
					done.Detail = err.Error()
				} else {
					done.Close = resp.Close
					done.OK, done.Detail = ingressRootRead(resp)
				}
				done.Wrote, done.End = f.wroteAt(), time.Now()
				l.mu.Lock()
				delete(l.inflight, w)
				l.samples = append(l.samples, done)
				l.mu.Unlock()
				select {
				case <-l.stopping:
					return
				case <-time.After(50 * time.Millisecond):
				}
			}
		}()
	}
	x.t.Cleanup(func() { l.finish() })
	return l
}

// finish stops new requests, waits up to ingressRootLoopWait for the
// outstanding ones, and returns every sample. A request still outstanding
// at the bound is recorded unfinished, which is a failure.
func (l *ingressRootLoop) finish() []IngressRootSample {
	l.once.Do(func() { close(l.stopping) })
	waited := make(chan struct{})
	go func() { l.wg.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(ingressRootLoopWait):
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := append([]IngressRootSample(nil), l.samples...)
	for _, f := range l.inflight {
		out = append(out, IngressRootSample{Start: f.start, Wrote: f.wroteAt(), Unfinished: true, Detail: fmt.Sprintf("still outstanding after %s", ingressRootLoopWait)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out
}

// checkIngressRootLoop is spec §9's "request loop at 0 failures until step
// 3" (step 3 begins at the report's wait_ended_at):
//   - a request that ended before step 3 must have succeeded, whatever it
//     met (a 503, a reset);
//   - a request that started before step 3 and ended after it, or never
//     ended, must have succeeded if the client had first finished writing
//     it without error before step 3: it was the box's to answer (§3). Only
//     one with no successful write before step 3 is the incomplete-header
//     case §3 leaves out, and is only logged;
//   - a request that started at or after step 3 is not counted.
//
// Requests must also have been served during the drain, with
// Connection: close (step 1).
type ingressRootLoopCounts struct {
	failed, excluded        []IngressRootSample
	before, during, closing int
}

func classifyIngressRootLoop(samples []IngressRootSample, step1, step3 time.Time) ingressRootLoopCounts {
	var c ingressRootLoopCounts
	for _, s := range samples {
		if !s.Start.Before(step3) {
			continue
		}
		if !s.OK {
			ended := !s.Unfinished && s.End.Before(step3)
			dispatched := !s.Wrote.IsZero() && s.Wrote.Before(step3)
			if ended || dispatched {
				c.failed = append(c.failed, s)
			} else {
				c.excluded = append(c.excluded, s)
			}
			continue
		}
		if s.Start.Before(step1) {
			c.before++
		} else {
			c.during++
			if s.Close {
				c.closing++
			}
		}
	}
	return c
}

func checkIngressRootLoop(t *testing.T, samples []IngressRootSample, rep *ingressReport) {
	t.Helper()
	step3 := *rep.WaitEndedAt
	c := classifyIngressRootLoop(samples, *rep.HealthFailedAt, step3)
	for _, s := range c.excluded {
		t.Logf("not counted (not fully sent before step 3, spec §3): %+v", s)
	}
	failed, before, during, closing := c.failed, c.before, c.during, c.closing
	t.Logf("request loop: %d sample(s); started before step 3: %d served before the drain, %d during it (%d with Connection: close), %d failed, %d not counted", len(samples), before, during, closing, len(failed), len(c.excluded))
	if len(failed) > 0 {
		if len(failed) > 5 {
			failed = failed[:5]
		}
		t.Fatalf("requests failed before step 3 (%s): %+v", step3.Format(time.RFC3339Nano), failed)
	}
	if before == 0 || during < 5 || closing == 0 {
		t.Fatalf("request loop too thin to witness the drain: before=%d during=%d closing=%d", before, during, closing)
	}
}

// journalEntry is one journalctl -o json record, the fields read here.
type journalEntry struct {
	At        time.Time
	MessageID string
	Unit      string // UNIT=, the unit PID 1 writes about
	Source    string // _SYSTEMD_UNIT=, the unit that wrote it
	PID       string
	Message   string
}

// ingressRootJournal reads PID 1's records and the edge's and drain unit's
// own output, from since on, in the journal's order. Extra args select the
// boot (-b, -b -1).
func ingressRootJournal(t *testing.T, since time.Time, boot ...string) []journalEntry {
	t.Helper()
	_ = exec.Command("journalctl", "--sync").Run()
	args := append([]string{"--no-pager", "-o", "json", "--since", since.Add(-2*time.Second).UTC().Format("2006-01-02 15:04:05") + " UTC"}, boot...)
	args = append(args, "_PID=1", "+", "_SYSTEMD_UNIT="+ingressRootDrainUnit, "_SYSTEMD_UNIT="+ingressRootEdgeUnit)
	out, err := exec.Command("journalctl", args...).Output()
	lifecycleCheck(t, "journal", err)
	var entries []journalEntry
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var raw map[string]json.RawMessage
		if json.Unmarshal(sc.Bytes(), &raw) != nil {
			continue
		}
		field := func(k string) string {
			v, ok := raw[k]
			if !ok {
				return ""
			}
			var s string
			if json.Unmarshal(v, &s) == nil {
				return s
			}
			var b []byte
			var ints []int
			if json.Unmarshal(v, &ints) == nil {
				for _, i := range ints {
					b = append(b, byte(i))
				}
				return string(b)
			}
			return ""
		}
		us, err := strconv.ParseInt(field("__REALTIME_TIMESTAMP"), 10, 64)
		if err != nil {
			continue
		}
		e := journalEntry{At: time.UnixMicro(us), MessageID: field("MESSAGE_ID"), Unit: field("UNIT"), Source: field("_SYSTEMD_UNIT"), PID: field("_PID"), Message: field("MESSAGE")}
		if e.At.Before(since) {
			continue
		}
		entries = append(entries, e)
	}
	lifecycleCheck(t, "journal scan", sc.Err())
	return entries
}

func (e journalEntry) pid1(id, unit string) bool {
	return e.PID == "1" && e.MessageID == id && e.Unit == unit
}

// ingressRootStop is one stop of the edge as the journal shows it.
type ingressRootStop struct {
	DrainStopping, DrainEnd  time.Time
	TenantStop, EdgeStopping time.Time
	TenantUnit               string
	Lines                    []string // the drain unit's own output
	Report                   *ingressReport
	ReportAt                 time.Time
}

// ingressRootOrder reads one stop of the edge from entries and checks spec
// §9's order: the drain unit's ExecStop ended before any tenant unit's
// first stop and before the edge's SIGTERM (its stop job: the edge has no
// ExecStop, so systemd signals it as the job starts). With killed set the
// edge died first: there is no edge stop job, and the drain must have ended
// within a second, having found the agent gone.
func ingressRootOrder(t *testing.T, entries []journalEntry, tenants map[string]bool, killed bool) ingressRootStop {
	t.Helper()
	var s ingressRootStop
	stopIdx, endIdx, tenantIdx, edgeIdx := -1, -1, -1, -1
	for i, e := range entries {
		switch {
		case stopIdx < 0 && e.pid1(sdUnitStopping, ingressRootDrainUnit):
			stopIdx, s.DrainStopping = i, e.At
		case stopIdx >= 0 && endIdx < 0 && (e.pid1(sdUnitSuccess, ingressRootDrainUnit) || e.pid1(sdUnitStopped, ingressRootDrainUnit) || e.pid1(sdUnitFailed, ingressRootDrainUnit)):
			endIdx, s.DrainEnd = i, e.At
		case tenantIdx < 0 && e.PID == "1" && e.MessageID == sdUnitStopping && tenants[e.Unit]:
			tenantIdx, s.TenantStop, s.TenantUnit = i, e.At, e.Unit
		case edgeIdx < 0 && e.pid1(sdUnitStopping, ingressRootEdgeUnit):
			edgeIdx, s.EdgeStopping = i, e.At
		}
		if e.Source == ingressRootDrainUnit && e.PID != "1" && stopIdx >= 0 && endIdx < 0 {
			s.Lines = append(s.Lines, e.Message)
			if js, ok := strings.CutPrefix(e.Message, "ingress drain report: "); ok {
				var rep ingressReport
				lifecycleCheck(t, "drain report", json.Unmarshal([]byte(js), &rep))
				s.Report, s.ReportAt = &rep, e.At
			}
		}
	}
	t.Logf("journal: drain stopping %s, drain ended %s, first tenant stop %s (%s), edge stop job %s", ts(s.DrainStopping), ts(s.DrainEnd), ts(s.TenantStop), s.TenantUnit, ts(s.EdgeStopping))
	for _, l := range s.Lines {
		t.Logf("drain unit: %s", l)
	}
	if stopIdx < 0 || endIdx < 0 {
		t.Fatal("the journal shows no complete stop of the drain unit")
	}
	if tenantIdx < 0 {
		t.Fatal("the journal shows no stop of a tenant unit")
	}
	if tenantIdx < endIdx || s.TenantStop.Before(s.DrainEnd) {
		t.Fatalf("tenant unit %s began stopping at %s, before the drain's ExecStop ended at %s", s.TenantUnit, ts(s.TenantStop), ts(s.DrainEnd))
	}
	if killed {
		if took := s.DrainEnd.Sub(s.DrainStopping); took > time.Second {
			t.Fatalf("the drain took %s after the agent was killed; want under 1 s", took)
		}
		if s.Report != nil || !strings.Contains(strings.Join(s.Lines, "\n"), "not answering") {
			t.Fatalf("the drain after a kill must find the agent gone and run nothing: %q", s.Lines)
		}
		return s
	}
	if edgeIdx < 0 {
		t.Fatal("the journal shows no stop job for the edge")
	}
	if edgeIdx < endIdx || s.EdgeStopping.Before(s.DrainEnd) {
		t.Fatalf("the edge's stop (SIGTERM) began at %s, before the drain's ExecStop ended at %s", ts(s.EdgeStopping), ts(s.DrainEnd))
	}
	if s.Report == nil {
		t.Fatalf("the drain unit logged no report: %q", s.Lines)
	}
	rep := s.Report
	if rep.Result != "done" || rep.Verdict != ingressWithdrawn || rep.StartedAt == nil || rep.HealthFailedAt == nil || rep.WaitEndedAt == nil || rep.ListenersClosedAt == nil || rep.FinishedAt == nil {
		t.Fatalf("drain report: want done and withdrawn with every step's time: %+v", rep)
	}
	if len(rep.TargetGroups) != 2 {
		t.Fatalf("drain report target groups: %v", rep.TargetGroups)
	}
	// The fake withdraws the box 10 s after the drain starts; the settle
	// adds 10 s. Less than that means the drain did not wait for it.
	if waited := rep.WaitEndedAt.Sub(*rep.StartedAt); waited < 2*ingressRootUnhealthyAfter-time.Second {
		t.Fatalf("drain waited %s for the target groups; the fake needs 10 s and the settle 10 s more", waited)
	}
	if s.ReportAt.After(s.DrainEnd) || rep.FinishedAt.After(s.DrainEnd) {
		t.Fatalf("drain report at %s (finished %s) is after the drain unit's stop ended at %s", ts(s.ReportAt), ts(*rep.FinishedAt), ts(s.DrainEnd))
	}
	return s
}

func ts(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format("15:04:05.000000")
}

// afterRestart is spec §9's "drain unit active again after the restart",
// with the tenant serving through the new agent.
func (x *ingressRootFixture) afterRestart(why string, since time.Time) {
	x.f.waitLeo()
	x.awaitServing(why, since)
}

// afterUncleanRestart is the same after the agent was killed, without the
// tenant: the fixture's tenant is an HA host, and a holder killed without
// its clean marker cannot take its own lock back until the lock expires
// and its termination is proven (region HA §9.4, §9.6; W6 spec §7), so
// a 503 "waking elsewhere" is the product's answer then, not a fault. The
// box is checked instead: the new agent listens and its fixed admission
// opens, and the drain unit is active again.
func (x *ingressRootFixture) afterUncleanRestart(why string, since time.Time) {
	x.f.waitLeo()
	ingressRootAwaitAdmission(x.t, why, since)
	ingressRootAwaitDrainActive(x.t, why)
	x.t.Logf("%s: edge listening, admission open, drain unit active", why)
}

// TestRootIngressDrainOrderRestart: `systemctl restart carlos-edge` on a
// fixed box with one awake tenant serving a request loop through the edge.
func TestRootIngressDrainOrderRestart(t *testing.T) {
	x := newIngressRootFixture(t)
	tenants := x.tenantUnits()
	loop := x.startLoop()
	time.Sleep(2 * time.Second)
	since := time.Now()
	out, err := exec.Command("systemctl", "restart", ingressRootEdgeUnit).CombinedOutput()
	lifecycleCheck(t, "restart "+string(out), err)
	stop := ingressRootOrder(t, ingressRootJournal(t, since), tenants, false)
	checkIngressRootLoop(t, loop.finish(), stop.Report)
	x.afterRestart("after restart", since)
}

// TestRootIngressDrainOrderAutoRestart: the agent is killed (SIGKILL to the
// edge's main process) and systemd restarts it (Restart=always, which the
// fixture otherwise turns off). The drain unit, stopped because its edge
// stopped (BindsTo=), finds the socket dead and exits within 1 s, still
// ahead of the tenants; Upholds= starts it again with the edge. The tenant
// is not asked to serve afterwards (afterUncleanRestart).
func TestRootIngressDrainOrderAutoRestart(t *testing.T) {
	x := newIngressRootFixture(t)
	dropin := "/run/systemd/system/" + ingressRootEdgeUnit + ".d/20-w6-auto-restart.conf"
	f, err := os.OpenFile(dropin, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	lifecycleCheck(t, "exclusive restart drop-in", err)
	_, err = f.WriteString("[Service]\nRestart=always\n")
	lifecycleCheck(t, "restart drop-in", errors.Join(err, f.Close()))
	t.Cleanup(func() { _ = os.Remove(dropin); _ = exec.Command("systemctl", "daemon-reload").Run() })
	out, err := exec.Command("systemctl", "daemon-reload").CombinedOutput()
	lifecycleCheck(t, "daemon-reload "+string(out), err)
	restart, err := exec.Command("systemctl", "show", ingressRootEdgeUnit, "-p", "Restart", "--value").Output()
	lifecycleCheck(t, "edge Restart", err)
	if strings.TrimSpace(string(restart)) != "always" {
		t.Fatalf("edge Restart=%q", restart)
	}
	tenants := x.tenantUnits()
	pid, err := exec.Command("systemctl", "show", ingressRootEdgeUnit, "-p", "MainPID", "--value").Output()
	lifecycleCheck(t, "edge main pid", err)
	since := time.Now()
	out, err = exec.Command("systemctl", "kill", "--kill-whom=main", "--signal=KILL", ingressRootEdgeUnit).CombinedOutput()
	lifecycleCheck(t, "kill "+string(out), err)
	deadline := time.Now().Add(2 * time.Minute)
	for {
		now, _ := exec.Command("systemctl", "show", ingressRootEdgeUnit, "-p", "MainPID", "--value").Output()
		state, _ := exec.Command("systemctl", "is-active", ingressRootEdgeUnit).Output()
		if p := strings.TrimSpace(string(now)); p != "0" && p != strings.TrimSpace(string(pid)) && strings.TrimSpace(string(state)) == "active" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the edge did not restart on its own: pid %s state %s", now, state)
		}
		time.Sleep(200 * time.Millisecond)
	}
	x.afterUncleanRestart("after automatic restart", since)
	ingressRootOrder(t, ingressRootJournal(t, since), tenants, true)
}

// TestRootIngressDrainOrderVerbAsk is the root verbs' half of spec §5.3 on
// real systemd: root asks for the drain through the production drain-call
// child (execIngressDrain: this binary re-executed from its pinned
// /proc/self/exe, dropped to carlos, over the agent's socket), as apply and
// rollback do before their quiesce and swap; then the edge restarts as
// they would restart it, and the drain unit's ExecStop joins the drain
// already done (the same report, answered at once) ahead of every tenant.
// It does not swap binaries: the cross-release rollback and the
// gate-failure apply need a pre-W6 build (see the task 9 report).
func TestRootIngressDrainOrderVerbAsk(t *testing.T) {
	x := newIngressRootFixture(t)
	tenants := x.tenantUnits()
	loop := x.startLoop()
	time.Sleep(2 * time.Second)
	since := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), ingressAskBound+10*time.Second)
	defer cancel()
	r, err := execIngressDrain(ctx)
	lifecycleCheck(t, "the verbs' drain call", err)
	for _, l := range ingressCallLines(r) {
		t.Logf("verb: %s", l)
	}
	asked := time.Now()
	rep := r.Ingress
	if rep == nil || rep.Result != "done" || rep.Verdict != ingressWithdrawn || rep.WaitEndedAt == nil || rep.HealthFailedAt == nil || rep.StartedAt == nil {
		t.Fatalf("the verbs' drain: want done and withdrawn: %+v", r)
	}
	checkIngressRootLoop(t, loop.finish(), rep)
	out, err := exec.Command("systemctl", "restart", ingressRootEdgeUnit).CombinedOutput()
	lifecycleCheck(t, "restart "+string(out), err)
	stop := ingressRootOrder(t, ingressRootJournal(t, since), tenants, false)
	if !stop.DrainStopping.After(asked) {
		t.Fatalf("the drain unit began stopping at %s, before the verb's drain answered at %s", ts(stop.DrainStopping), ts(asked))
	}
	if !stop.Report.StartedAt.Equal(*rep.StartedAt) || stop.Report.Incarnation != rep.Incarnation {
		t.Fatalf("the drain unit ran a second drain instead of joining the verb's: %+v vs %+v", stop.Report, rep)
	}
	if took := stop.DrainEnd.Sub(stop.DrainStopping); took > 2*time.Second {
		t.Fatalf("joining a finished drain took %s", took)
	}
	x.afterRestart("after the verb's drain and restart", since)
}

// The reboot pair. Phase 1 runs the fixture in a transient unit that
// outlives the edge at shutdown (the terminate witness's pattern), so
// nothing tears it down before the reboot, and records what phase 2 needs
// under ingressRootRebootDir. Phase 2 reads the previous boot's journal.

const ingressRootRebootDir = "/var/lib/w6-ingress-reboot"
const ingressRootRebootUnit = "w6-ingress-reboot-witness.service"

type ingressRootRebootState struct {
	BootID  string    `json:"boot_id"`
	ReadyAt time.Time `json:"ready_at"`
	Tenants []string  `json:"tenants"`
}

func TestRootRebootIngressDrainOrderPhase1(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("requires the designated throwaway root runner")
	}
	if os.Getenv("W6_INGRESS_REBOOT_PAYLOAD") == "1" {
		ingressRootRebootPayload(t)
		return
	}
	lifecycleCheck(t, "exclusive reboot state", os.Mkdir(ingressRootRebootDir, 0700))
	// Phase 2 reads the previous boot: the journal must persist.
	if _, err := os.Stat("/var/log/journal"); errors.Is(err, os.ErrNotExist) {
		lifecycleCheck(t, "persistent journal", os.Mkdir("/var/log/journal", 0755))
		_ = exec.Command("systemd-tmpfiles", "--create", "--prefix", "/var/log/journal").Run()
	}
	out, err := exec.Command("journalctl", "--flush").CombinedOutput()
	lifecycleCheck(t, "journal flush "+string(out), err)
	exe, err := os.Executable()
	lifecycleCheck(t, "witness executable", err)
	out, err = exec.Command("systemd-run", "--unit="+ingressRootRebootUnit, "--property=Type=exec", "--property=Before="+ingressRootEdgeUnit, "--property=After=network.target", "--property=DefaultDependencies=yes", "--property=TimeoutStopSec=90s", "--setenv=W6_INGRESS_REBOOT_PAYLOAD=1", "--setenv=TMPDIR=/var/tmp", exe, "-test.run=^TestRootRebootIngressDrainOrderPhase1$", "-test.v", "-test.timeout=60m").CombinedOutput()
	lifecycleCheck(t, string(out), err)
	deadline := time.Now().Add(10 * time.Minute)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(filepath.Join(ingressRootRebootDir, "state.json")); err == nil {
			t.Logf("READY %s", raw)
			return
		}
		if out, err := exec.Command("systemctl", "is-active", ingressRootRebootUnit).CombinedOutput(); err != nil {
			journal, _ := exec.Command("journalctl", "-b", "--no-pager", "-n", "200", "-u", ingressRootRebootUnit, "-u", ingressRootEdgeUnit, "-u", ingressRootDrainUnit).CombinedOutput()
			t.Fatalf("witness stopped: %s\n%s", out, journal)
		}
		time.Sleep(time.Second)
	}
	journal, _ := exec.Command("journalctl", "-b", "--no-pager", "-n", "200", "-u", ingressRootRebootUnit, "-u", ingressRootEdgeUnit).CombinedOutput()
	t.Fatalf("witness readiness timeout:\n%s", journal)
}

func ingressRootRebootPayload(t *testing.T) {
	stopped := make(chan os.Signal, 1)
	signal.Notify(stopped, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(stopped)
	x := newIngressRootFixture(t)
	tenants := x.tenantUnits()
	loop := x.startLoop()
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	lifecycleCheck(t, "boot id", err)
	state, err := json.Marshal(ingressRootRebootState{BootID: strings.TrimSpace(string(boot)), ReadyAt: time.Now(), Tenants: ingressRootKeys(tenants)})
	lifecycleCheck(t, "reboot state", err)
	ingressRootWriteDurable(t, "state.json", state)
	<-stopped
	// The edge has stopped (this unit is ordered after it at shutdown):
	// keep what the loop saw for phase 2.
	// finish waits (bounded) for every request already sent; with the
	// edge gone they end at once. TimeoutStopSec=90s covers the bound.
	samples, err := json.Marshal(loop.finish())
	lifecycleCheck(t, "loop samples", err)
	ingressRootWriteDurable(t, "samples.json", samples)
	// Shutdown owns the machine now; no fixture cleanups.
	os.Exit(0)
}

func ingressRootWriteDurable(t *testing.T, name string, raw []byte) {
	t.Helper()
	tmp := filepath.Join(ingressRootRebootDir, "."+name)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	lifecycleCheck(t, "state file", err)
	_, err = f.Write(raw)
	err = errors.Join(err, f.Sync(), f.Close())
	lifecycleCheck(t, "state write", err)
	lifecycleCheck(t, "state rename", os.Rename(tmp, filepath.Join(ingressRootRebootDir, name)))
	dir, err := os.Open(ingressRootRebootDir)
	lifecycleCheck(t, "state dir", err)
	lifecycleCheck(t, "state dir sync", errors.Join(dir.Sync(), dir.Close()))
}

func TestRootRebootIngressDrainOrderPhase2(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("requires the designated throwaway root runner")
	}
	raw, err := os.ReadFile(filepath.Join(ingressRootRebootDir, "state.json"))
	lifecycleCheck(t, "phase 1 state", err)
	var state ingressRootRebootState
	lifecycleCheck(t, "phase 1 state decode", json.Unmarshal(raw, &state))
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	lifecycleCheck(t, "boot id", err)
	if strings.TrimSpace(string(boot)) == state.BootID {
		t.Fatal("phase 2 runs in phase 1's boot; the runner did not reboot")
	}
	tenants := map[string]bool{}
	for _, u := range state.Tenants {
		tenants[u] = true
	}
	stop := ingressRootOrder(t, ingressRootJournal(t, state.ReadyAt, "-b", "-1"), tenants, false)
	raw, err = os.ReadFile(filepath.Join(ingressRootRebootDir, "samples.json"))
	lifecycleCheck(t, "phase 1 request loop", err)
	var samples []IngressRootSample
	lifecycleCheck(t, "phase 1 request loop decode", json.Unmarshal(raw, &samples))
	checkIngressRootLoop(t, samples, stop.Report)
	// The runner is terminated after this phase; the fixture it left on
	// disk goes with it.
}

// The loop's step 3 classification, without root.
func TestIngressRootLoopClassify(t *testing.T) {
	step1 := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	step3 := step1.Add(20 * time.Second)
	at := func(d time.Duration) time.Time { return step3.Add(d) }
	samples := []IngressRootSample{
		{Start: step1.Add(-time.Second), Wrote: step1.Add(-time.Second), End: step1, OK: true},
		{Start: at(-5 * time.Second), Wrote: at(-5 * time.Second), End: at(-4 * time.Second), OK: true, Close: true},
		// Failed and ended before step 3: counted, however close to it.
		{Start: at(-10 * time.Millisecond), Wrote: at(-9 * time.Millisecond), End: at(-time.Millisecond), Detail: "503"},
		// Spans step 3, fully sent before it: counted.
		{Start: at(-time.Second), Wrote: at(-time.Second), End: at(time.Second), Detail: "reset"},
		// Outstanding at the bound, sent before step 3: counted.
		{Start: at(-2 * time.Second), Wrote: at(-2 * time.Second), Unfinished: true},
		// Spans step 3, not fully sent before it: §3's exclusion.
		{Start: at(-time.Millisecond), Wrote: at(time.Millisecond), End: at(2 * time.Millisecond), Detail: "EOF"},
		{Start: at(-time.Millisecond), End: at(2 * time.Millisecond), Detail: "EOF before write"},
		// Started after step 3: not counted.
		{Start: at(time.Second), End: at(2 * time.Second), Detail: "refused"},
	}
	// Written before step 3, then retried after it: the first successful
	// write stands, so the failure counts.
	var f ingressRootFlight
	f.noteWrote(httptrace.WroteRequestInfo{Err: errors.New("broken pipe")}, at(-3*time.Second))
	f.noteWrote(httptrace.WroteRequestInfo{}, at(-2*time.Second))
	f.noteWrote(httptrace.WroteRequestInfo{}, at(time.Second))
	if !f.wroteAt().Equal(at(-2 * time.Second)) {
		t.Fatalf("first successful write: %s", f.wroteAt())
	}
	samples = append(samples, IngressRootSample{Start: at(-3 * time.Second), Wrote: f.wroteAt(), End: at(2 * time.Second), Detail: "retried"})
	// Only failed writes before step 3: §3's exclusion.
	var g ingressRootFlight
	g.noteWrote(httptrace.WroteRequestInfo{Err: errors.New("reset")}, at(-time.Millisecond))
	samples = append(samples, IngressRootSample{Start: at(-2 * time.Millisecond), Wrote: g.wroteAt(), End: at(time.Millisecond), Detail: "write failed"})
	c := classifyIngressRootLoop(samples, step1, step3)
	if len(c.failed) != 4 || c.failed[0].Detail != "503" || c.failed[1].Detail != "reset" || !c.failed[2].Unfinished || c.failed[3].Detail != "retried" {
		t.Fatalf("failed: %+v", c.failed)
	}
	if len(c.excluded) != 3 || c.before != 1 || c.during != 1 || c.closing != 1 {
		t.Fatalf("counts: %+v", c)
	}
}

// The agent's departure wiring with the fixture's queue seam, without
// root: the same armHADepartures call shape the agent makes (MakeQueue from
// fixtureDepartureQueue under the rootrunner tag) starts the consumer, so
// fixed admission's TerminationStarted can arrive.
func TestIngressRootDepartureSeam(t *testing.T) {
	saved, savedC, savedB := rootrunnerDepartureQueue, metricsDepartures.Load(), rootrunnerDepartureBucket
	t.Cleanup(func() {
		rootrunnerDepartureQueue, rootrunnerDepartureBucket = saved, savedB
		metricsDepartures.Store(savedC)
	})
	if fixtureDepartureQueue() != nil && saved == nil {
		t.Fatal("seam set before the fixture armed it")
	}
	rootrunnerDepartureQueue = func(context.Context) (hadeparture.Queue, error) { return ingressRootQueue{}, nil }
	// Run 3's cause: the terminate fixture's agent runs on a deployment
	// directory, with CARLOS_DEPLOYMENT_BUCKET empty, and the controller
	// refuses without a deployment bucket ("has not started: controller").
	noBucket, _, _ := departureArmFixture(t)
	getenv := noBucket.Getenv
	noBucket.Getenv = func(k string) string {
		if k == "CARLOS_DEPLOYMENT_BUCKET" {
			return ""
		}
		return getenv(k)
	}
	noBucket.MakeQueue = fixtureDepartureQueue()
	var initErr *hadeparture.InitError
	if _, _, err := armHADepartures(t.Context(), noBucket); !errors.As(err, &initErr) || initErr.Stage != "controller" {
		t.Fatalf("without a deployment bucket: %v", err)
	}
	// The agent's shape: the deployment bucket is empty in the process
	// environment, and the departure controller reads it through
	// fixtureDepartureGetenv. Unarmed, the seam is the plain environment.
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("W6_SEAM_PROBE", "probe")
	rootrunnerDepartureBucket = ""
	if g := fixtureDepartureGetenv(); g("CARLOS_DEPLOYMENT_BUCKET") != "" || g("W6_SEAM_PROBE") != "probe" {
		t.Fatal("an unarmed seam must be the process environment")
	}
	rootrunnerDepartureBucket = "deployment"
	seam := fixtureDepartureGetenv()
	if seam("CARLOS_DEPLOYMENT_BUCKET") != "deployment" || seam("W6_SEAM_PROBE") != "probe" || os.Getenv("CARLOS_DEPLOYMENT_BUCKET") != "" {
		t.Fatal("the armed seam must name the stand-in bucket to the controller only")
	}
	a, _, _ := departureArmFixture(t)
	fixtureEnv := a.Getenv
	a.Getenv = func(k string) string {
		if k == "CARLOS_DEPLOYMENT_BUCKET" {
			return seam(k)
		}
		return fixtureEnv(k)
	}
	a.MakeQueue = fixtureDepartureQueue()
	if a.MakeQueue == nil {
		t.Fatal("the rootrunner build's seam returned no queue")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c, life, err := armHADepartures(ctx, a)
	if err != nil || c == nil || life == nil {
		t.Fatalf("arm: %v %v %v", c, life, err)
	}
	defer life.Stop(t.Context())
	if metricsDepartures.Load() != c {
		t.Fatal("controller not published for the fixture's watcher")
	}
	select {
	case <-life.Started():
	case <-time.After(5 * time.Second):
		t.Fatal("the termination consumer did not start on the fixture queue")
	}
}

// Step 1's Connection: close as the request loop sees it, without root.
// Run 4 saw 761 responses served during the drain and none with
// Connection: close. The first two cases show the loop's detection works
// (the loop's client shape reads resp.Close; the real edge's step 1 does
// set the header on an identity response). The third is the production
// finding: a client that accepts gzip, as Go's client does by default and
// browsers do, gets the response through internal/edge's gzipWriter, whose
// syncHeader replaces the real writer's header block wholesale with its
// private map, and the Connection: close set by connDrain.track before it
// is gone. It fails until the edge keeps that header.
func TestIngressRootEdgeStep1ConnectionClose(t *testing.T) {
	t.Run("client-detection", func(t *testing.T) {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Connection", "close")
			io.WriteString(w, "lifecycle tenant")
		}))
		srv.EnableHTTP2 = true
		srv.StartTLS()
		defer srv.Close()
		addr := srv.Listener.Addr().String()
		// coldRootClient's shape: a custom TLS config and dialer.
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}}}
		defer client.CloseIdleConnections()
		resp, err := client.Get("https://example.com/")
		lifecycleCheck(t, "request", err)
		ok, detail := ingressRootRead(resp)
		if !ok || resp.ProtoMajor != 1 || !resp.Close {
			t.Fatalf("the loop's client: %s %s close=%v", resp.Proto, detail, resp.Close)
		}
	})
	for _, c := range []struct{ name, encoding string }{{"edge-identity", "identity"}, {"edge-gzip-accepted", ""}} {
		t.Run(c.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("", "w6close")
			lifecycleCheck(t, "scratch", err)
			t.Cleanup(func() { os.RemoveAll(dir) })
			sock := filepath.Join(dir, "app.sock")
			ln, err := net.Listen("unix", sock)
			lifecycleCheck(t, "tenant socket", err)
			tenant := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "lifecycle tenant") })}
			go tenant.Serve(ln)
			t.Cleanup(func() { tenant.Close() })
			reg, err := registry.Open(filepath.Join(dir, "registry.db"))
			lifecycleCheck(t, "registry", err)
			t.Cleanup(func() { reg.Close() })
			lifecycleCheck(t, "route", reg.Upsert(registry.Route{Host: "app.example.com", Socket: sock}))
			e, err := edge.New(reg, nil)
			lifecycleCheck(t, "edge", err)
			srv := httptest.NewServer(e)
			defer srv.Close()
			// Go's client asks for gzip by itself unless told otherwise.
			client := &http.Client{Transport: &http.Transport{}}
			defer client.CloseIdleConnections()
			get := func() *http.Response {
				req, err := http.NewRequest("GET", srv.URL+"/", nil)
				lifecycleCheck(t, "request", err)
				req.Host = "app.example.com"
				if c.encoding != "" {
					req.Header.Set("Accept-Encoding", c.encoding)
				}
				resp, err := client.Do(req)
				lifecycleCheck(t, "response", err)
				if ok, detail := ingressRootRead(resp); !ok {
					t.Fatalf("tenant: %s", detail)
				}
				return resp
			}
			if resp := get(); resp.Close {
				t.Fatal("Connection: close before the drain")
			}
			lifecycleCheck(t, "step 1", e.BeginIngressDrain())
			if resp := get(); !resp.Close {
				t.Fatalf("step 1 served without Connection: close (Accept-Encoding %q)", c.encoding)
			}
		})
	}
}
