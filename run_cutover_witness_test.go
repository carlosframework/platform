//go:build carlos_cutover_witness

package main

// The fleet-run cutover witnesses (rootfs apps Plan 6 Task 16, rev 3 Astra
// R2 P1, placed by rev 4): a fleet run still queued when the console's
// lifetimes gate starts draining is never picked, and the real CLI's
// followRun reaches the terminal expiry only after activation, by either
// path: the console's run sweep, or its own expire POST. They build the
// console as auth_e2e_test.go does (console.Open, console.NewServer over a
// DirStore and a temp registry, httptest) and reach its clock, watch and
// sweep only through the tagged controls in
// internal/console/cutover_witness_controls.go. The test plays the fleet
// box with interactive.DialFrame at RunMaxFrame. Fake time: every wait the
// CLI asks for (runTerm.after) advances the test's clock, and the test
// acts at fixed offsets from t0, the run's admission.
//
// Run by the gate's cutover-witness job (.amadan/test-gate.sh).

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

const (
	witnessAcct = "bah" // domains.Sqid(7)
	witnessHost = "shop.example.com"
)

// witnessClock is the test's clock: the gate's (through
// UseLifetimesClockForTest) and the CLI's (runTerm.now).
type witnessClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *witnessClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *witnessClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// expireLog is the CLI's HTTP transport, wrapped: it records each expire
// POST's fake time and status, and, when hold is set, holds the first
// expire POST sent once held is armed until release is closed.
type expireLog struct {
	base    http.RoundTripper
	clock   *witnessClock
	mu      sync.Mutex
	answers []expireAnswer
	armed   atomic.Bool
	once    sync.Once
	held    chan struct{}
	release chan struct{}
	// onAck runs before the CLI's ack POST, which clears the run from the
	// record: the test's look at the terminal expiry as the CLI found it.
	onAck   func()
	ackOnce sync.Once
}

type expireAnswer struct {
	at     time.Time
	status int
	body   string
}

func (l *expireLog) RoundTrip(r *http.Request) (*http.Response, error) {
	expire := r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/expire")
	if expire && l.armed.Load() {
		hold := false
		l.once.Do(func() { hold = true })
		if hold {
			close(l.held)
			<-l.release
		}
	}
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/ack") && l.onAck != nil {
		l.ackOnce.Do(l.onAck)
	}
	at := l.clock.Now()
	res, err := l.base.RoundTrip(r)
	if expire && err == nil {
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		res.Body = io.NopCloser(bytes.NewReader(body))
		l.mu.Lock()
		l.answers = append(l.answers, expireAnswer{at, res.StatusCode, string(body)})
		l.mu.Unlock()
	}
	return res, err
}

func (l *expireLog) all() []expireAnswer {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]expireAnswer(nil), l.answers...)
}

// cutoverWorld is the console, a member's CLI session and the run admitted
// on bah's fleet home.
type cutoverWorld struct {
	srv      *console.Server
	ts       *httptest.Server
	rel      release.Store
	cst      *console.Store
	pub      ed25519.PublicKey
	clock    *witnessClock
	t0       time.Time
	api      runAPI
	log      *expireLog
	id       string
	operator string
	bearer   string // box b1's fleet bearer
	doorHits atomic.Int32
	// holdFirstExpire arms the transport's hold as activation happens, so
	// the CLI's first expire POST after it is held.
	holdFirstExpire bool
}

