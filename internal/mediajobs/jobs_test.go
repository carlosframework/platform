package mediajobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/media/mediatest"
	"github.com/carlosframework/platform/internal/mediahandler"
)

var (
	tctx      = context.Background()
	dbSeq     atomic.Int64
	testStart = time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	video     = media.PresetVideo720p
	audio     = media.PresetAudioAAC
)

// testStores is a StoreGuard with a real mutex per app: a Lock of a held
// app fails the test (one goroutine would deadlock in production).
type testStores struct {
	t    *testing.T
	mu   map[string]*sync.Mutex
	recs map[string]*StoreFacts
}

func (s *testStores) Lock(account, app string) func() {
	m := s.mu[account+"/"+app]
	if m == nil {
		m = &sync.Mutex{}
		s.mu[account+"/"+app] = m
	}
	if !m.TryLock() {
		s.t.Errorf("the store walk lock of %s/%s is taken while held", account, app)
		return func() {}
	}
	return m.Unlock
}

func (s *testStores) Current(_ context.Context, account, app string) (StoreFacts, error) {
	r := s.recs[account+"/"+app]
	if r == nil || !r.Exists {
		return StoreFacts{}, nil
	}
	return *r, nil
}

type harness struct {
	t      *testing.T
	now    time.Time
	db     *sql.DB
	eng    *mediatest.FakeEngine
	gr     *mediatest.FakeGrants
	stores *testStores
	allow  map[string]int64
	limits media.Limits
	jobs   *Jobs
}

// newHarness is the job table over a one-connection in-memory database,
// as the console's: a query that bypassed its transaction would deadlock.
func newHarness(t *testing.T, limits string, allow map[string]int64) *harness {
	t.Helper()
	l, err := media.ParseLimits(limits)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", fmt.Sprintf("file:mediajobs%d?mode=memory&cache=shared", dbSeq.Add(1)))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	for _, stmt := range Schema {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if allow == nil {
		allow = map[string]int64{}
	}
	h := &harness{t: t, now: testStart, db: db, allow: allow, limits: l}
	clock := func() time.Time { return h.now }
	h.eng = mediatest.NewFakeEngine(clock)
	h.gr = mediatest.NewFakeGrants(clock)
	h.stores = &testStores{t: t, mu: map[string]*sync.Mutex{}, recs: map[string]*StoreFacts{}}
	for _, a := range []string{"acct1", "acct2"} {
		for _, app := range []string{"shop", "blog"} {
			h.stores.recs[a+"/"+app] = &StoreFacts{Exists: true, Incarnation: "inc-" + a + "-" + app, Bucket: "carlos-" + a + "-" + app, Region: "eu-west-1"}
		}
	}
	h.restart()
	return h
}

// restart is a console restart: a new Jobs on the same database.
func (h *harness) restart() {
	h.jobs = New(h.db, Deps{
		Engine: h.eng, Grants: h.gr, Stores: h.stores,
		Allowance: func(_ context.Context, account string) (int64, error) { return h.allow[account], nil },
		Limits:    h.limits,
		Logf:      func(f string, a ...any) { h.t.Logf(f, a...) },
	})
}

func (h *harness) store(account, app string) *StoreFacts { return h.stores.recs[account+"/"+app] }

// submit puts a source of size bytes and submits it as the door does,
// then moves the clock a second on so submissions are ordered.
func (h *harness) submit(account, app, key, preset, class string, size int64) Job {
	h.t.Helper()
	s := h.store(account, app)
	etag := fmt.Sprintf("%032x", len(key)*7919+int(size%7919))
	h.gr.Objects[s.Bucket+"/"+key] = mediatest.Object{Size: size, ETag: etag}
	job, created, err := h.jobs.Submit(tctx, SubmitRequest{
		Account: account, App: app, Incarnation: s.Incarnation, Bucket: s.Bucket,
		Key: key, ETag: etag, Preset: preset, Class: media.PickClass(preset, class, size), Bytes: size, Now: h.now,
	})
	if err != nil || !created {
		h.t.Fatalf("submit %s: created %v, %v", key, created, err)
	}
	h.now = h.now.Add(time.Second)
	return job
}

func (h *harness) dispatch(class string) *Launch {
	h.t.Helper()
	l, err := h.jobs.DispatchNext(tctx, class, h.now)
	if err != nil {
		h.t.Fatalf("dispatch %s: %v", class, err)
	}
	return l
}

func (h *harness) mustDispatch(class string) *Launch {
	h.t.Helper()
	l := h.dispatch(class)
	if l == nil {
		h.t.Fatalf("dispatch %s: nothing", class)
	}
	return l
}

func (h *harness) launch(l *Launch) {
	h.t.Helper()
	if err := h.jobs.Launch(tctx, l, h.now); err != nil {
		h.t.Fatalf("launch: %v", err)
	}
}

// prior is a row's duty for an execution it gave up (neverStarted):
// the execution and when its cleanup is due, "" and zero for none.
func (h *harness) prior(j Job) (string, time.Time) {
	h.t.Helper()
	var x string
	var due int64
	if err := h.db.QueryRowContext(tctx, `SELECT prior_execution, prior_cleanup_due FROM media_jobs WHERE account = ? AND app = ? AND incarnation = ? AND job_id = ?`,
		j.Account, j.App, j.Incarnation, j.ID).Scan(&x, &due); err != nil {
		h.t.Fatal(err)
	}
	return x, msTime(due)
}

// row reads a job's row, retired or not.
func (h *harness) row(j Job) Job {
	h.t.Helper()
	rows, err := queryJobs(tctx, h.db, `SELECT `+jobColumns+` FROM media_jobs WHERE account = ? AND app = ? AND incarnation = ? AND job_id = ?`, j.Account, j.App, j.Incarnation, j.ID)
	if err != nil || len(rows) != 1 {
		h.t.Fatalf("row %s: %d rows, %v", j.ID, len(rows), err)
	}
	return rows[0]
}

func (h *harness) task(r Job) media.Task {
	h.t.Helper()
	t, ok, err := h.eng.ListByStartedBy(tctx, r.Execution)
	if err != nil || !ok {
		h.t.Fatalf("no task for %s: %v", r.Execution, err)
	}
	return t
}

// run dispatches and launches the class's next row and starts its task;
// it must be job's.
func (h *harness) run(job Job) (Job, media.Task) {
	h.t.Helper()
	l := h.mustDispatch(job.Class)
	if l.job.ID != job.ID {
		h.t.Fatalf("dispatched %s, want %s", l.job.ID, job.ID)
	}
	h.launch(l)
	r := h.row(job)
	t := h.task(r)
	if err := h.eng.Start(t.ARN, h.now); err != nil {
		h.t.Fatal(err)
	}
	return r, t
}

// codecSucceeds writes the three outputs and a success result.
func (h *harness) codecSucceeds(r Job, durationMS int64) {
	h.codecSucceedsAt(r, durationMS, 0, 0)
}

// codecSucceedsAt is codecSucceeds for a source of width x height.
func (h *harness) codecSucceedsAt(r Job, durationMS int64, width, height int) {
	prefix := media.OutputPrefix(r.Key, r.ETag, r.Preset, r.Execution)
	res := media.Result{V: media.ResultVersion, Execution: r.Execution, Source: &media.SourceFacts{DurationMS: durationMS, Width: width, Height: height}, FFmpeg: "7.1.1"}
	for i, n := range media.OutputNames(r.Preset) {
		size, etag := int64(1000+i), fmt.Sprintf("%032x", i+1)
		h.gr.Objects[r.Bucket+"/"+prefix+n] = mediatest.Object{Size: size, ETag: etag}
		res.Outputs = append(res.Outputs, media.OutputFact{Name: n, Bytes: size, ETag: etag, ContentType: media.ContentType(n)})
	}
	b, _ := json.Marshal(res)
	h.gr.Results[r.Execution] = b
}

func (h *harness) finish(t media.Task, exit int) {
	h.t.Helper()
	if err := h.eng.Finish(t.ARN, h.now, exit); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) track() {
	h.t.Helper()
	if err := h.jobs.Track(tctx, h.now); err != nil {
		h.t.Fatalf("track: %v", err)
	}
}

func (h *harness) recover() {
	h.t.Helper()
	if err := h.jobs.Recover(tctx, h.now); err != nil {
		h.t.Fatalf("recover: %v", err)
	}
}

func (h *harness) cleanup() {
	h.t.Helper()
	if err := h.jobs.Cleanup(tctx, h.now); err != nil {
		h.t.Fatalf("cleanup: %v", err)
	}
}

// pastGrant moves the clock to r's grant bound, when every transfer of its
// execution has expired and its cleanup is due (spec §11 A8), unless the
// clock is already past it.
func (h *harness) pastGrant(r Job) {
	if b := grantBound(r.DispatchedAt); h.now.Before(b) {
		h.now = b
	}
}

func (h *harness) usage(account string, month time.Time) Usage {
	h.t.Helper()
	u, err := h.jobs.Usage(tctx, account, month)
	if err != nil {
		h.t.Fatal(err)
	}
	return u
}