func newCutoverWorld(t *testing.T) *cutoverWorld {
	t.Helper()
	useTempCredentials(t)
	clearDeploymentEnv(t)
	w := &cutoverWorld{clock: &witnessClock{t: time.Now()}}
	restore := console.UseLifetimesClockForTest(w.clock.Now)
	t.Cleanup(restore)

	tmp := t.TempDir()
	relStore := release.NewDirStore(filepath.Join(tmp, "store"))
	w.rel = relStore
	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "witness")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "witness")
	if err != nil {
		t.Fatal(err)
	}
	w.pub = pub
	regPath := filepath.Join(tmp, "registry.db")
	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := reg.CreateFleet(registry.Fleet{Name: "home", Account: witnessAcct, Bucket: "home-data"}); err != nil || !ok {
		t.Fatalf("create fleet: %v %v", ok, err)
	}
	w.bearer = "the-box-b1-fleet-bearer"
	sum := sha256.Sum256([]byte(w.bearer))
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: "home", Label: "b1", TokenHash: hex.EncodeToString(sum[:])}); err != nil {
		t.Fatal(err)
	}
	reg.Close()

	cst, err := console.Open(filepath.Join(tmp, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cst.Close() })
	w.cst = cst
	var srv *console.Server
	w.ts = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, interactive.RunAttachPathPrefix) {
			w.doorHits.Add(1)
		}
		srv.ServeHTTP(rw, r)
	}))
	t.Cleanup(w.ts.Close)
	srv, err = console.NewServer(console.Config{
		Origin:     w.ts.URL,
		Keymail:    "http://keymail.invalid",
		Registry:   regPath,
		Releases:   relStore,
		ReleasePub: pub,
		Key:        priv,
		AppScheme:  "http",
	}, cst)
	if err != nil {
		t.Fatal(err)
	}
	w.srv = srv

	now := time.Now()
	const owner, member = "paul@keymail.dev", "alice@keymail.dev"
	if err := cst.CreateAccount(7, witnessAcct, "Shop", owner, now); err != nil {
		t.Fatal(err)
	}
	if err := console.WriteAccountManifest(context.Background(), relStore, 7, witnessAcct, "Shop", now); err != nil {
		t.Fatal(err)
	}
	if _, err := cst.CreateAppIn(7, "shop", owner, now); err != nil {
		t.Fatal(err)
	}
	if err := cst.AddMember(7, member, console.RoleMember, now); err != nil {
		t.Fatal(err)
	}
	if err := cst.SetOperator(owner, true); err != nil {
		t.Fatal(err)
	}
	no := false
	rec := provision.Record{Schema: 1, Host: witnessHost, Slug: "shop", App: "shop", Account: witnessAcct, Channel: "stable",
		Runtime: provision.RuntimeRootfsV1, Hibernate: &no, Region: "fleet/home", CreatedAt: time.Now().UTC()}
	body, _ := json.Marshal(rec)
	if _, err := relStore.Put(context.Background(), provision.RecordKey(witnessAcct, "shop", witnessHost), body, ""); err != nil {
		t.Fatal(err)
	}
	// The gate reads the (absent) marker: before.
	srv.LifetimesWatchOnceForTest(context.Background())

	w.operator, _ = e2eDeviceLogin(t, w.ts.URL, cst, owner, "witness@operator")
	token, _ := e2eDeviceLogin(t, w.ts.URL, cst, member, "witness@member")
	sess := &apiSession{c: newConsoleClient(w.ts.URL, token), console: w.ts.URL, address: member}
	w.log = &expireLog{base: sess.c.httpc.Transport, clock: w.clock, held: make(chan struct{}), release: make(chan struct{})}
	if w.log.base == nil {
		w.log.base = http.DefaultTransport
	}
	sess.c.httpc.Transport = w.log
	w.api = runAPI{s: sess, a: apiAcct{Seg: witnessAcct}, app: "shop", host: witnessHost}

	created, err := w.api.create(context.Background(), runs.Meta{Argv: []string{"bin/rails", "db:migrate:status"}, TimeoutS: 60}, nil)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	w.id, w.t0 = created.ID, w.clock.Now()
	return w
}

func (w *cutoverWorld) record(t *testing.T) (provision.Record, []byte) {
	t.Helper()
	raw, _, err := w.rel.Get(context.Background(), provision.RecordKey(witnessAcct, "shop", witnessHost))
	if err != nil {
		t.Fatal(err)
	}
	var rec provision.Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	return rec, raw
}

func (w *cutoverWorld) result(t *testing.T) *runs.Result {
	t.Helper()
	res, err := runs.ReadResult(context.Background(), w.rel, witnessAcct, "shop", w.id)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (w *cutoverWorld) runEndRows(t *testing.T) int {
	t.Helper()
	evs, err := w.cst.Events(7, "shop", 200)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range evs {
		if e.Action == "run-end" && strings.Contains(e.Detail, w.id) {
			n++
		}
	}
	return n
}

// cutover asks the cutover door as the operator: the gate drains.
func (w *cutoverWorld) cutover(t *testing.T) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, w.ts.URL+"/api/cli/system/lifetimes/cutover", nil)
	req.Header.Set("Authorization", "Bearer "+w.operator)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), "draining") {
		t.Fatalf("cutover: %d %s, want draining", res.StatusCode, body)
	}
}

// boxDial is the fleet box's dial at t0+20: its hello, answered not picked
// because the gate drains. The record is unchanged and nothing is written.
func (w *cutoverWorld) boxDial(t *testing.T) {
	t.Helper()
	_, before := w.record(t)
	wire, _, err := w.rel.Get(context.Background(), interactive.RunGrantKey(witnessAcct, "shop", w.id))
	if err != nil {
		t.Fatal(err)
	}
	g, err := interactive.VerifyGrant(w.pub, wire, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	wsURL, _ := interactive.WebSocketURL(g.Attach)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	hdr := http.Header{interactive.HeaderToken: {g.Token}, "Authorization": {"Bearer " + w.bearer}, "Carlos-Tunnel-Name": {"home/b1"}, "X-Carlos-Box": {"box-a"}}
	ws, err := interactive.DialFrame(ctx, wsURL, w.ts.URL, hdr, interactive.RunMaxFrame)
	if err != nil {
		t.Fatalf("the box's dial: %v", err)
	}
	defer ws.Close()
	hello, _ := json.Marshal(interactive.RunHello{Schema: 1, Run: w.id, Box: "box-a", Boot: "b00t"})
	if err := interactive.SendFrame(ws, interactive.KindOpen, hello, interactive.RunMaxFrame); err != nil {
		t.Fatal(err)
	}
	_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	kind, payload, err := interactive.Receive(ws)
	var p interactive.RunPicked
	if err != nil || kind != interactive.KindStatus || json.Unmarshal(payload, &p) != nil {
		t.Fatalf("the console's answer: %q %s %v", kind, payload, err)
	}
	if p.State != interactive.RunStateNotPicked || p.Why != interactive.RunNotPickedCutover {
		t.Fatalf("RunPicked %+v, want not picked at the cutover", p)
	}
	if _, after := w.record(t); !bytes.Equal(before, after) {
		t.Fatalf("the record changed:\n%s\n%s", before, after)
	}
	if res := w.result(t); res != nil {
		t.Fatalf("a result %+v", res)
	}
}

// follow runs the real followRun for the run on its own goroutine, with the
// test's clock; every wait it asks for comes to the test as a step.
type step struct {
	d    time.Duration
	done chan time.Time
}

func (w *cutoverWorld) follow(stderr *bytes.Buffer) (<-chan step, <-chan int) {
	steps := make(chan step)
	exit := make(chan int, 1)
	term := runTerm{
		stdout: io.Discard, stderr: stderr, now: w.clock.Now,
		after: func(d time.Duration) <-chan time.Time {
			done := make(chan time.Time, 1)
			steps <- step{d, done}
			return done
		},
	}
	go func() {
		exit <- followRun(context.Background(), w.api, term, witnessHost, w.id, w.t0.Add(runs.PickupWindow))
	}()
	return steps, exit
}

// drive steps the CLI through fake time to t0+70: the drain at t0+10, the
// box's dial at t0+20 and its two later passes (which do not dial: it let
// the run go), the CLI still following at t0+69, and activation at t0+70.
// It returns once activation is done, with the CLI's next wait released,
// and the number of expire answers logged before that release.
func (w *cutoverWorld) drive(t *testing.T, steps <-chan step, exit <-chan int, stderr *bytes.Buffer) int {
	t.Helper()
	type event struct {
		at   time.Duration
		do   func()
		done bool
	}
	letGo := map[string]bool{}
	dials := 0
	boxPass := func() {
		// The box's model: a run it was told was not picked at a cutover is
		// in its unfit set and never dialed again (the real worker:
		// TestFleetRunsWorkerForgetsARunNotPickedAtACutover).
		if letGo[w.id] {
			return
		}
		dials++
		w.boxDial(t)
		letGo[w.id] = true
	}
	// atActivation checks the drain's end state. It runs inside the t0+70
	// step, before that step's wait is released: the CLI is parked in
	// runTerm.after with no request in flight, so its next poll (which
	// expires the run once the gate is on) cannot race these reads.
	logged := 0
	atActivation := func() {
		if dials != 1 || w.doorHits.Load() != 1 {
			t.Fatalf("%d box dials, %d run door requests, want 1", dials, w.doorHits.Load())
		}
		// From t0+60 to activation every expire POST answered 503, and there
		// was one about every second.
		n := 0
		for _, a := range w.log.all() {
			if a.at.Before(w.t0.Add(60 * time.Second)) {
				t.Fatalf("an expire POST before t0+60: %+v", a)
			}
			if a.status != http.StatusServiceUnavailable {
				t.Fatalf("an expire POST during the drain answered %d %s, want 503", a.status, a.body)
			}
			n++
		}
		if n < 9 {
			t.Fatalf("%d expire POSTs from t0+60 to t0+69, want about one a second", n)
		}
		logged = n
		if rec, _ := w.record(t); rec.ActiveRun == nil || rec.ActiveRun.State != provision.RunQueued || rec.ActiveRun.Box != "" {
			t.Fatalf("at activation the run is %+v, want still queued and never picked", rec.ActiveRun)
		}
	}
	activated := false
	events := []*event{
		{at: 10 * time.Second, do: func() { w.cutover(t) }},
		{at: 20 * time.Second, do: boxPass},
		{at: 30 * time.Second, do: boxPass},
		{at: 40 * time.Second, do: boxPass},
		{at: 69 * time.Second, do: func() {
			if stderr.Len() != 0 {
				t.Fatalf("the CLI printed %q by t0+69", stderr.String())
			}
		}},
		{at: 70 * time.Second, do: func() {
			w.srv.LifetimesWatchOnceForTest(context.Background())
			activated = true
			w.log.armed.Store(w.holdFirstExpire)
			atActivation()
		}},
	}
	for !activated {
		select {
		case s := <-steps:
			w.clock.Advance(s.d)
			for _, e := range events {
				if !e.done && !w.clock.Now().Before(w.t0.Add(e.at)) {
					e.done = true
					e.do()
				}
			}
			s.done <- w.clock.Now()
		case code := <-exit:
			t.Fatalf("the CLI exited %d at t0+%s, before activation: %q", code, w.clock.Now().Sub(w.t0), stderr.String())
		case <-time.After(30 * time.Second):
			t.Fatal("the CLI asked for no wait in 30 s")
		}
	}
	return logged
}

// finishExit steps the CLI on to its exit and wants exit 3 with exactly
// one RUN-C55 line.
func (w *cutoverWorld) finishExit(t *testing.T, steps <-chan step, exit <-chan int, stderr *bytes.Buffer) {
	t.Helper()
	for {
		select {
		case s := <-steps:
			w.clock.Advance(s.d)
			s.done <- w.clock.Now()
		case code := <-exit:
			want := runNotPickedUp(witnessHost) + "\n"
			if code != 3 || stderr.String() != want {
				t.Fatalf("the CLI exited %d with %q, want 3 with %q", code, stderr.String(), want)
			}
			return
		case <-time.After(30 * time.Second):
			t.Fatal("the CLI did not exit")
		}
	}
}

// witnessEnd is what the bucket and the audit table hold of the run.
type witnessEnd struct {
	run  *provision.RunState
	res  *runs.Result
	rows int
	raw  []byte
}

func (w *cutoverWorld) end(t *testing.T) witnessEnd {
	t.Helper()
	rec, raw := w.record(t)
	return witnessEnd{run: rec.ActiveRun, res: w.result(t), rows: w.runEndRows(t), raw: raw}
}

// expiredOnce wants the run expired, never picked, with one RefusedExpired
// result and one run-end row.
func expiredOnce(t *testing.T, got witnessEnd) {
	t.Helper()
	if got.run == nil || got.run.State != provision.RunExpired || got.run.Box != "" {
		t.Fatalf("the run %+v, want expired, never picked", got.run)
	}
	if got.res == nil || got.res.Refused != runs.RefusedExpired {
		t.Fatalf("result %+v, want refused expired", got.res)
	}
	if got.rows != 1 {
		t.Fatalf("%d run-end rows, want 1", got.rows)
	}
}

// snapshotAtAck takes the terminal state as the CLI's ack is sent.
func (w *cutoverWorld) snapshotAtAck(t *testing.T) *witnessEnd {
	var snap witnessEnd
	w.log.onAck = func() { snap = w.end(t) }
	return &snap
}

func TestQueuedFleetRunAtACutoverExpiresBySweep(t *testing.T) {
	w := newCutoverWorld(t)
	var stderr bytes.Buffer
	// The CLI's first expire POST after activation is held.
	w.holdFirstExpire = true
	atAck := w.snapshotAtAck(t)
	steps, exit := w.follow(&stderr)
	w.drive(t, steps, exit, &stderr)
	for done := false; !done; {
		select {
		case s := <-steps:
			w.clock.Advance(s.d)
			s.done <- w.clock.Now()
		case <-w.log.held:
			done = true
		case code := <-exit:
			t.Fatalf("the CLI exited %d before its expire POST", code)
		case <-time.After(30 * time.Second):
			t.Fatal("no expire POST after activation")
		}
	}
	// t0+71: one sweep pass, admitted, expires the run.
	w.clock.Advance(time.Second)
	if !w.srv.RunSweepPassForTest(context.Background(), w.clock.Now()) {
		t.Fatal("the sweep pass was not admitted after activation")
	}
	expiredOnce(t, w.end(t))
	before := len(w.log.all())
	close(w.log.release)
	w.finishExit(t, steps, exit, &stderr)
	answers := w.log.all()[before:]
	if len(answers) != 1 || answers[0].status != http.StatusConflict || !strings.Contains(answers[0].body, "already ended") {
		t.Fatalf("the held expire POST answered %+v, want one 409 already ended", answers)
	}
	// The refused POST wrote nothing new.
	expiredOnce(t, *atAck)
}

func TestQueuedFleetRunAtACutoverExpiresByTheCLI(t *testing.T) {
	w := newCutoverWorld(t)
	var stderr bytes.Buffer
	atAck := w.snapshotAtAck(t)
	steps, exit := w.follow(&stderr)
	before := w.drive(t, steps, exit, &stderr)
	w.finishExit(t, steps, exit, &stderr)
	answers := w.log.all()[before:]
	if len(answers) != 1 || answers[0].status != http.StatusOK || !strings.Contains(answers[0].body, provision.RunExpired) {
		t.Fatalf("the expire POSTs after activation %+v, want one 200 expired", answers)
	}
	expiredOnce(t, *atAck)
	// The sweep afterwards writes nothing: the record, the result and the
	// rows are as the CLI's ack left them.
	after := w.end(t)
	w.clock.Advance(time.Second)
	if !w.srv.RunSweepPassForTest(context.Background(), w.clock.Now()) {
		t.Fatal("the sweep pass was not admitted")
	}
	if again := w.end(t); !bytes.Equal(again.raw, after.raw) || (again.res == nil) != (after.res == nil) || again.rows != 1 {
		t.Fatalf("the sweep after the CLI's expiry wrote: run %+v result %+v rows %d", again.run, again.res, again.rows)
	}
}