func (h *harness) live(class string) int {
	h.t.Helper()
	var n int
	if err := h.db.QueryRow(liveSQL, class).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// insert writes a row directly, for history the test needs.
func (h *harness) insert(j Job) {
	h.t.Helper()
	ms := func(t time.Time) int64 {
		if t.IsZero() {
			return 0
		}
		return t.UnixMilli()
	}
	b := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	if _, err := h.db.Exec(`INSERT INTO media_jobs (`+jobColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		j.Account, j.App, j.Incarnation, j.ID, j.Key, j.ETag, j.Bytes, j.Preset, j.Class, j.Bucket, j.State, ms(j.SubmittedAt),
		j.Execution, j.TaskARN, ms(j.DispatchedAt), j.GrantedS, j.DeadlineS, b(j.TaskStopped), j.StartFailures, j.ChargedMS,
		b(j.Settled), j.SourceMS, "", j.ErrorCode, ms(j.CleanupDue), ms(j.RetiredAt), ms(j.EndedAt), j.WeightTenths); err != nil {
		h.t.Fatal(err)
	}
}

// history is a settled failed row of the account charged chargedMS this
// month, in app blog.
func (h *harness) history(account, id, preset, class string, chargedMS int64) Job {
	s := h.store(account, "blog")
	j := Job{Account: account, App: "blog", Incarnation: s.Incarnation, ID: id, Key: "uploads/" + id, ETag: "e", Bytes: 1, Preset: preset, Class: class,
		Bucket: s.Bucket, State: stateFailed, ErrorCode: media.CodeEngineFailed, SubmittedAt: h.now, Execution: strings.Repeat("f", 31) + id[:1],
		DispatchedAt: h.now, GrantedS: 600, DeadlineS: 900, TaskStopped: true, ChargedMS: chargedMS, Settled: true, EndedAt: h.now}
	h.insert(j)
	return j
}

func wantState(t *testing.T, r Job, state, code string, chargedMS int64) {
	t.Helper()
	if r.State != state || r.ErrorCode != code || r.ChargedMS != chargedMS {
		t.Fatalf("row is %s %q charged %d ms, want %s %q charged %d ms", r.State, r.ErrorCode, r.ChargedMS, state, code, chargedMS)
	}
	if (state == stateDone || state == stateFailed) && (!r.Settled || !r.TaskStopped) {
		t.Fatalf("%s row settled %v, task_stopped %v", state, r.Settled, r.TaskStopped)
	}
}

func TestSubmitIsIdempotent(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	s := h.store("acct1", "shop")
	b, created, err := h.jobs.Submit(tctx, SubmitRequest{Account: "acct1", App: "shop", Incarnation: s.Incarnation, Bucket: s.Bucket,
		Key: a.Key, ETag: a.ETag, Preset: video, Class: a.Class, Bytes: a.Bytes, Now: h.now.Add(time.Minute)})
	if err != nil || created || b.ID != a.ID || b.State != stateQueued || !b.SubmittedAt.Equal(a.SubmittedAt) {
		t.Fatalf("second submit: %+v created %v %v", b, created, err)
	}
	if a.ID != media.JobID(a.Key, a.ETag, video, media.ClassShort) {
		t.Fatalf("job id %s", a.ID)
	}
	active, queued, err := h.jobs.Counts(tctx, "acct1")
	if err != nil || active != 1 || queued != 1 {
		t.Fatalf("counts %d %d %v", active, queued, err)
	}
	if got, ok, err := h.jobs.Lookup(tctx, "acct1", "shop", s.Incarnation, a.ID); err != nil || !ok || got.ID != a.ID {
		t.Fatalf("lookup %v %v", ok, err)
	}
}

// TestSubmitOnARetiredRow (pre-flight F3): retire ran, the store kept its
// incarnation; the same job answers ErrRetired and Lookup hides it.
func TestSubmitOnARetiredRow(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	if n, err := h.jobs.Retire(tctx, Scope{"acct1", "shop"}, h.now); err != nil || n != 0 {
		t.Fatalf("retire: %d %v", n, err)
	}
	wantState(t, h.row(a), stateFailed, media.CodeRetired, 0)
	s := h.store("acct1", "shop")
	_, _, err := h.jobs.Submit(tctx, SubmitRequest{Account: "acct1", App: "shop", Incarnation: s.Incarnation, Bucket: s.Bucket,
		Key: a.Key, ETag: a.ETag, Preset: video, Class: a.Class, Bytes: a.Bytes, Now: h.now})
	if !errors.Is(err, ErrRetired) {
		t.Fatalf("submit on a retired row: %v", err)
	}
	if _, ok, err := h.jobs.Lookup(tctx, "acct1", "shop", s.Incarnation, a.ID); err != nil || ok {
		t.Fatalf("lookup found a retired row: %v %v", ok, err)
	}
}

// submitReq is the request h.submit makes, without the harness's checks.
func (h *harness) submitReq(account, app, key string, size int64) SubmitRequest {
	s := h.store(account, app)
	etag := fmt.Sprintf("%032x", len(key)*7919+int(size%7919))
	h.gr.Objects[s.Bucket+"/"+key] = mediatest.Object{Size: size, ETag: etag}
	return SubmitRequest{Account: account, App: app, Incarnation: s.Incarnation, Bucket: s.Bucket,
		Key: key, ETag: etag, Preset: video, Class: media.ClassShort, Bytes: size, Now: h.now}
}

// TestSubmitHoldsTheAccountLimit (Astra P1, fix round 1): with one place
// left for the account, submissions for two of its apps both reach Submit
// (each door's own count saw the place); exactly one is admitted, and an
// existing job is still answered at the limit.
func TestSubmitHoldsTheAccountLimit(t *testing.T) {
	h := newHarness(t, "account_active=2", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	shop, blog := h.submitReq("acct1", "shop", "uploads/b.mov", 10<<20), h.submitReq("acct1", "blog", "uploads/c.mov", 10<<20)
	if active, _, err := h.jobs.Counts(tctx, "acct1"); err != nil || active != 1 {
		t.Fatalf("counts %d %v", active, err)
	}
	if _, created, err := h.jobs.Submit(tctx, blog); err != nil || !created {
		t.Fatalf("blog: created %v, %v", created, err)
	}
	if _, _, err := h.jobs.Submit(tctx, shop); !errors.Is(err, ErrAccountBusy) {
		t.Fatalf("shop past the limit: %v, want ErrAccountBusy", err)
	}
	if active, _, err := h.jobs.Counts(tctx, "acct1"); err != nil || active != 2 {
		t.Fatalf("counts %d %v, want 2", active, err)
	}
	again, created, err := h.jobs.Submit(tctx, h.submitReq("acct1", "shop", a.Key, a.Bytes))
	if err != nil || created || again.ID != a.ID {
		t.Fatalf("an existing job at the limit: %+v %v %v", again, created, err)
	}
	// Another account is not held by acct1's limit.
	if _, created, err := h.jobs.Submit(tctx, h.submitReq("acct2", "shop", "uploads/d.mov", 10<<20)); err != nil || !created {
		t.Fatalf("acct2: %v %v", created, err)
	}
}

// TestSubmitHoldsTheQueueLimit: with one place left in the deployment's
// queue, submissions from two accounts: exactly one is admitted.
func TestSubmitHoldsTheQueueLimit(t *testing.T) {
	h := newHarness(t, "queue=2", nil)
	h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	one, two := h.submitReq("acct1", "blog", "uploads/b.mov", 10<<20), h.submitReq("acct2", "shop", "uploads/c.mov", 10<<20)
	if _, created, err := h.jobs.Submit(tctx, two); err != nil || !created {
		t.Fatalf("acct2: created %v, %v", created, err)
	}
	if _, _, err := h.jobs.Submit(tctx, one); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("acct1 past the queue: %v, want ErrQueueFull", err)
	}
	if _, queued, err := h.jobs.Counts(tctx, "acct1"); err != nil || queued != 2 {
		t.Fatalf("queued %d %v, want 2", queued, err)
	}
}

// TestSubmittedIsTheRepeatCandidate: the door's pre-HEAD candidate is a
// live row of the incarnation for the key and preset; long asks for long.
func TestSubmittedIsTheRepeatCandidate(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	inc := h.store("acct1", "shop").Incarnation
	for _, c := range []struct {
		app, inc, key, preset, class string
		want                         bool
	}{
		{"shop", inc, a.Key, video, "", true},
		{"shop", inc, a.Key, video, media.ClassShort, true},
		{"shop", inc, a.Key, video, media.ClassLong, false},
		{"shop", inc, a.Key, media.PresetAudioAAC, "", false},
		{"shop", inc, "uploads/other.mov", video, "", false},
		{"shop", "inc-other", a.Key, video, "", false},
		{"blog", inc, a.Key, video, "", false},
	} {
		if got, err := h.jobs.Submitted(tctx, "acct1", c.app, c.inc, c.key, c.preset, c.class); err != nil || got != c.want {
			t.Errorf("%+v: %v %v", c, got, err)
		}
	}
	if _, err := h.jobs.Retire(tctx, Scope{"acct1", "shop"}, h.now); err != nil {
		t.Fatal(err)
	}
	if got, err := h.jobs.Submitted(tctx, "acct1", "shop", inc, a.Key, video, ""); err != nil || got {
		t.Fatalf("a retired row is a candidate: %v %v", got, err)
	}
}

// TestRetireAccountWide (pre-flight F2): App "" is every app of the
// account and nothing of another account.
func TestRetireAccountWide(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	b := h.submit("acct1", "blog", "uploads/b.mov", video, "", 10<<20)
	c := h.submit("acct2", "shop", "uploads/c.mov", video, "", 10<<20)
	r, task := h.run(a)
	n, err := h.jobs.Retire(tctx, Scope{Account: "acct1"}, h.now)
	if err != nil || n != 1 {
		t.Fatalf("retire: pending %d, %v", n, err)
	}
	if got := h.task(r); !got.Stopped {
		t.Fatalf("task %s not stopped", task.ARN)
	}
	if r := h.row(a); r.RetiredAt.IsZero() || r.State != stateRunning {
		t.Fatalf("running row after retire: %+v", r)
	}
	wantState(t, h.row(b), stateFailed, media.CodeRetired, 0)
	if r := h.row(c); r.State != stateQueued || !r.RetiredAt.IsZero() {
		t.Fatalf("another account's row: %+v", r)
	}
	if _, err := h.jobs.Retire(tctx, Scope{}, h.now); err == nil {
		t.Fatal("retire with no account")
	}
	h.track()
	wantState(t, h.row(a), stateFailed, media.CodeRetired, 0)
	if n, _ := h.jobs.Retire(tctx, Scope{Account: "acct1"}, h.now); n != 0 {
		t.Fatalf("pending %d after the stop was confirmed", n)
	}
}

// TestRetireIsTwoPhase (Task 7 fix round 1): while a task of the scope is
// still stopping, Retire retires only the non-terminal rows; the done and
// failed rows stay visible. The call that finds nothing pending retires
// them too, in the transaction that counted.
func TestRetireIsTwoPhase(t *testing.T) {
	h := newHarness(t, "", nil)
	s := h.store("acct1", "shop")
	done := Job{Account: "acct1", App: "shop", Incarnation: s.Incarnation, ID: strings.Repeat("d", 32), Key: "uploads/d.mov", ETag: "e",
		Bytes: 1, Preset: video, Class: media.ClassShort, Bucket: s.Bucket, State: stateDone, SubmittedAt: h.now,
		Execution: strings.Repeat("d", 32), DispatchedAt: h.now, GrantedS: 600, DeadlineS: 900, TaskStopped: true, Settled: true,
		ChargedMS: 1000, SourceMS: 1000, EndedAt: h.now}
	h.insert(done)
	failed := h.history("acct1", strings.Repeat("f", 32), video, media.ClassShort, 500)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	q := h.submit("acct1", "shop", "uploads/q.mov", video, "", 10<<20)
	_, task := h.run(a)

	n, err := h.jobs.Retire(tctx, Scope{Account: "acct1"}, h.now)
	if err != nil || n != 1 {
		t.Fatalf("retire: pending %d, %v", n, err)
	}
	if r := h.row(a); r.RetiredAt.IsZero() {
		t.Fatal("the running row was not retired")
	}
	wantState(t, h.row(q), stateFailed, media.CodeRetired, 0)
	for _, j := range []Job{done, failed} {
		if r := h.row(j); !r.RetiredAt.IsZero() {
			t.Fatalf("terminal row %s retired while a task is stopping: %+v", j.ID, r)
		}
	}
	if _, ok, err := h.jobs.Lookup(tctx, "acct1", "shop", s.Incarnation, done.ID); err != nil || !ok {
		t.Fatalf("the done job is hidden while the teardown waits: %v %v", ok, err)
	}

	h.now = h.now.Add(time.Minute)
	h.finish(task, 0)
	h.track()
	if n, err := h.jobs.Retire(tctx, Scope{Account: "acct1"}, h.now); err != nil || n != 0 {
		t.Fatalf("retire after the stop: pending %d, %v", n, err)
	}
	for _, j := range []Job{done, failed, a, q} {
		if r := h.row(j); r.RetiredAt.IsZero() {
			t.Fatalf("row %s not retired once nothing was pending: %+v", j.ID, r)
		}
	}
	if _, ok, err := h.jobs.Lookup(tctx, "acct1", "shop", s.Incarnation, done.ID); err != nil || ok {
		t.Fatalf("the done job is still visible after the last retire: %v %v", ok, err)
	}
}

// TestPassRetiresGoneAccounts (Task 7 fix round 2): a reaped account's
// retire left its done row unretired while a task stopped. The pass
// retires the rest once nothing of the account is pending, asking about
// only the accounts its query picks, and the rows then prune.
func TestPassRetiresGoneAccounts(t *testing.T) {
	h := newHarness(t, "", nil)
	var asked []string
	h.jobs.d.AccountGone = func(_ context.Context, a string) (bool, error) {
		asked = append(asked, a)
		return a == "acct1", nil
	}
	s := h.store("acct1", "shop")
	done := Job{Account: "acct1", App: "shop", Incarnation: s.Incarnation, ID: strings.Repeat("d", 32), Key: "uploads/d.mov", ETag: "e",
		Bytes: 1, Preset: video, Class: media.ClassShort, Bucket: s.Bucket, State: stateDone, SubmittedAt: h.now,
		Execution: strings.Repeat("d", 32), DispatchedAt: h.now, GrantedS: 600, DeadlineS: 900, TaskStopped: true, Settled: true,
		ChargedMS: 1000, SourceMS: 1000, EndedAt: h.now}
	h.insert(done)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	h.run(a)
	// A live account with a retired row and an unretired one: never retired
	// by the pass.
	live := h.history("acct2", strings.Repeat("c", 32), video, media.ClassShort, 100)
	b := h.submit("acct2", "shop", "uploads/b.mov", video, "", 10<<20)
	if _, err := h.jobs.Retire(tctx, Scope{"acct2", "shop"}, h.now); err != nil {
		t.Fatal(err)
	}
	if n, err := h.jobs.Retire(tctx, Scope{Account: "acct1"}, h.now); err != nil || n != 1 {
		t.Fatalf("the reap's retire: pending %d, %v", n, err)
	}

	if err := h.jobs.retireGone(tctx, h.now); err != nil {
		t.Fatal(err)
	}
	if r := h.row(done); !r.RetiredAt.IsZero() {
		t.Fatal("retired while the account's task was still stopping")
	}
	h.now = h.now.Add(time.Minute)
	if err := h.jobs.Pass(tctx, h.now); err != nil {
		t.Fatal(err)
	}
	for _, j := range []Job{done, a} {
		if r := h.row(j); r.RetiredAt.IsZero() || !r.TaskStopped || !r.Settled {
			t.Fatalf("row %s after the pass: %+v", j.ID, r)
		}
	}
	if r := h.row(live); !r.RetiredAt.IsZero() {
		t.Fatalf("a live account's row was retired: %+v", r)
	}
	if r := h.row(b); r.RetiredAt.IsZero() {
		t.Fatal("fixture: acct2's queued row was not retired")
	}
	for _, x := range asked {
		if x != "acct1" && x != "acct2" {
			t.Fatalf("asked about %s", x)
		}
	}

	h.now = h.now.Add(media.FailedRetention + time.Hour)
	if err := h.jobs.Pass(tctx, h.now); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM media_jobs WHERE account = 'acct1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d rows of the gone account left after their prune time", n)
	}
}

// TestDispatchFitsTheReservation (pre-flight F19: two long places per
// account, so only the allowance holds the second row).
func TestDispatchFitsTheReservation(t *testing.T) {
	h := newHarness(t, "account_long=2,long=2", map[string]int64{"acct1": 30})
	a := h.submit("acct1", "shop", "uploads/a.mov", video, media.ClassLong, 2<<30)
	b := h.submit("acct1", "shop", "uploads/b.mov", video, media.ClassLong, 2<<30)
	// A long video reserves at the weight above 1080p, 2 (spec §11 A7):
	// R = 60 minutes covers 30 of it.
	l := h.mustDispatch(media.ClassLong)
	if l.job.ID != a.ID || l.job.GrantedS != 1800 || l.job.DeadlineS != 1770 || l.grantedBy != grantedByAllowance {
		t.Fatalf("first: granted %d deadline %d by %s", l.job.GrantedS, l.job.DeadlineS, l.grantedBy)
	}
	if u := h.usage("acct1", h.now); u.Reserved != 20*1800*1000 || u.Charged != 0 {
		t.Fatalf("usage %+v, want 60 minutes reserved", u)
	}
	h.launch(l)
	ra := h.row(a)
	task := h.task(ra)
	if err := h.eng.Start(task.ARN, h.now); err != nil {
		t.Fatal(err)
	}
	if h.dispatch(media.ClassLong) != nil || h.row(b).State != stateQueued {
		t.Fatal("the second long video dispatched with R = 0")
	}
	h.now = h.now.Add(5 * time.Minute)
	h.finish(task, media.ExitFailed)
	h.track()
	wantState(t, h.row(a), stateFailed, media.CodeEngineFailed, (5 * time.Minute).Milliseconds())
	if u := h.usage("acct1", h.now); u.Charged != 10*300*1000 || u.Reserved != 0 {
		t.Fatalf("usage %+v", u)
	}
	// The failure had no source facts, so it was charged at weight 1: 5
	// minutes, leaving R = 55 minutes, 27.5 at weight 2.
	l = h.mustDispatch(media.ClassLong)
	if l.job.ID != b.ID || l.job.GrantedS != 1650 || l.job.DeadlineS != 1620 {
		t.Fatalf("second: granted %d deadline %d", l.job.GrantedS, l.job.DeadlineS)
	}
	h.launch(l)
	req := h.eng.Requests(h.row(b).Execution)
	var p media.Payload
	if len(req) != 1 || json.Unmarshal(req[0].Payload, &p) != nil || p.Limits.GrantedMS != 1650000 || p.Limits.GrantedBy != grantedByAllowance || req[0].DeadlineS != 1620 {
		t.Fatalf("payload limits %+v", p.Limits)
	}
	if p.Limits.MaxMS != h.limits.VideoMax.Milliseconds() || p.Limits.MaxHiMS != h.limits.VideoMaxHi.Milliseconds() || p.Limits.SourceBytes != h.limits.VideoBytes || p.Limits.OutputBytes != media.MaxPutBytes ||
		p.Limits.MaxHDRMS != (75*time.Minute).Milliseconds() {
		t.Fatalf("payload limits %+v", p.Limits)
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if req[0].EphemeralGiB != media.EphemeralGiB(2<<30) || p.Expiry != req[0].GrantExpiry.Unix() {
		t.Fatalf("run request %+v", req[0])
	}
}

func TestDispatchUnderThreeMinutes(t *testing.T) {
	t.Run("nothing running fails allowance_exceeded", func(t *testing.T) {
		h := newHarness(t, "account_long=2,long=2", map[string]int64{"acct1": 30})
		h.history("acct1", "h1", video, media.ClassShort, (58 * time.Minute).Milliseconds()) // R = 2 min
		a := h.submit("acct1", "shop", "uploads/a.mov", video, media.ClassLong, 2<<30)
		if h.dispatch(media.ClassLong) != nil {
			t.Fatal("dispatched with 2 minutes left")
		}
		r := h.row(a)
		wantState(t, r, stateFailed, media.CodeAllowanceExceeded, 0)
		if r.Execution != "" || !r.CleanupDue.IsZero() || r.EndedAt.IsZero() {
			t.Fatalf("row %+v", r)
		}
		if len(h.eng.Executions()) != 0 {
			t.Fatal("a Run")
		}
	})
	t.Run("another execution running waits", func(t *testing.T) {
		h := newHarness(t, "account_long=2,long=2", map[string]int64{"acct1": 30})
		h.history("acct1", "h1", video, media.ClassShort, (50 * time.Minute).Milliseconds())
		s := h.store("acct1", "blog")
		h.insert(Job{Account: "acct1", App: "blog", Incarnation: s.Incarnation, ID: "r1", Key: "uploads/r1", ETag: "e", Bytes: 1, Preset: video, Class: media.ClassLong,
			Bucket: s.Bucket, State: stateRunning, SubmittedAt: h.now, Execution: strings.Repeat("a", 32), DispatchedAt: h.now, GrantedS: 240, DeadlineS: 210}) // 8 min reserved at weight 2
		if u := h.usage("acct1", h.now); 2*30*unitsPerMinute-u.Charged-u.Reserved != 2*unitsPerMinute {
			t.Fatalf("usage %+v, want R = 2 minutes", u)
		}
		a := h.submit("acct1", "shop", "uploads/a.mov", video, media.ClassLong, 2<<30)
		if h.dispatch(media.ClassLong) != nil {
			t.Fatal("dispatched with 2 minutes left")
		}
		if r := h.row(a); r.State != stateQueued || r.Settled || r.Execution != "" {
			t.Fatalf("row %+v, want queued", r)
		}
	})
}

// TestClassesDispatchSeparately (spec §9): both long places taken and the
// account's own long row waiting, its short row dispatches at once.
func TestClassesDispatchSeparately(t *testing.T) {
	h := newHarness(t, "", nil)
	x := h.submit("acct2", "shop", "uploads/x.mov", video, media.ClassLong, 2<<30)
	y := h.submit("acct1", "blog", "uploads/y.mov", video, media.ClassLong, 2<<30)
	h.run(x)
	h.run(y)
	waiting := h.submit("acct1", "shop", "uploads/long.mov", video, media.ClassLong, 2<<30)
	short := h.submit("acct1", "shop", "uploads/short.mov", video, "", 10<<20)
	if h.dispatch(media.ClassLong) != nil {
		t.Fatal("a third long place")
	}
	if l := h.mustDispatch(media.ClassShort); l.job.ID != short.ID {
		t.Fatalf("dispatched %s", l.job.ID)
	}
	if h.row(waiting).State != stateQueued {
		t.Fatal("the long row moved")
	}
}

// TestDispatchServesTheLeastRecentAccount: the account served least
// recently first, then the oldest submission.
func TestDispatchServesTheLeastRecentAccount(t *testing.T) {
	h := newHarness(t, "account_short=6", nil)
	var a []Job
	for i := 0; i < 3; i++ {
		a = append(a, h.submit("acct1", "shop", fmt.Sprintf("uploads/a%d.mov", i), video, "", 10<<20))
		h.now = h.now.Add(time.Second)
	}
	b := h.submit("acct2", "shop", "uploads/b.mov", video, "", 10<<20)
	var order []string
	for i := 0; i < 4; i++ {
		l := h.mustDispatch(media.ClassShort)
		order = append(order, l.job.ID)
		h.now = h.now.Add(time.Second)
	}
	want := []string{a[0].ID, b.ID, a[1].ID, a[2].ID}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("dispatch order %v, want %v", order, want)
		}
	}
}

// TestCapacityHeldUntilStopped: a retired running row keeps its place
// until Describe reports the task stopped.
func TestCapacityHeldUntilStopped(t *testing.T) {
	h := newHarness(t, "short=1", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	b := h.submit("acct2", "shop", "uploads/b.mov", video, "", 10<<20)
	h.run(a)
	h.now = h.now.Add(time.Minute)
	if n, err := h.jobs.Retire(tctx, Scope{"acct1", "shop"}, h.now); err != nil || n != 1 {
		t.Fatalf("retire: %d %v", n, err)
	}
	if h.dispatch(media.ClassShort) != nil {
		t.Fatal("dispatched before the stop was confirmed")
	}
	h.track()
	wantState(t, h.row(a), stateFailed, media.CodeRetired, time.Minute.Milliseconds())
	if l := h.mustDispatch(media.ClassShort); l.job.ID != b.ID {
		t.Fatal("the other row did not dispatch")
	}
}

func TestLaunchRejectedThenUnavailable(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	h.eng.Script(mediatest.RunRejectedFinal)
	h.launch(h.mustDispatch(media.ClassShort))
	r := h.row(a)
	wantState(t, r, stateFailed, media.CodeEngineUnavailable, 0)
	// RunTask was called, so the transfers left the console: cleaned at
	// the grant bound (spec §11 A8).
	if r.StartFailures != 1 || !r.CleanupDue.Equal(grantBound(r.DispatchedAt)) {
		t.Fatalf("row %+v", r)
	}

	b := h.submit("acct1", "shop", "uploads/b.mov", video, "", 10<<20)
	h.eng.Script(mediatest.RunRejectedRetryable, mediatest.RunRejectedRetryable)
	l := h.mustDispatch(media.ClassShort)
	given := l.job.Execution
	h.launch(l)
	r = h.row(b)
	if r.State != stateQueued || r.StartFailures != 1 || !r.TaskStopped || r.Settled || r.ChargedMS != 0 || r.Execution != "" {
		t.Fatalf("after one retryable rejection: %+v", r)
	}
	if x, due := h.prior(b); x != given || due.IsZero() {
		t.Fatalf("the given-up execution's duty: %q at %s, want %q", x, due, given)
	}
	if h.live(media.ClassShort) != 0 {
		t.Fatal("the rejection kept its place")
	}
	h.launch(h.mustDispatch(media.ClassShort))
	r = h.row(b)
	wantState(t, r, stateFailed, media.CodeEngineUnavailable, 0)
	if r.StartFailures != 2 {
		t.Fatalf("start_failures %d", r.StartFailures)
	}
}

// TestNeverStartedRetriesOnce: ECS stops the task with no start time.
func TestNeverStartedRetriesOnce(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	h.launch(h.mustDispatch(media.ClassShort))
	first := h.row(a)
	if err := h.eng.FailStart(h.task(first).ARN, h.now); err != nil {
		t.Fatal(err)
	}
	h.track()
	r := h.row(a)
	if r.State != stateQueued || r.StartFailures != 1 || r.ChargedMS != 0 || r.Settled || !r.TaskStopped {
		t.Fatalf("after one start failure: %+v", r)
	}
	h.launch(h.mustDispatch(media.ClassShort))
	second := h.row(a)
	if second.Execution == first.Execution || second.Execution == "" {
		t.Fatal("the retry reused the execution")
	}
	if err := h.eng.FailStart(h.task(second).ARN, h.now); err != nil {
		t.Fatal(err)
	}
	h.track()
	r = h.row(a)
	wantState(t, r, stateFailed, media.CodeEngineUnavailable, 0)
	if r.StartFailures != 2 || !r.CleanupDue.Equal(grantBound(r.DispatchedAt)) {
		t.Fatalf("row %+v", r)
	}
	if x, due := h.prior(a); x != first.Execution || !due.Equal(grantBound(first.DispatchedAt)) {
		t.Fatalf("the first execution's duty: %q at %s", x, due)
	}
}

func TestAmbiguousLaunchRecovers(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	h.eng.Script(mediatest.RunAmbiguousCreated)
	err := h.jobs.Launch(tctx, h.mustDispatch(media.ClassShort), h.now)
	if err == nil || errors.Is(err, ErrLaunchStale) {
		t.Fatalf("ambiguous launch answered %v", err)
	}
	r := h.row(a)
	if r.State != stateRunning || r.TaskARN != "" || r.TaskStopped {
		t.Fatalf("row %+v", r)
	}
	task := h.task(r)
	h.track() // no ARN: Track does not see it
	h.recover()
	r = h.row(a)
	if r.TaskARN != task.ARN || r.State != stateRunning {
		t.Fatalf("recovered row %+v", r)
	}
	if err := h.eng.Start(task.ARN, h.now); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(3 * time.Minute)
	h.codecSucceeds(r, 60000)
	h.finish(task, media.ExitDone)
	h.recover()
	h.track()
	wantState(t, h.row(a), stateDone, "", (3 * time.Minute).Milliseconds())
	if n := len(h.eng.Requests(r.Execution)); n != 1 {
		t.Fatalf("%d Runs", n)
	}
}

// TestUnknownChargesOnlyAnObservedTask (amendment A5): past its bound a
// row the engine has no record of fails engine_lost. With an ARN, a task
// was observed and the row is charged its full bound, as before; with
// none, no task was ever observed and it is charged nothing. Both are
// cleaned once the grant can no longer be used.
func TestUnknownChargesOnlyAnObservedTask(t *testing.T) {
	h := newHarness(t, "account_short=3", nil)
	// Ambiguous, never created: recovery finds nothing.
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	b := h.submit("acct1", "shop", "uploads/b.mov", video, "", 10<<20)
	h.eng.Script(mediatest.RunAmbiguousNotCreated)
	_ = h.jobs.Launch(tctx, h.mustDispatch(media.ClassShort), h.now)
	// Launched; the task stops and its record expires before any Track.
	rb, task := h.run(b)
	h.now = h.now.Add(2 * time.Minute)
	h.finish(task, media.ExitFailed)
	if err := h.eng.Expire(task.ARN); err != nil {
		t.Fatal(err)
	}
	ra := h.row(a)
	bound := ra.DispatchedAt.Add(time.Duration(ra.DeadlineS)*time.Second + media.StopGrace + media.EngineRecordRetention)
	h.now = bound
	h.recover()
	h.track()
	if h.row(a).State != stateRunning || h.row(b).State != stateRunning {
		t.Fatal("settled before the retention bound passed")
	}
	h.now = bound.Add(time.Second)
	h.recover()
	h.track()
	if rb.TaskARN == "" {
		t.Fatal("b had no ARN")
	}
	for _, c := range []struct {
		r      Job
		charge int64
	}{{h.row(a), 0}, {h.row(b), (rb.DeadlineS + 30) * 1000}} {
		wantState(t, c.r, stateFailed, media.CodeEngineLost, c.charge)
		if want := c.r.DispatchedAt.Add(media.GrantLifetime + media.GrantMintSlack); !c.r.CleanupDue.Equal(want) {
			t.Fatalf("cleanup_due %s, want %s", c.r.CleanupDue, want)
		}
	}
}

// TestEmptyListsNeverReleaseARow (amendment A5): recovery never takes an
// empty answer from ECS's lists as proof that no task ran. A row whose
// launch was ambiguous keeps its execution, its place and its reservation
// through every empty read, however late, until its engine_lost bound;
// a task ECS creates or lists late is then found and tracked as usual.
func TestEmptyListsNeverReleaseARow(t *testing.T) {
	// holding reads a's row after a recovery at d after its dispatch and
	// requires it unchanged: running, same execution, no ARN, its place
	// and its reservation held.
	holding := func(t *testing.T, h *harness, r Job, d time.Duration) {
		t.Helper()
		h.now = r.DispatchedAt.Add(d)
		h.recover()
		h.track()
		got := h.row(r)
		if got.State != stateRunning || got.Execution != r.Execution || got.TaskARN != "" || got.TaskStopped || got.Settled || got.StartFailures != 0 {
			t.Fatalf("%s after dispatch: %+v", d, got)
		}
		if n := h.live(media.ClassShort); n != 1 {
			t.Fatalf("%s after dispatch: %d places held, want 1", d, n)
		}
		if u := h.usage("acct1", r.DispatchedAt); u.Reserved == 0 {
			t.Fatalf("%s after dispatch: nothing reserved", d)
		}
	}

	t.Run("never created", func(t *testing.T) {
		h := newHarness(t, "short=1", nil)
		a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
		b := h.submit("acct1", "shop", "uploads/b.mov", video, "", 10<<20)
		h.eng.Script(mediatest.RunAmbiguousNotCreated)
		if err := h.jobs.Launch(tctx, h.mustDispatch(media.ClassShort), h.now); err == nil {
			t.Fatal("an ambiguous launch answered nil")
		}
		r := h.row(a)
		bound := time.Duration(r.DeadlineS)*time.Second + media.StopGrace + media.EngineRecordRetention
		// Round 1's window (6 to 60 minutes) and beyond, to the bound.
		for _, d := range []time.Duration{time.Minute, 6 * time.Minute, 30 * time.Minute, time.Hour, time.Hour + time.Second, bound} {
			holding(t, h, r, d)
			if l := h.dispatch(media.ClassShort); l != nil {
				t.Fatalf("%s after dispatch: b dispatched into a's place", d)
			}
		}
		// Past the bound: engine_lost, uncharged, as no task was observed.
		h.now = r.DispatchedAt.Add(bound + time.Second)
		h.recover()
		got := h.row(a)
		wantState(t, got, stateFailed, media.CodeEngineLost, 0)
		if got.Execution != r.Execution {
			t.Fatalf("execution %q, want %q", got.Execution, r.Execution)
		}
		// Its cleanup still deletes what a task of the execution might
		// have written under its prefix.
		prefix := r.Bucket + "/" + media.OutputPrefix(r.Key, r.ETag, r.Preset, r.Execution)
		for _, n := range media.OutputNames(video) {
			h.gr.Objects[prefix+n] = mediatest.Object{Size: 1, ETag: strings.Repeat("0", 32)}
		}
		h.now = got.CleanupDue
		h.cleanup()
		for _, n := range media.OutputNames(video) {
			if _, ok := h.gr.Objects[prefix+n]; ok {
				t.Fatalf("output %s under the lost execution kept", n)
			}
		}
		// The place is free: b dispatches.
		h.launch(h.mustDispatch(media.ClassShort))
		if rb := h.row(b); rb.State != stateRunning || rb.TaskARN == "" {
			t.Fatalf("b: %+v", rb)
		}
	})

	t.Run("created late, listed late", func(t *testing.T) {
		h := newHarness(t, "short=1", nil)
		a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
		h.eng.SetLag(mediatest.Lag{Create: 10 * time.Minute, Hidden: 15 * time.Minute})
		h.eng.Script(mediatest.RunAmbiguousCreatedLate)
		if err := h.jobs.Launch(tctx, h.mustDispatch(media.ClassShort), h.now); err == nil {
			t.Fatal("an ambiguous launch answered nil")
		}
		r := h.row(a)
		// Inside round 1's window, before the task exists and while ECS
		// does not list it.
		holding(t, h, r, 6*time.Minute)
		holding(t, h, r, 20*time.Minute)
		if n := len(h.eng.Tasks()); n != 1 {
			t.Fatalf("%d tasks exist 20 minutes on, want 1", n)
		}
		h.now = r.DispatchedAt.Add(25 * time.Minute)
		h.recover()
		task := h.eng.Tasks()[0]
		got := h.row(a)
		if got.TaskARN != task.ARN || got.Execution != r.Execution || got.TaskStopped {
			t.Fatalf("once listed: %+v, task %s", got, task.ARN)
		}
		if err := h.eng.Start(task.ARN, h.now); err != nil {
			t.Fatal(err)
		}
		h.now = h.now.Add(2 * time.Minute)
		h.finish(task, media.ExitFailed)
		h.track()
		wantState(t, h.row(a), stateFailed, media.CodeEngineFailed, (2 * time.Minute).Milliseconds())
		if n := len(h.eng.Requests(r.Execution)); n != 1 {
			t.Fatalf("%d Runs for the execution", n)
		}
	})
}

// cancellingGrants cancels the launch's context, as a shutdown does, and
// answers its error.
type cancellingGrants struct {
	*mediatest.FakeGrants
	cancel context.CancelFunc
}

func (g cancellingGrants) Grant(ctx context.Context, _ media.GrantRequest) (media.Transfers, time.Time, error) {
	g.cancel()
	return media.Transfers{}, time.Time{}, ctx.Err()
}

// grantThenCancel mints the grant, then cancels the launch's context: a
// shutdown between the grant and RunTask.
type grantThenCancel struct {
	*mediatest.FakeGrants
	cancel context.CancelFunc
}

func (g grantThenCancel) Grant(ctx context.Context, r media.GrantRequest) (media.Transfers, time.Time, error) {
	defer g.cancel()
	return g.FakeGrants.Grant(ctx, r)
}

// cancellingEngine cancels the launch's context and refuses the Run.
type cancellingEngine struct {
	*mediatest.FakeEngine
	cancel context.CancelFunc
}

func (e cancellingEngine) Run(context.Context, media.RunRequest) (string, error) {
	e.cancel()
	return "", &media.Rejected{Retryable: true, Reason: "RESOURCE:CPU"}
}

// TestLaunchReleasesWhenThePassIsCancelled (branch review round 1, P2-1;
// round 2, P3-4): a shutdown that cancels the pass while it launches a
// row whose grant failed, or before its Run, or whose Run was refused,
// still releases the row: it goes back to queued with its place freed,
// never left running with no task. Only the refusal counts a strike: a
// cancelled grant, or a Run never made, leaves start_failures as it was,
// so even a row with a strike already goes back to queued.
func TestLaunchReleasesWhenThePassIsCancelled(t *testing.T) {
	for _, c := range []struct {
		where        string
		struck       bool // the row already has a strike from an earlier dispatch
		wantFailures int
	}{
		{"grant", false, 0},
		{"grant after a strike", true, 1},
		{"before run", false, 0},
		{"before run after a strike", true, 1},
		{"run", false, 1},
	} {
		t.Run(c.where, func(t *testing.T) {
			h := newHarness(t, "", nil)
			a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
			if c.struck {
				h.eng.Script(mediatest.RunRejectedRetryable)
				h.launch(h.mustDispatch(media.ClassShort))
				if r := h.row(a); r.State != stateQueued || r.StartFailures != 1 {
					t.Fatalf("after the first strike: %+v", r)
				}
			}
			ctx, cancel := context.WithCancel(tctx)
			defer cancel()
			deps := Deps{Engine: h.eng, Grants: h.gr, Stores: h.stores, Limits: h.limits,
				Logf: func(f string, a ...any) { t.Logf(f, a...) }}
			switch {
			case strings.HasPrefix(c.where, "grant"):
				deps.Grants = cancellingGrants{FakeGrants: h.gr, cancel: cancel}
			case strings.HasPrefix(c.where, "before run"):
				deps.Grants = grantThenCancel{FakeGrants: h.gr, cancel: cancel}
			default:
				deps.Engine = cancellingEngine{FakeEngine: h.eng, cancel: cancel}
			}
			h.jobs = New(h.db, deps)
			l := h.mustDispatch(media.ClassShort)
			x := h.row(a).Execution
			if err := h.jobs.Launch(ctx, l, h.now); err != nil {
				t.Fatalf("launch: %v", err)
			}
			got := h.row(a)
			if got.State != stateQueued || !got.TaskStopped || got.StartFailures != c.wantFailures || got.ChargedMS != 0 || got.Execution != "" {
				t.Fatalf("after a cancelled launch: %+v, want start_failures %d", got, c.wantFailures)
			}
			// cancellingEngine answers Run itself; in every other case the
			// fake engine must never have been asked.
			if n := len(h.eng.Requests(x)); n != 0 {
				t.Fatalf("%d Runs for a cancelled launch", n)
			}
		})
	}
}

// TestRetiredRowNeverCommitsDone: exit 0 with a valid result, retired
// before Track: failed retired, charged ECS's time, outputs cleaned.
func TestRetiredRowNeverCommitsDone(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	r, task := h.run(a)
	h.now = h.now.Add(4 * time.Minute)
	h.codecSucceeds(r, 120000)
	h.finish(task, media.ExitDone)
	if n, err := h.jobs.Retire(tctx, Scope{"acct1", "shop"}, h.now); err != nil || n != 1 {
		t.Fatalf("retire %d %v", n, err)
	}
	h.track()
	wantState(t, h.row(a), stateFailed, media.CodeRetired, (4 * time.Minute).Milliseconds())
	h.pastGrant(r)
	h.cleanup()
	prefix := media.OutputPrefix(r.Key, r.ETag, r.Preset, r.Execution)
	for _, n := range media.OutputNames(video) {
		if _, ok := h.gr.Objects[r.Bucket+"/"+prefix+n]; ok {
			t.Fatalf("output %s kept", n)
		}
	}
}

// TestResultForAnotherExecutionDropped: a result object naming another
// execution is invalid output, and a transition carrying an old
// execution id matches nothing.
func TestResultForAnotherExecutionDropped(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	r, task := h.run(a)
	h.now = h.now.Add(2 * time.Minute)
	h.codecSucceeds(r, 60000)
	var res media.Result
	_ = json.Unmarshal(h.gr.Results[r.Execution], &res)
	res.Execution = strings.Repeat("0", 32)
	h.gr.Results[r.Execution], _ = json.Marshal(res)
	h.finish(task, media.ExitDone)
	h.track()
	wantState(t, h.row(a), stateFailed, media.CodeEngineFailed, (2 * time.Minute).Milliseconds())

	b := h.submit("acct1", "shop", "uploads/b.mov", video, "", 10<<20)
	h.eng.Script(mediatest.RunRejectedRetryable)
	h.launch(h.mustDispatch(media.ClassShort))
	h.launch(h.mustDispatch(media.ClassShort))
	cur := h.row(b)
	old := keyOf(cur)
	old.execution = strings.Repeat("1", 32)
	if err := h.jobs.commitDone(tctx, old, 1000, 1000, "{}", 10, stamp(h.now), h.now); err != nil {
		t.Fatal(err)
	}
	if err := h.jobs.failStop(tctx, old, media.CodeEngineFailed, 1000, "", 10, stamp(h.now), h.now); err != nil {
		t.Fatal(err)
	}
	if got := h.row(b); got.State != stateRunning || got.Settled || got.Execution != cur.Execution {
		t.Fatalf("an old execution's transition changed the row: %+v", got)
	}
}

func TestOutputSizeMismatchFails(t *testing.T) {
	for _, c := range []struct {
		name   string
		mutate func(h *harness, k string)
	}{
		{"size", func(h *harness, k string) { o := h.gr.Objects[k]; o.Size++; h.gr.Objects[k] = o }},
		{"etag", func(h *harness, k string) {
			o := h.gr.Objects[k]
			o.ETag = strings.Repeat("f", 32)
			h.gr.Objects[k] = o
		}},
		{"missing", func(h *harness, k string) { delete(h.gr.Objects, k) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, "", nil)
			a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
			r, task := h.run(a)
			h.now = h.now.Add(3 * time.Minute)
			h.codecSucceeds(r, 60000)
			c.mutate(h, r.Bucket+"/"+media.OutputPrefix(r.Key, r.ETag, r.Preset, r.Execution)+"poster.jpg")
			h.finish(task, media.ExitDone)
			h.track()
			wantState(t, h.row(a), stateFailed, media.CodeEngineFailed, (3 * time.Minute).Milliseconds())
		})
	}
}

// leakedTransfers are the transfers of r's execution as its task's
// overrides carry them, which any principal allowed to describe the task
// can read (spec §5.5, drills F1).
func (h *harness) leakedTransfers(r Job) media.Transfers {
	h.t.Helper()
	req := h.eng.Requests(r.Execution)
	var p media.Payload
	if len(req) != 1 || json.Unmarshal(req[0].Payload, &p) != nil {
		h.t.Fatalf("no payload for %s", r.Execution)
	}
	return p.Transfers
}

// TestCleanupWaitsForTheGrant (spec §11 A8, drills F1): a row that stops
// before its grant expires is cleaned at its grant bound, not when the
// stop is seen. Before the bound a leaked create-only PUT succeeds over a
// deleted result, as it does over a delete marker, so a cleanup then
// would not be the end of it; from the bound every new request through a
// transfer is refused. The fake's PUT is atomic, so this does not play a
// PUT begun before the bound that completes after it, A8's stated
// residual. A row seen after its bound is cleaned at once.
func TestCleanupWaitsForTheGrant(t *testing.T) {
	for _, c := range []struct {
		name  string
		exit  int
		state string
	}{
		{"done", media.ExitDone, stateDone},
		{"failed", media.ExitFailed, stateFailed},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, "", nil)
			a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
			r, task := h.run(a)
			tr := h.leakedTransfers(r)
			h.now = h.now.Add(3 * time.Minute)
			h.codecSucceeds(r, 60000)
			h.finish(task, c.exit)
			h.track()
			got := h.row(a)
			if got.State != c.state || !got.CleanupDue.Equal(grantBound(r.DispatchedAt)) {
				t.Fatalf("row %s, cleanup due %s; want %s at the grant bound %s", got.State, got.CleanupDue, c.state, grantBound(r.DispatchedAt))
			}
			// At the observation nothing is deleted.
			h.cleanup()
			if _, ok := h.gr.Results[r.Execution]; !ok || len(h.gr.Deleted) != 0 {
				t.Fatalf("cleaned before the grant bound: deleted %v", h.gr.Deleted)
			}

			// Why: the result's transfer is live until the grant expires,
			// and a create-only PUT succeeds once the result is gone. Had
			// cleanup deleted it now, every version included, it would be
			// back.
			saved := h.gr.Results[r.Execution]
			delete(h.gr.Results, r.Execution)
			h.now = h.now.Add(10 * time.Minute)
			if err := h.gr.Put(tr.URL(tr.Result), []byte("leaked")); err != nil {
				t.Fatalf("a leaked result PUT inside the grant: %v, want it accepted", err)
			}
			if err := h.gr.Put(tr.URL(tr.Result), []byte("again")); !errors.Is(err, mediatest.ErrPreconditionFailed) {
				t.Fatalf("a second leaked result PUT: %v, want 412", err)
			}
			h.gr.Results[r.Execution] = saved

			h.now = grantBound(r.DispatchedAt).Add(-time.Millisecond)
			h.cleanup()
			if len(h.gr.Deleted) != 0 {
				t.Fatalf("cleaned before the grant bound: %v", h.gr.Deleted)
			}
			h.now = grantBound(r.DispatchedAt)
			h.cleanup()
			if !h.row(a).CleanupDue.IsZero() {
				t.Fatal("not cleaned at the grant bound")
			}
			if _, ok := h.gr.Results[r.Execution]; ok {
				t.Fatal("result kept")
			}
			// From the bound, every new request through a transfer is
			// refused, so none of them brings anything back.
			if err := h.gr.Put(tr.URL(tr.Result), []byte("leaked")); !errors.Is(err, media.ErrDenied) {
				t.Fatalf("a leaked result PUT at the grant bound: %v, want refused", err)
			}
			for _, o := range tr.Outputs {
				err := h.gr.Put(tr.URL(o), []byte("leaked"))
				if c.state == stateDone && !errors.Is(err, media.ErrDenied) && !errors.Is(err, mediatest.ErrPreconditionFailed) {
					t.Fatalf("a leaked PUT of done output %s: %v", o.Name, err)
				}
				if c.state != stateDone && !errors.Is(err, media.ErrDenied) {
					t.Fatalf("a leaked PUT of cleaned output %s: %v, want refused", o.Name, err)
				}
			}
			if _, err := h.gr.ReadResult(tctx, r.Execution); !errors.Is(err, media.ErrNotFound) {
				t.Fatalf("the result after cleanup: %v", err)
			}
		})
	}

	t.Run("seen after the bound, cleaned at once", func(t *testing.T) {
		h := newHarness(t, "", nil)
		a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
		r, task := h.run(a)
		h.now = h.now.Add(3 * time.Minute)
		h.codecSucceeds(r, 60000)
		h.finish(task, media.ExitDone)
		seen := grantBound(r.DispatchedAt).Add(7 * time.Minute)
		h.now = seen
		h.track()
		if got := h.row(a); got.State != stateDone || !got.CleanupDue.Equal(seen) {
			t.Fatalf("row %s, cleanup due %s; want done at the observation %s", got.State, got.CleanupDue, seen)
		}
		h.cleanup()
		if _, ok := h.gr.Results[r.Execution]; ok {
			t.Fatal("result kept")
		}
	})
}

// TestGivenUpExecutionsAreCleaned (spec §11 A8, Astra round 1 P2-3): a
// task created and never started had its transfers in its overrides, so
// the execution the row gives up when it goes back to queued keeps a
// cleanup duty at its grant bound, whatever the row does next; and Prune
// keeps a row until that duty is done.
func TestGivenUpExecutionsAreCleaned(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	h.launch(h.mustDispatch(media.ClassShort))
	first := h.row(a)
	tr := h.leakedTransfers(first)
	if err := h.eng.FailStart(h.task(first).ARN, h.now); err != nil {
		t.Fatal(err)
	}
	h.track()
	if x, due := h.prior(a); x != first.Execution || !due.Equal(grantBound(first.DispatchedAt)) {
		t.Fatalf("after the start failure the duty is %q at %s", x, due)
	}
	// A leaked transfer writes while the grant is live.
	h.now = h.now.Add(10 * time.Minute)
	if err := h.gr.Put(tr.URL(tr.Result), []byte("leaked")); err != nil {
		t.Fatalf("a leaked result PUT: %v", err)
	}
	if err := h.gr.Put(tr.URL(tr.Outputs[0]), []byte("leaked")); err != nil {
		t.Fatalf("a leaked output PUT: %v", err)
	}
	// The row runs again under a new execution and ends done.
	second, task := h.run(a)
	h.now = h.now.Add(3 * time.Minute)
	h.codecSucceeds(second, 60000)
	h.finish(task, media.ExitDone)
	h.track()
	wantState(t, h.row(a), stateDone, "", (3 * time.Minute).Milliseconds())

	h.now = grantBound(first.DispatchedAt).Add(-time.Millisecond)
	h.cleanup()
	if _, ok := h.gr.Results[first.Execution]; !ok {
		t.Fatal("the given-up execution was cleaned before its grant bound")
	}
	h.now = grantBound(first.DispatchedAt)
	h.cleanup()
	if x, due := h.prior(a); x != "" || !due.IsZero() {
		t.Fatalf("the duty is still %q at %s", x, due)
	}
	if _, ok := h.gr.Results[first.Execution]; ok {
		t.Fatal("the given-up execution's result was kept")
	}
	prefix := first.Bucket + "/" + media.OutputPrefix(first.Key, first.ETag, first.Preset, first.Execution)
	for _, n := range media.OutputNames(video) {
		if _, ok := h.gr.Objects[prefix+n]; ok {
			t.Fatalf("the given-up execution's %s was kept", n)
		}
	}
	if err := h.gr.Put(tr.URL(tr.Result), []byte("leaked")); !errors.Is(err, media.ErrDenied) {
		t.Fatalf("a leaked result PUT after the bound: %v, want refused", err)
	}
	// The second execution's own cleanup is its own, at its own bound.
	if _, ok := h.gr.Results[second.Execution]; !ok {
		t.Fatal("the second execution's result was deleted with the first's")
	}
}

// TestPruneKeepsAGivenUpDuty: a failed row is not pruned while the duty of
// an execution it gave up is outstanding.
func TestPruneKeepsAGivenUpDuty(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	for range 2 {
		h.launch(h.mustDispatch(media.ClassShort))
		if err := h.eng.FailStart(h.task(h.row(a)).ARN, h.now); err != nil {
			t.Fatal(err)
		}
		h.track()
	}
	r := h.row(a)
	wantState(t, r, stateFailed, media.CodeEngineUnavailable, 0)
	if x, _ := h.prior(a); x == "" || x == r.Execution {
		t.Fatalf("the first execution's duty is %q", x)
	}
	h.now = h.now.Add(media.FailedRetention + 2*time.Hour)
	// The row's own cleanup done by hand, the given-up duty left.
	if _, err := h.db.ExecContext(tctx, `UPDATE media_jobs SET cleanup_due = 0`); err != nil {
		t.Fatal(err)
	}
	if err := h.jobs.Prune(tctx, h.now); err != nil {
		t.Fatal(err)
	}
	h.row(a) // still there
	h.cleanup()
	if err := h.jobs.Prune(tctx, h.now); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := h.db.QueryRowContext(tctx, `SELECT COUNT(*) FROM media_jobs`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d rows after the duty was done, %v", n, err)
	}
}

// TestNothingSentNoDuty: a launch that never called RunTask sent no
// transfer anywhere, so it leaves no cleanup duty.
func TestNothingSentNoDuty(t *testing.T) {
	ctx, cancel := context.WithCancel(tctx)
	defer cancel()
	h := newHarness(t, "", nil)
	h.jobs = New(h.db, Deps{
		Engine: h.eng, Grants: grantThenCancel{FakeGrants: h.gr, cancel: cancel}, Stores: h.stores,
		Allowance: func(_ context.Context, account string) (int64, error) { return h.allow[account], nil },
		Limits:    h.limits,
		Logf:      t.Logf,
	})
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	if err := h.jobs.Launch(ctx, h.mustDispatch(media.ClassShort), h.now); err != nil {
		t.Fatalf("launch: %v", err)
	}
	r := h.row(a)
	if x, due := h.prior(a); r.State != stateQueued || x != "" || !due.IsZero() {
		t.Fatalf("row %s, duty %q at %s; want queued with none", r.State, x, due)
	}
}

func TestCleanupSkipsDoneOutputs(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	r, task := h.run(a)
	h.now = h.now.Add(3 * time.Minute)
	h.codecSucceeds(r, 60000)
	h.finish(task, media.ExitDone)
	h.track()
	done := h.row(a)
	wantState(t, done, stateDone, "", (3 * time.Minute).Milliseconds())
	if done.Result == nil || done.Result.Execution != r.Execution || done.SourceMS != 60000 {
		t.Fatalf("done row %+v", done)
	}
	h.pastGrant(r)
	h.cleanup()
	if got := h.row(a); !got.CleanupDue.IsZero() {
		t.Fatal("cleanup_due kept")
	}
	if _, ok := h.gr.Results[r.Execution]; ok {
		t.Fatal("result object kept")
	}
	prefix := media.OutputPrefix(r.Key, r.ETag, r.Preset, r.Execution)
	for _, n := range media.OutputNames(video) {
		if _, ok := h.gr.Objects[r.Bucket+"/"+prefix+n]; !ok {
			t.Fatalf("done output %s deleted", n)
		}
	}
	if len(h.gr.Deleted) != 1 {
		t.Fatalf("deleted %v", h.gr.Deleted)
	}
}

// TestCleanupOfSettledRows (F7): done and failed settled rows are cleaned,
// each of the right objects; a row whose task may still run, or whose
// cleanup is not yet due, is not.
func TestCleanupOfSettledRows(t *testing.T) {
	h := newHarness(t, "account_short=3", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	b := h.submit("acct1", "shop", "uploads/b.mov", audio, "", 10<<20)
	ra, ta := h.run(a)
	rb, tb := h.run(b)
	h.now = h.now.Add(2 * time.Minute)
	h.codecSucceeds(ra, 60000)
	h.finish(ta, media.ExitDone)
	h.codecSucceeds(rb, 60000)
	h.finish(tb, media.ExitFailed) // exit 1 with a success result: engine_failed
	s := h.store("acct1", "shop")
	h.insert(Job{Account: "acct1", App: "shop", Incarnation: s.Incarnation, ID: "live", Key: "k", ETag: "e", Bytes: 1, Preset: video, Class: media.ClassShort,
		Bucket: s.Bucket, State: stateRunning, SubmittedAt: h.now, Execution: strings.Repeat("c", 32), TaskARN: "arn:none", DispatchedAt: h.now, GrantedS: 600, DeadlineS: 900,
		CleanupDue: h.now})
	h.insert(Job{Account: "acct1", App: "shop", Incarnation: s.Incarnation, ID: "later", Key: "k2", ETag: "e", Bytes: 1, Preset: video, Class: media.ClassShort,
		Bucket: s.Bucket, State: stateFailed, ErrorCode: media.CodeEngineLost, SubmittedAt: h.now, Execution: strings.Repeat("d", 32), DispatchedAt: h.now, GrantedS: 600, DeadlineS: 900,
		TaskStopped: true, Settled: true, ChargedMS: 930000, EndedAt: h.now, CleanupDue: h.now.Add(2 * time.Hour)})
	h.track()
	wantState(t, h.row(b), stateFailed, media.CodeEngineFailed, (2 * time.Minute).Milliseconds())
	h.gr.Deleted = nil
	h.pastGrant(ra)
	h.pastGrant(rb)
	h.cleanup()
	for _, j := range []Job{a, b} {
		if r := h.row(j); !r.CleanupDue.IsZero() {
			t.Fatalf("%s cleanup_due kept", r.State)
		}
	}
	deleted := strings.Join(h.gr.Deleted, "\n")
	pa := ra.Bucket + "/" + media.OutputPrefix(ra.Key, ra.ETag, ra.Preset, ra.Execution)
	pb := rb.Bucket + "/" + media.OutputPrefix(rb.Key, rb.ETag, rb.Preset, rb.Execution)
	if strings.Contains(deleted, pa) || !strings.Contains(deleted, media.ResultKey(ra.Execution)) {
		t.Fatalf("done row's deletes: %s", deleted)
	}
	for _, n := range media.OutputNames(audio) {
		if !strings.Contains(deleted, pb+n) {
			t.Fatalf("failed row's %s kept: %s", n, deleted)
		}
	}
	if !strings.Contains(deleted, media.ResultKey(rb.Execution)) || strings.Contains(deleted, strings.Repeat("c", 32)) || strings.Contains(deleted, strings.Repeat("d", 32)) {
		t.Fatalf("deletes: %s", deleted)
	}
	h.now = h.now.Add(time.Hour)
	h.cleanup()
	if !strings.Contains(strings.Join(h.gr.Deleted, "\n"), strings.Repeat("d", 32)) {
		t.Fatal("the due engine_lost row was not cleaned")
	}
}

// TestPruneKeepsObligations: only settled, stopped, cleaned rows that are
// retired or failed and ended FailedRetention ago are deleted.
func TestPruneKeepsObligations(t *testing.T) {
	h := newHarness(t, "", nil)
	s := h.store("acct1", "shop")
	old := h.now.Add(-media.FailedRetention - time.Hour)
	base := Job{Account: "acct1", App: "shop", Incarnation: s.Incarnation, Key: "k", ETag: "e", Bytes: 1, Preset: video, Class: media.ClassShort,
		Bucket: s.Bucket, SubmittedAt: old, Execution: strings.Repeat("e", 32), DispatchedAt: old, GrantedS: 600, DeadlineS: 900, EndedAt: old}
	rows := map[string]struct {
		mutate func(j *Job)
		gone   bool
	}{
		"failed":       {func(j *Job) { j.State, j.Settled, j.TaskStopped = stateFailed, true, true }, true},
		"retired done": {func(j *Job) { j.State, j.Settled, j.TaskStopped, j.RetiredAt = stateDone, true, true, old }, true},
		"done":         {func(j *Job) { j.State, j.Settled, j.TaskStopped = stateDone, true, true }, false},
		"cleanup due":  {func(j *Job) { j.State, j.Settled, j.TaskStopped, j.CleanupDue = stateFailed, true, true, old }, false},
		"task may run": {func(j *Job) { j.State, j.Settled, j.TaskStopped = stateFailed, true, false }, false},
		"unsettled":    {func(j *Job) { j.State, j.RetiredAt, j.EndedAt = stateRunning, old, time.Time{} }, false},
		"failed recently": {func(j *Job) {
			j.State, j.Settled, j.TaskStopped, j.EndedAt = stateFailed, true, true, h.now.Add(-time.Hour)
		}, false},
	}
	for name, c := range rows {
		j := base
		j.ID = name
		c.mutate(&j)
		h.insert(j)
	}
	if err := h.jobs.Prune(tctx, h.now); err != nil {
		t.Fatal(err)
	}
	for name, c := range rows {
		var n int
		if err := h.db.QueryRow(`SELECT COUNT(*) FROM media_jobs WHERE job_id = ?`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if (n == 0) != c.gone {
			t.Errorf("%s: %d rows left, want gone %v", name, n, c.gone)
		}
	}
}

// TestChargeLandsInTheMonthItEnded (Review Focus 4).
func TestChargeLandsInTheMonthItEnded(t *testing.T) {
	h := newHarness(t, "", nil)
	h.now = time.Date(2026, 11, 30, 23, 58, 0, 0, time.UTC)
	nov, dec := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	r, task := h.run(a)
	reserved := int64(10 * 930 * 1000) // max(600, 900 + 30) s
	if u := h.usage("acct1", nov); u.Reserved != reserved || u.Charged != 0 {
		t.Fatalf("November while running: %+v", u)
	}
	h.now = time.Date(2026, 12, 1, 0, 1, 0, 0, time.UTC)
	if u := h.usage("acct1", dec); u.Reserved != reserved || u.Charged != 0 {
		t.Fatalf("December while running: %+v", u)
	}
	h.now = time.Date(2026, 12, 1, 0, 3, 0, 0, time.UTC)
	h.codecSucceeds(r, 120000)
	h.finish(task, media.ExitDone)
	h.track()
	if u := h.usage("acct1", nov); u != (Usage{}) {
		t.Fatalf("November after the finish: %+v", u)
	}
	if u := h.usage("acct1", dec); u.Charged != 10*120000 || u.Reserved != 0 {
		t.Fatalf("December after the finish: %+v", u)
	}
	if m, err := h.jobs.ChargedMinutes(tctx, "acct1", dec); err != nil || m != 2 {
		t.Fatalf("charged minutes %d %v", m, err)
	}
	if m, _ := h.jobs.ChargedMinutes(tctx, "acct1", nov); m != 0 {
		t.Fatalf("November charged minutes %d", m)
	}
}

// TestWritesDeniedBetweenSubmitAndDispatch (Review Focus 5).
func TestWritesDeniedBetweenSubmitAndDispatch(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	h.store("acct1", "shop").WritesDenied = true
	if h.dispatch(media.ClassShort) != nil {
		t.Fatal("dispatched to a write-denied store")
	}
	wantState(t, h.row(a), stateFailed, media.CodeStoreWritesDenied, 0)
	if len(h.eng.Executions()) != 0 {
		t.Fatal("a Run")
	}

	h.store("acct1", "shop").WritesDenied = false
	b := h.submit("acct1", "shop", "uploads/b.mov", video, "", 10<<20)
	r, task := h.run(b)
	h.store("acct1", "shop").WritesDenied = true
	h.now = h.now.Add(3 * time.Minute)
	h.codecSucceeds(r, 60000)
	h.finish(task, media.ExitDone)
	h.track()
	wantState(t, h.row(b), stateDone, "", (3 * time.Minute).Milliseconds())
}

// TestStoreChangedAtDispatch: a store gone, or another incarnation, fails
// the queued row store_changed, uncharged.
func TestStoreChangedAtDispatch(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	b := h.submit("acct1", "blog", "uploads/b.mov", video, "", 10<<20)
	h.store("acct1", "shop").Incarnation = "inc-new"
	h.store("acct1", "blog").Exists = false
	if h.dispatch(media.ClassShort) != nil {
		t.Fatal("dispatched")
	}
	wantState(t, h.row(a), stateFailed, media.CodeStoreChanged, 0)
	wantState(t, h.row(b), stateFailed, media.CodeStoreChanged, 0)
}

func TestAudioWeighsATenth(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.m4a", audio, "", 10<<20)
	r, task := h.run(a)
	h.now = h.now.Add(3 * time.Minute)
	h.codecSucceeds(r, (60 * time.Minute).Milliseconds())
	h.finish(task, media.ExitDone)
	h.track()
	wantState(t, h.row(a), stateDone, "", (3 * time.Minute).Milliseconds())
	if m, err := h.jobs.ChargedMinutes(tctx, "acct1", h.now); err != nil || m != 6 {
		t.Fatalf("charged %d minutes, want 6 (%v)", m, err)
	}
	b := h.submit("acct1", "shop", "uploads/b.m4a", audio, media.ClassLong, 1<<30)
	h.run(b)
	if u := h.usage("acct1", h.now); u.Reserved != 28800*1000 || u.Reserved/unitsPerMinute != 48 {
		t.Fatalf("long audio reserves %d units, want 48 minutes", u.Reserved)
	}
}

// TestDoneChargedByDuration (F6, A2).
func TestDoneChargedByDuration(t *testing.T) {
	h := newHarness(t, "account_short=3", nil)
	cases := []struct {
		key      string
		duration int64
		state    string
		code     string
	}{
		{"uploads/a.mov", (2 * time.Minute).Milliseconds(), stateDone, ""},
		{"uploads/b.mov", 600*1000 + 1, stateFailed, media.CodeEngineFailed},
		{"uploads/c.mov", 600 * 1000, stateDone, ""},
	}
	var jobs, rows []Job
	var tasks []media.Task
	for _, c := range cases {
		jobs = append(jobs, h.submit("acct1", "shop", c.key, video, "", 10<<20))
	}
	for _, j := range jobs {
		r, task := h.run(j)
		rows, tasks = append(rows, r), append(tasks, task)
	}
	h.now = h.now.Add(9 * time.Minute)
	for i, c := range cases {
		h.codecSucceeds(rows[i], c.duration)
		h.finish(tasks[i], media.ExitDone)
	}
	h.track()
	runtime := (9 * time.Minute).Milliseconds()
	var want int64
	for i, c := range cases {
		r := h.row(rows[i])
		wantState(t, r, c.state, c.code, runtime)
		if c.state == stateDone {
			if r.SourceMS != c.duration {
				t.Fatalf("%s source_ms %d", c.key, r.SourceMS)
			}
			want += 10 * c.duration
		} else {
			want += 10 * runtime
		}
	}
	if u := h.usage("acct1", h.now); u.Charged != want {
		t.Fatalf("charged %d units, want %d", u.Charged, want)
	}
}

// TestDispatchRefusesUnsafeRevision (F5).
func TestDispatchRefusesUnsafeRevision(t *testing.T) {
	h := newHarness(t, "", nil)
	v := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	h.eng.Misconfigure(media.ClassKey{Preset: video, Class: media.ClassShort}, "depends_on")
	h.restart()
	if h.dispatch(media.ClassShort) != nil {
		t.Fatal("dispatched on a refused revision")
	}
	if r := h.row(v); r.State != stateQueued || r.Execution != "" || r.GrantedS != 0 || len(h.eng.Executions()) != 0 {
		t.Fatalf("row %+v", r)
	}
	if u := h.usage("acct1", h.now); u.Reserved != 0 {
		t.Fatal("reserved")
	}
	au := h.submit("acct1", "shop", "uploads/a.m4a", audio, "", 10<<20)
	if l := h.mustDispatch(media.ClassShort); l.job.ID != au.ID {
		t.Fatal("the audio row did not dispatch")
	}
	h.eng.Misconfigure(media.ClassKey{Preset: video, Class: media.ClassShort}, "")
	if l := h.mustDispatch(media.ClassShort); l.job.ID != v.ID {
		t.Fatal("the video row did not dispatch on a sound revision")
	}
}

// TestOversizedResultSettles (F15).
func TestOversizedResultSettles(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	r, task := h.run(a)
	h.now = h.now.Add(4 * time.Minute)
	h.codecSucceeds(r, 60000)
	h.gr.ResultTooLarge[r.Execution] = true
	h.finish(task, media.ExitDone)
	h.track()
	wantState(t, h.row(a), stateFailed, media.CodeEngineFailed, (4 * time.Minute).Milliseconds())
	if h.live(media.ClassShort) != 0 {
		t.Fatal("capacity held")
	}
	delete(h.gr.ResultTooLarge, r.Execution)
	h.pastGrant(r)
	h.cleanup()
	if _, ok := h.gr.Results[r.Execution]; ok {
		t.Fatal("result kept")
	}
	prefix := media.OutputPrefix(r.Key, r.ETag, r.Preset, r.Execution)
	for _, n := range media.OutputNames(video) {
		if _, ok := h.gr.Objects[r.Bucket+"/"+prefix+n]; ok {
			t.Fatalf("output %s kept", n)
		}
	}
}

// TestRetiredBetweenValidationAndCommit (F7).
func TestRetiredBetweenValidationAndCommit(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	r, task := h.run(a)
	h.now = h.now.Add(5 * time.Minute)
	h.codecSucceeds(r, 60000)
	h.finish(task, media.ExitDone)
	called := false
	beforeSuccessCommit = func() {
		called = true
		unlock := h.stores.Lock("acct1", "shop")
		defer unlock()
		if _, err := h.jobs.Retire(tctx, Scope{"acct1", "shop"}, h.now); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { beforeSuccessCommit = nil })
	h.track()
	if !called {
		t.Fatal("the hook did not run")
	}
	got := h.row(a)
	wantState(t, got, stateFailed, media.CodeRetired, (5 * time.Minute).Milliseconds())
	if got.Result != nil || got.SourceMS != 0 || got.CleanupDue.IsZero() {
		t.Fatalf("row %+v", got)
	}
}

// TestLaunchStaleIsRefused: a launch past GrantMintSlack, or whose grant
// outlives the cleanup bound, mints nothing usable and starts nothing.
func TestLaunchStaleIsRefused(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	l := h.mustDispatch(media.ClassShort)
	h.now = h.now.Add(media.GrantMintSlack + time.Millisecond)
	if err := h.jobs.Launch(tctx, l, h.now); !errors.Is(err, ErrLaunchStale) {
		t.Fatalf("stale launch: %v", err)
	}
	if len(h.eng.Executions()) != 0 || len(h.gr.Granted) != 0 {
		t.Fatal("a stale launch made a Grant or a Run")
	}
	r := h.row(a)
	if r.State != stateQueued || r.StartFailures != 1 || r.Settled || r.ChargedMS != 0 {
		t.Fatalf("row %+v", r)
	}

	// The launch is on time by the pass's clock, but the grant would
	// expire after the cleanup bound.
	l = h.mustDispatch(media.ClassShort)
	h.gr.Now = func() time.Time { return h.now.Add(media.GrantMintSlack + time.Second) }
	if err := h.jobs.Launch(tctx, l, h.now); !errors.Is(err, ErrLaunchStale) {
		t.Fatalf("late grant: %v", err)
	}
	if len(h.eng.Executions()) != 0 {
		t.Fatal("a Run with a grant past the cleanup bound")
	}
	wantState(t, h.row(a), stateFailed, media.CodeEngineUnavailable, 0)
}

func TestSummary(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	h.submit("acct1", "shop", "uploads/b.mov", video, media.ClassLong, 10<<20)
	h.submit("acct2", "shop", "uploads/c.mov", video, "", 10<<20)
	h.history("acct2", "h1", video, media.ClassShort, 1000)
	h.run(a)
	s, err := h.jobs.Summary(tctx, h.now)
	if err != nil {
		t.Fatal(err)
	}
	if s.Queued[media.ClassShort] != 1 || s.Queued[media.ClassLong] != 1 || s.Running[media.ClassShort] != 1 || s.Running[media.ClassLong] != 0 ||
		s.Done24h != 0 || s.Failed24h != 1 || s.FailedByCode[media.CodeEngineFailed] != 1 {
		t.Fatalf("summary %+v", s)
	}
	if s, _ := h.jobs.Summary(tctx, h.now.Add(25*time.Hour)); s.Failed24h != 0 {
		t.Fatalf("a failure older than 24 hours counted: %+v", s)
	}
}

// TestPassRunsTheLifecycle: one Pass dispatches and launches, a later one
// settles, and the first Pass at the grant bound cleans.
func TestPassRunsTheLifecycle(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	if err := h.jobs.Pass(tctx, h.now); err != nil {
		t.Fatal(err)
	}
	r := h.row(a)
	task := h.task(r)
	if r.TaskARN != task.ARN {
		t.Fatalf("row %+v", r)
	}
	if err := h.eng.Start(task.ARN, h.now); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(2 * time.Minute)
	h.codecSucceeds(r, 60000)
	h.finish(task, media.ExitDone)
	if err := h.jobs.Pass(tctx, h.now); err != nil {
		t.Fatal(err)
	}
	got := h.row(a)
	wantState(t, got, stateDone, "", (2 * time.Minute).Milliseconds())
	if !got.CleanupDue.Equal(grantBound(r.DispatchedAt)) {
		t.Fatalf("cleanup due %s, want the grant bound %s", got.CleanupDue, grantBound(r.DispatchedAt))
	}
	h.pastGrant(r)
	if err := h.jobs.Pass(tctx, h.now); err != nil {
		t.Fatal(err)
	}
	if !h.row(a).CleanupDue.IsZero() {
		t.Fatal("not cleaned in the pass at the grant bound")
	}
	if _, ok := h.gr.Results[r.Execution]; ok {
		t.Fatal("result kept")
	}
}

// TestDelayedTrackingAcrossMonthEnd (Astra P2): a task that stopped on
// 30 November and is first tracked on 1 December, after a restart, is
// charged to November, the month ECS says it stopped in; its cleanup is
// due from the observation or the grant bound, whichever is later.
func TestDelayedTrackingAcrossMonthEnd(t *testing.T) {
	nov, dec := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	stop := time.Date(2026, 11, 30, 23, 57, 0, 0, time.UTC)
	seen := time.Date(2026, 12, 1, 0, 1, 0, 0, time.UTC)
	for _, c := range []struct {
		name   string
		exit   int
		state  string
		code   string
		charge int64 // units
	}{
		{"success", media.ExitDone, stateDone, "", 10 * 60000},
		{"failure", media.ExitFailed, stateFailed, media.CodeEngineFailed, 10 * (5 * time.Minute).Milliseconds()},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, "", nil)
			h.now = stop.Add(-5*time.Minute - time.Second)
			a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
			r, task := h.run(a)
			h.now = stop
			if c.exit == media.ExitDone {
				h.codecSucceeds(r, 60000)
			}
			h.finish(task, c.exit)
			h.now = seen
			h.restart()
			h.track()
			got := h.row(a)
			wantState(t, got, c.state, c.code, (5 * time.Minute).Milliseconds())
			due := seen
			if b := grantBound(r.DispatchedAt); b.After(due) {
				due = b
			}
			if !got.EndedAt.Equal(stop) || !got.CleanupDue.Equal(due) {
				t.Fatalf("ended_at %s, cleanup_due %s; want ECS's stop %s and %s", got.EndedAt, got.CleanupDue, stop, due)
			}
			if u := h.usage("acct1", nov); u.Charged != c.charge || u.Reserved != 0 {
				t.Fatalf("November: %+v, want %d units charged", u, c.charge)
			}
			if u := h.usage("acct1", dec); u != (Usage{}) {
				t.Fatalf("December: %+v, want nothing", u)
			}
		})
	}
}

// TestEndedAtFallback: with no usable stop time from ECS, a settlement
// ends at the observation time; a stop time after it defers settlement.
func TestEndedAtFallback(t *testing.T) {
	now := testStart
	start := now.Add(-10 * time.Minute)
	for _, c := range []struct {
		name string
		t    media.Task
		want time.Time
		ok   bool
	}{
		{"stop time", media.Task{StartedAt: start, StoppedAt: now.Add(-time.Minute)}, now.Add(-time.Minute), true},
		{"stop time equal to now", media.Task{StartedAt: start, StoppedAt: now}, now, true},
		{"no stop time", media.Task{StartedAt: start}, now, true},
		{"stop before start", media.Task{StartedAt: start, StoppedAt: start.Add(-time.Second)}, now, true},
		{"stop after now", media.Task{StartedAt: start, StoppedAt: now.Add(time.Second)}, time.Time{}, false},
	} {
		got, ok := endedAt(c.t, now)
		if ok != c.ok || ok && got != c.want.UnixMilli() {
			t.Errorf("%s: ended %s ok %v, want %s ok %v", c.name, time.UnixMilli(got).UTC(), ok, c.want, c.ok)
		}
	}
}

// TestStopAfterThePassBeganWaits (Astra P2, round 2): a pass that began at
// 23:59:59 on 30 November sees a task ECS stopped at 00:00:01 on 1
// December. It does not settle it, so the reservation is held; the next
// pass settles it at the stop time, in December.
func TestStopAfterThePassBeganWaits(t *testing.T) {
	nov, dec := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	passStart := time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC)
	stop := time.Date(2026, 12, 1, 0, 0, 1, 0, time.UTC)
	for _, c := range []struct {
		name   string
		exit   int
		state  string
		code   string
		charge int64 // units
	}{
		{"success", media.ExitDone, stateDone, "", 10 * 60000},
		{"failure", media.ExitFailed, stateFailed, media.CodeEngineFailed, 10 * (5 * time.Minute).Milliseconds()},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, "", nil)
			h.now = stop.Add(-5*time.Minute - time.Second)
			a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
			r, task := h.run(a)
			h.now = stop
			if c.exit == media.ExitDone {
				h.codecSucceeds(r, 60000)
			}
			h.finish(task, c.exit)
			if err := h.jobs.Pass(tctx, passStart); err != nil {
				t.Fatal(err)
			}
			got := h.row(a)
			if got.State != stateRunning || got.Settled || got.TaskStopped || got.ChargedMS != 0 {
				t.Fatalf("after the pass that began before the stop: %+v", got)
			}
			if u := h.usage("acct1", nov); u.Charged != 0 || u.Reserved != 10*930*1000 {
				t.Fatalf("November after the first pass: %+v, want the reservation held", u)
			}
			if h.live(media.ClassShort) != 1 {
				t.Fatal("the place was released before the row settled")
			}
			h.now = stop.Add(media.PassEvery)
			if err := h.jobs.Pass(tctx, h.now); err != nil {
				t.Fatal(err)
			}
			got = h.row(a)
			wantState(t, got, c.state, c.code, (5 * time.Minute).Milliseconds())
			if !got.EndedAt.Equal(stop) {
				t.Fatalf("ended_at %s, want ECS's stop %s", got.EndedAt, stop)
			}
			if u := h.usage("acct1", dec); u.Charged != c.charge || u.Reserved != 0 {
				t.Fatalf("December: %+v, want %d units charged", u, c.charge)
			}
			if u := h.usage("acct1", nov); u != (Usage{}) {
				t.Fatalf("November: %+v, want nothing", u)
			}
		})
	}
}

// TestOutputSwappedAfterALostAnswerFails (plan 3 Task 6 fix 1, Astra
// P1): the codec's first PUT committed and its answer was lost; the
// app's own credentials then put other bytes of the same length at the
// key, and the codec's retry met 412. The codec reports the MD5 of what
// it sent; the object's HEAD answers the replacement's ETag; Track takes
// nothing from HEAD and fails the job engine_failed.
func TestOutputSwappedAfterALostAnswerFails(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	r, task := h.run(a)
	h.now = h.now.Add(2 * time.Minute)
	h.codecSucceeds(r, 60000)
	k := r.Bucket + "/" + media.OutputPrefix(r.Key, r.ETag, r.Preset, r.Execution) + "video.mp4"
	o := h.gr.Objects[k]
	o.ETag = fmt.Sprintf("%032x", 0xbad) // same size, other bytes
	h.gr.Objects[k] = o
	h.finish(task, media.ExitDone)
	h.track()
	got := h.row(a)
	wantState(t, got, stateFailed, media.CodeEngineFailed, (2 * time.Minute).Milliseconds())
	if got.Result != nil {
		t.Fatalf("a failed row stored a result: %+v", got.Result)
	}
}

// TestOutputWithNoETagFails: a result reporting an output with no ETag,
// which the console used to fill from HEAD, is invalid output:
// ParseResult refuses it and the job fails engine_failed.
func TestOutputWithNoETagFails(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	r, task := h.run(a)
	h.now = h.now.Add(2 * time.Minute)
	h.codecSucceeds(r, 60000)
	var res media.Result
	if err := json.Unmarshal(h.gr.Results[r.Execution], &res); err != nil {
		t.Fatal(err)
	}
	res.Outputs[0].ETag = ""
	h.gr.Results[r.Execution], _ = json.Marshal(res)
	h.finish(task, media.ExitDone)
	h.track()
	wantState(t, h.row(a), stateFailed, media.CodeEngineFailed, (2 * time.Minute).Milliseconds())
}

// TestOutputHeadDeniedWaits (controller ruling): a HEAD answering
// ErrDenied is like any other HEAD error: the row is left for the next
// pass, nothing deleted, and settles by the normal path once HEAD works.
func TestOutputHeadDeniedWaits(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	r, task := h.run(a)
	h.now = h.now.Add(3 * time.Minute)
	h.codecSucceeds(r, 60000)
	k := r.Bucket + "/" + media.OutputPrefix(r.Key, r.ETag, r.Preset, r.Execution) + "poster.jpg"
	o := h.gr.Objects[k]
	o.Infected = true
	h.gr.Objects[k] = o
	h.finish(task, media.ExitDone)
	h.track()
	h.cleanup()
	if got := h.row(a); got.State != stateRunning || got.TaskStopped || got.Settled || len(h.gr.Deleted) != 0 {
		t.Fatalf("after a denied HEAD: %+v, deleted %v", got, h.gr.Deleted)
	}
	o.Infected = false
	h.gr.Objects[k] = o
	h.now = h.now.Add(time.Minute)
	h.track()
	wantState(t, h.row(a), stateDone, "", (3 * time.Minute).Milliseconds())
}

// TestPassStopsTheClassAfterAFailedLaunch (Fable): a launch that does not
// leave its row running ends the class's dispatch for the pass, so a
// brief RunTask throttle does not take both strikes from every queued
// row in one pass.
func TestPassStopsTheClassAfterAFailedLaunch(t *testing.T) {
	h := newHarness(t, "", nil)
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	b := h.submit("acct1", "shop", "uploads/b.mov", video, "", 10<<20)
	h.eng.Script(mediatest.RunRejectedRetryable, mediatest.RunRejectedRetryable)
	if err := h.jobs.Pass(tctx, h.now); err != nil {
		t.Fatal(err)
	}
	ra, rb := h.row(a), h.row(b)
	if ra.State != stateQueued || ra.StartFailures != 1 || ra.Settled {
		t.Fatalf("first row after one pass: %+v", ra)
	}
	if rb.State != stateQueued || rb.StartFailures != 0 || rb.Execution != "" || !rb.DispatchedAt.IsZero() {
		t.Fatalf("second row after one pass: %+v", rb)
	}
	if n := len(h.eng.Executions()); n != 1 {
		t.Fatalf("%d Runs in one pass, want 1", n)
	}
}

// TestShortVideoRefusesAbove1080p (spec §11 A7): the short video class's
// payload asks the codec to refuse a source above 1080p with
// needs_long_class; the long video class and both audio classes do not.
func TestShortVideoRefusesAbove1080p(t *testing.T) {
	h := newHarness(t, "account_short=4,account_long=4,long=4", nil)
	for _, c := range []struct {
		key, preset, class string
		size               int64
		want               bool
	}{
		{"uploads/short.mov", video, "", 10 << 20, true},
		{"uploads/long.mov", video, media.ClassLong, 10 << 20, false},
		{"uploads/short.m4a", audio, "", 10 << 20, false},
		{"uploads/long.m4a", audio, media.ClassLong, 10 << 20, false},
	} {
		j := h.submit("acct1", "shop", c.key, c.preset, c.class, c.size)
		r, _ := h.run(j)
		req := h.eng.Requests(r.Execution)
		var p media.Payload
		if len(req) != 1 || json.Unmarshal(req[0].Payload, &p) != nil {
			t.Fatalf("%s: no payload", c.key)
		}
		if c.preset == audio && p.Limits.MaxHDRMS != 0 {
			t.Errorf("%s: an audio payload carries an HDR maximum %d", c.key, p.Limits.MaxHDRMS)
		}
		if p.Limits.Above1080pNeedsLong != c.want {
			t.Errorf("%s (%s): Above1080pNeedsLong %v, want %v", c.key, r.Class, p.Limits.Above1080pNeedsLong, c.want)
		}
	}
}

// TestAbove1080pCountsTwice (Paul's option A, 2026-11-20; spec §11 A7):
// a settled row is charged at its source's weight from the probe's
// dimensions, stored on the row; above 1080p counts twice on the long
// video class, at most the class's reservation weight elsewhere, and a
// row with no source facts is charged at weight 1.
func TestAbove1080pCountsTwice(t *testing.T) {
	h := newHarness(t, "account_short=4,account_long=4,long=4", nil)
	minute := time.Minute.Milliseconds()
	type step struct {
		key, class   string
		w, hgt       int
		durationMS   int64
		exit         int
		state, code  string
		weight       int64
		chargedUnits int64
	}
	runtime := 5 * minute
	for _, c := range []step{
		// Done: w x source duration.
		{"uploads/4k.mov", media.ClassLong, 3840, 2160, 20 * minute, media.ExitDone, stateDone, "", 20, 20 * 20 * minute},
		{"uploads/portrait-4k.mov", media.ClassLong, 2160, 3840, 3 * minute, media.ExitDone, stateDone, "", 20, 20 * 3 * minute},
		{"uploads/1080p-long.mov", media.ClassLong, 1920, 1080, 20 * minute, media.ExitDone, stateDone, "", 10, 10 * 20 * minute},
		// A short row reports a source above 1080p only from a codec that
		// ignored its payload: still weight 1, its reservation's.
		{"uploads/short-4k.mov", "", 3840, 2160, 2 * minute, media.ExitDone, stateDone, "", 10, 10 * 2 * minute},
		// Failed with no result: no facts, weight 1 x engine time.
		{"uploads/lost-facts.mov", media.ClassLong, 0, 0, 0, media.ExitFailed, stateFailed, media.CodeEngineFailed, 10, 10 * runtime},
	} {
		j := h.submit("acct1", "shop", c.key, video, c.class, 10<<20)
		r, task := h.run(j)
		h.now = h.now.Add(time.Duration(runtime) * time.Millisecond)
		if c.exit == media.ExitDone {
			h.codecSucceedsAt(r, c.durationMS, c.w, c.hgt)
		}
		h.finish(task, c.exit)
		h.track()
		got := h.row(j)
		wantState(t, got, c.state, c.code, runtime)
		if got.WeightTenths != c.weight {
			t.Errorf("%s: weight %d, want %d", c.key, got.WeightTenths, c.weight)
		}
	}
	// A failure whose result carries the probe's facts: a long 4K source
	// refused at the probe is charged twice its engine time.
	j := h.submit("acct1", "shop", "uploads/4k-refused.mov", video, media.ClassLong, 10<<20)
	r, task := h.run(j)
	h.now = h.now.Add(time.Duration(runtime) * time.Millisecond)
	b, _ := json.Marshal(media.Result{V: media.ResultVersion, Execution: r.Execution, Error: media.CodeSourceTooLong,
		Source: &media.SourceFacts{DurationMS: 40 * minute, Width: 3840, Height: 2160, VideoCodec: "hevc"}})
	h.gr.Results[r.Execution] = b
	h.finish(task, media.ExitFailed)
	h.track()
	got := h.row(j)
	wantState(t, got, stateFailed, media.CodeSourceTooLong, runtime)
	if got.WeightTenths != 20 {
		t.Errorf("refused 4K: weight %d, want 20", got.WeightTenths)
	}
	// In allowance minutes: 2 x 20 + 2 x 3 + 20 + 2 + 5 + 2 x 5 = 83.
	want := (20*20 + 20*3 + 10*20 + 10*2 + 10*5 + 20*5) * minute
	if u := h.usage("acct1", h.now); u.Charged != want || u.Reserved != 0 {
		t.Fatalf("usage %+v, want %d charged", u, want)
	}
	if m, err := h.jobs.ChargedMinutes(tctx, "acct1", h.now); err != nil || m != 83 {
		t.Fatalf("charged %d minutes, want 83 (%v)", m, err)
	}
}

// TestLongVideoReservesTwice: before the probe nothing says whether a
// long video is above 1080p, so it reserves at weight 2; a short video,
// which never converts one, and audio keep their weights.
func TestLongVideoReservesTwice(t *testing.T) {
	h := newHarness(t, "account_short=4,account_long=4,long=4", nil)
	stop := media.StopGrace.Milliseconds()
	for _, c := range []struct {
		key, preset, class string
		want               int64
	}{
		{"uploads/long.mov", video, media.ClassLong, 20 * (3 * time.Hour).Milliseconds()},
		{"uploads/short.mov", video, "", 10 * ((15 * time.Minute).Milliseconds() + stop)},
		{"uploads/long.m4a", audio, media.ClassLong, 1 * (8 * time.Hour).Milliseconds()},
	} {
		before := h.usage("acct1", h.now).Reserved
		j := h.submit("acct1", "shop", c.key, c.preset, c.class, 10<<20)
		h.run(j)
		if got := h.usage("acct1", h.now).Reserved - before; got != c.want {
			t.Errorf("%s reserves %d units, want %d", c.key, got, c.want)
		}
	}
}

// TestLegacyRowsKeepTheirWeight: a table made before weight_tenths gains
// it through Migrations, and a row settled before then (weight 0) is
// charged at its preset's weight, as it was.
func TestLegacyRowsKeepTheirWeight(t *testing.T) {
	db, err := sql.Open("sqlite", fmt.Sprintf("file:mediajobs%d?mode=memory&cache=shared", dbSeq.Add(1)))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	legacy := strings.Replace(Schema[0], "ended_at INTEGER NOT NULL DEFAULT 0,\n  weight_tenths INTEGER NOT NULL DEFAULT 0,", "ended_at INTEGER NOT NULL DEFAULT 0,", 1)
	if legacy == Schema[0] {
		t.Fatal("the legacy table still has weight_tenths: the test no longer models the old schema")
	}
	if _, err := db.Exec(legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO media_jobs (account, app, incarnation, job_id, key, etag, bytes, preset, class, bucket, state,
		submitted_at, execution_id, settled, source_ms, charged_ms, ended_at, task_stopped) VALUES
		('acct1', 'shop', 'i', 'v', 'k', 'e', 1, ?, 'long', 'b', 'done', 1, 'x', 1, 60000, 1, ?, 1),
		('acct1', 'shop', 'i', 'a', 'k', 'e', 1, ?, 'long', 'b', 'failed', 1, 'y', 1, 0, 600000, ?, 1)`,
		video, testStart.UnixMilli(), audio, testStart.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range append(append([]string{}, Schema...), Migrations...) {
		if _, err := db.Exec(stmt); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	// Again, as every console start runs them: a duplicate column only.
	for _, stmt := range Migrations {
		if _, err := db.Exec(stmt); err == nil || !strings.Contains(err.Error(), "duplicate column") {
			t.Fatalf("a second run of %s: %v", stmt, err)
		}
	}
	j := New(db, Deps{})
	u, err := j.Usage(tctx, "acct1", testStart)
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(10*60000 + 1*600000); u.Charged != want {
		t.Fatalf("legacy rows charged %d units, want %d", u.Charged, want)
	}
}

// TestThreeHourSDRConverts (spec §11 A9, Paul 2026-11-25: LiveKit Cloud
// records up to 3 hours a file): with the default limits a long video is
// granted 3 hours and reserved at weight 2, 360 allowance minutes; its
// payload names the three maximums; the codec's own probe check, given
// that payload, converts 3 hours of SDR up to 1080p and refuses 1 ms more,
// while HDR up to 1080p keeps 75 minutes and above 1080p keeps 30. Done at
// 3 hours of 1080p, the job is charged 180 minutes at weight 1.
func TestThreeHourSDRConverts(t *testing.T) {
	h := newHarness(t, "", nil)
	j := h.submit("acct1", "shop", "uploads/stream.mp4", video, media.ClassLong, 3<<30)
	r, task := h.run(j)
	if r.GrantedS != 3*3600 || r.DeadlineS != 50*60 {
		t.Fatalf("granted %d s, deadline %d s; want 10800 and 3000", r.GrantedS, r.DeadlineS)
	}
	if u := h.usage("acct1", h.now); u.Reserved != 20*(3*time.Hour).Milliseconds() || u.Charged != 0 {
		t.Fatalf("usage %+v, want 360 minutes reserved", u)
	}
	req := h.eng.Requests(r.Execution)
	var p media.Payload
	if len(req) != 1 || json.Unmarshal(req[0].Payload, &p) != nil {
		t.Fatalf("run requests %+v", req)
	}
	want := media.JobLimits{SourceBytes: 40 << 30, GrantedMS: 10_800_000, GrantedBy: grantedByClass,
		MaxMS: 10_800_000, MaxHDRMS: 4_500_000, MaxHiMS: 1_800_000, OutputBytes: media.MaxPutBytes}
	if p.Limits != want {
		t.Fatalf("payload limits %+v, want %+v", p.Limits, want)
	}
	for _, c := range []struct {
		name          string
		width, height int
		transfer, sec string
		want          string
	}{
		{"3 h of 1080p SDR", 1920, 1080, "bt709", "10800.000000", ""},
		{"3 h and 1 ms of 1080p SDR", 1920, 1080, "bt709", "10800.001000", media.CodeSourceTooLong},
		{"3 h of portrait 720p", 720, 1280, "", "10800.000000", ""},
		{"3 h and 1 ms of portrait 720p", 720, 1280, "", "10800.001000", media.CodeSourceTooLong},
		{"76 min of 1080p SDR", 1920, 1080, "bt709", "4560.000000", ""},
		{"75 min of 1080p HLG", 1920, 1080, "arib-std-b67", "4500.000000", ""},
		{"75 min and 1 ms of 1080p HLG", 1920, 1080, "arib-std-b67", "4500.001000", media.CodeSourceTooLong},
		{"75 min and 1 ms of 1080p PQ", 1080, 1920, "smpte2084", "4500.001000", media.CodeSourceTooLong},
		{"30 min of 4K", 3840, 2160, "bt709", "1800.000000", ""},
		{"30 min and 1 ms of 4K", 3840, 2160, "bt709", "1800.001000", media.CodeSourceTooLong},
		{"30 min and 1 ms of 1440p", 2560, 1440, "", "1800.001000", media.CodeSourceTooLong},
	} {
		probe := fmt.Sprintf(`{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":%d,"height":%d,`+
			`"avg_frame_rate":"30/1","r_frame_rate":"30/1","color_transfer":%q}],"format":{"duration":%q}}`, c.width, c.height, c.transfer, c.sec)
		res, refused := mediahandler.ProbeFailure(r.Execution, video, p.Limits, []byte(probe))
		switch {
		case c.want == "" && refused:
			t.Errorf("%s: refused %s, want it to convert", c.name, res.Error)
		case c.want != "" && (!refused || res.Error != c.want):
			t.Errorf("%s: refused %v with %q, want %s", c.name, refused, res.Error, c.want)
		}
	}
	h.now = h.now.Add(32 * time.Minute)
	h.codecSucceedsAt(r, (3 * time.Hour).Milliseconds(), 1920, 1080)
	h.finish(task, media.ExitDone)
	h.track()
	got := h.row(j)
	if got.State != stateDone || got.SourceMS != 10_800_000 || got.WeightTenths != 10 {
		t.Fatalf("done row: %s source %d ms weight %d", got.State, got.SourceMS, got.WeightTenths)
	}
	if m, err := h.jobs.ChargedMinutes(tctx, "acct1", h.now); err != nil || m != 180 {
		t.Fatalf("charged %d minutes, want 180 (%v)", m, err)
	}
}

// TestThreeHourGrantFitsTwiceTheAllowance (spec §7.3, §11 A7 and A9): a
// long video reserves at weight 2, so 3 hours need 360 allowance minutes
// free. An account with a limit of 180 (R = 360) is granted the full 3
// hours with a reservation of exactly twice its limit, and nothing else of
// its fits until that settles; at 179 (R = 358) the allowance grants 179
// minutes, and the codec answers allowance_exceeded for 3 hours of SDR.
// A 3-hour done job charges 180 minutes, under the door's 402 at twice
// 180.
func TestThreeHourGrantFitsTwiceTheAllowance(t *testing.T) {
	h := newHarness(t, "account_long=2,long=4", map[string]int64{"acct1": 180, "acct2": 179})
	a := h.submit("acct1", "shop", "uploads/stream-1.mp4", video, media.ClassLong, 3<<30)
	ra, task := h.run(a)
	if ra.GrantedS != 10800 || ra.DeadlineS != 3000 {
		t.Fatalf("limit 180: granted %d s, deadline %d s; want 10800 and 3000", ra.GrantedS, ra.DeadlineS)
	}
	if u := h.usage("acct1", h.now); u.Charged+u.Reserved != 2*180*unitsPerMinute {
		t.Fatalf("limit 180: usage %+v, want exactly twice the limit", u)
	}
	b := h.submit("acct1", "shop", "uploads/stream-2.mp4", video, media.ClassLong, 3<<30)
	if h.dispatch(media.ClassLong) != nil || h.row(b).State != stateQueued {
		t.Fatal("a second long video dispatched with R = 0")
	}
	h.now = h.now.Add(32 * time.Minute)
	h.codecSucceedsAt(ra, (3 * time.Hour).Milliseconds(), 1920, 1080)
	h.finish(task, media.ExitDone)
	h.track()
	if m, err := h.jobs.ChargedMinutes(tctx, "acct1", h.now); err != nil || m != 180 || m/2 >= 180 {
		t.Fatalf("limit 180: charged %d minutes, want 180, under the 402 at 360 (%v)", m, err)
	}

	c := h.submit("acct2", "shop", "uploads/stream-3.mp4", video, media.ClassLong, 3<<30)
	rc, _ := h.run(c)
	if rc.GrantedS != 179*60 || rc.DeadlineS != 3000 {
		t.Fatalf("limit 179: granted %d s, deadline %d s; want 10740 and 3000", rc.GrantedS, rc.DeadlineS)
	}
	var p media.Payload
	if req := h.eng.Requests(rc.Execution); len(req) != 1 || json.Unmarshal(req[0].Payload, &p) != nil ||
		p.Limits.GrantedMS != 179*60000 || p.Limits.GrantedBy != grantedByAllowance || p.Limits.MaxMS != 10_800_000 {
		t.Fatalf("limit 179: payload limits %+v", p.Limits)
	}
	probe := []byte(`{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080,` +
		`"avg_frame_rate":"30/1","r_frame_rate":"30/1"}],"format":{"duration":"10800.000000"}}`)
	if res, refused := mediahandler.ProbeFailure(rc.Execution, video, p.Limits, probe); !refused || res.Error != media.CodeAllowanceExceeded {
		t.Fatalf("limit 179, 3 h of SDR: refused %v with %q, want allowance_exceeded", refused, res.Error)
	}
}
