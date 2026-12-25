package mediajobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"net/url"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/media/mediatest"
	mj "github.com/carlosframework/platform/internal/mediajobs"
)

// The world of one seed: the real job table (internal/mediajobs) over an
// in-memory SQLite database, the engine and grants fakes, a fake store
// guard with a real mutex per app, two accounts of two apps each, and a
// fake clock. Actions (actions_test.go) drive it; check
// (invariants_test.go) evaluates I1 to I10 after every step from raw rows
// and the fakes' records, never through the job table's own queries.

var (
	ctx       = context.Background()
	simStart  = time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	simRegion = "eu-west-1"
	accounts  = []string{"acct1", "acct2"}
	appNames  = []string{"shop", "blog"}
	presets   = []string{media.PresetVideo720p, media.PresetAudioAAC}
	classKeys = []media.ClassKey{
		{Preset: media.PresetVideo720p, Class: media.ClassShort},
		{Preset: media.PresetVideo720p, Class: media.ClassLong},
		{Preset: media.PresetAudioAAC, Class: media.ClassShort},
		{Preset: media.PresetAudioAAC, Class: media.ClassLong},
	}
)

// simSteps is the number of actions one seed takes.
const simSteps = 300

type appRef struct{ Account, App string }

func (a appRef) String() string { return a.Account + "/" + a.App }

// storeRec is one app's store record as the console holds it.
type storeRec struct {
	Exists       bool
	Incarnation  string
	Bucket       string
	WritesDenied bool
}

// storeGuard is the fake mediajobs.StoreGuard: one real mutex per app and
// the store records. A Lock of an app whose lock is already held is a
// MODEL violation (every step runs on one goroutine, so it would
// deadlock), answered with a no-op unlock.
type storeGuard struct {
	w    *world
	mu   map[appRef]*sync.Mutex
	recs map[appRef]*storeRec
	seq  int
}

func (s *storeGuard) Lock(account, app string) func() {
	m := s.mu[appRef{account, app}]
	if m == nil {
		s.w.fail("MODEL", "Lock of unknown app %s/%s", account, app)
		return func() {}
	}
	if !m.TryLock() {
		s.w.fail("MODEL", "the store walk lock of %s/%s is taken while held (a deadlock in production)", account, app)
		return func() {}
	}
	return m.Unlock
}

func (s *storeGuard) Current(_ context.Context, account, app string) (mj.StoreFacts, error) {
	r := s.recs[appRef{account, app}]
	if r == nil || !r.Exists {
		return mj.StoreFacts{}, nil
	}
	return mj.StoreFacts{Exists: true, Incarnation: r.Incarnation, Bucket: r.Bucket, Region: simRegion, WritesDenied: r.WritesDenied}, nil
}

// newIncarnation mints a deterministic 32-hex incarnation.
func (s *storeGuard) newIncarnation() string {
	s.seq++
	return fmt.Sprintf("%032x", s.seq)
}

// runRecord is one Run the job table made.
type runRecord struct {
	Execution     string
	Class         media.ClassKey
	At            time.Time
	Misconfigured string // the check the class's revision failed at Run time; "" when sound
	Rejected      bool
	Ambiguous     bool
	Checked       bool
}

// recEngine passes every call to the fake engine and records each Run.
type recEngine struct {
	w *world
	f *mediatest.FakeEngine
}

func (e *recEngine) Run(c context.Context, req media.RunRequest) (string, error) {
	rr := runRecord{Execution: req.Execution, Class: req.Class, At: e.w.now}
	var mis *media.Misconfigured
	if err := e.f.CheckRevision(c, req.Class); errors.As(err, &mis) {
		rr.Misconfigured = mis.Check
	}
	arn, err := e.f.Run(c, req)
	var rej *media.Rejected
	switch {
	case errors.As(err, &rej):
		rr.Rejected = true
	case err != nil:
		rr.Ambiguous = true
	}
	// Whatever it answered, a Run not definitively rejected may have made
	// a task, now or later (I9).
	if !rr.Rejected {
		e.w.mayExist[req.Execution] = true
	}
	if arn != "" {
		e.w.observed[req.Execution] = true
	}
	e.w.runs = append(e.w.runs, rr)
	return arn, err
}

func (e *recEngine) Describe(c context.Context, arns []string) ([]media.Task, []string, error) {
	return e.f.Describe(c, arns)
}

// ListByStartedBy records what recovery was shown: a task found is
// observed (I3); an empty answer while the execution has a task the lists
// hide, or one an ambiguous Run has still to create, is the read that
// eventual consistency makes misleading.
func (e *recEngine) ListByStartedBy(c context.Context, x string) (media.Task, bool, error) {
	t, found, err := e.f.ListByStartedBy(c, x)
	switch {
	case err != nil:
	case found:
		e.w.observed[x] = true
	case e.f.Hidden(x):
		e.w.events["list-empty-task-hidden"]++
	}
	return t, found, err
}

func (e *recEngine) Stop(c context.Context, arn, reason string) error {
	return e.f.Stop(c, arn, reason)
}

func (e *recEngine) CheckRevision(c context.Context, k media.ClassKey) error {
	return e.f.CheckRevision(c, k)
}

// heldLaunch is a dispatched row waiting for Launch, when it was
// dispatched, and the execution dispatch gave its row.
type heldLaunch struct {
	l         *mj.Launch
	at        time.Time
	execution string
}

// grantRecord is one Grant the job table minted.
type grantRecord struct {
	Execution string
	At        time.Time
	Checked   bool
}

// recGrants passes every call to the fake grants and records each Grant.
type recGrants struct {
	*mediatest.FakeGrants
	w *world
}

// Grant fails at once on a context already ended, as an SDK call does;
// after a grant it runs cancelAfterGrant, once, when set (a shutdown
// between the grant and RunTask).
func (g *recGrants) Grant(c context.Context, r media.GrantRequest) (media.Transfers, time.Time, error) {
	if err := c.Err(); err != nil {
		return media.Transfers{}, time.Time{}, err
	}
	tr, exp, err := g.FakeGrants.Grant(c, r)
	if err == nil {
		g.w.grantLog = append(g.w.grantLog, grantRecord{Execution: r.Execution, At: g.w.now})
		g.w.transfers[r.Execution] = tr
		var keys []string
		for _, o := range r.Outputs {
			keys = append(keys, r.Bucket+"/"+r.OutputPrefix+o.Name)
		}
		g.w.outputsOf[r.Execution] = keys
	}
	if cancel := g.w.cancelAfterGrant; cancel != nil {
		g.w.cancelAfterGrant = nil
		cancel()
	}
	return tr, exp, err
}

// ReadResult notes each result the job table read whole (the settlement
// that follows takes its weight from it, spec §11 A7) and, when the world
// asks, retires the execution's app right after the read, before the
// settlement commits.
func (g *recGrants) ReadResult(c context.Context, execution string) ([]byte, error) {
	b, err := g.FakeGrants.ReadResult(c, execution)
	if err == nil {
		g.w.readNow[execution] = true
	}
	if g.w.retireOnRead != "" && g.w.retireOnRead == execution {
		g.w.retireOnRead = ""
		for _, r := range g.w.readRows() {
			if r.Execution == execution {
				if _, rerr := g.w.jobs.Retire(c, mj.Scope{Account: r.Account, App: r.App}, g.w.now); rerr != nil {
					g.w.fail("MODEL", "retire on read: %v", rerr)
				}
			}
		}
	}
	return b, err
}

// DeleteResult notes each result object the job table's cleanup deleted
// (R1).
func (g *recGrants) DeleteResult(c context.Context, execution string) error {
	err := g.FakeGrants.DeleteResult(c, execution)
	if err == nil {
		g.w.cleanedResults[execution] = true
	}
	return err
}

// DeleteOutputs notes each output the job table's cleanup deleted (R1).
func (g *recGrants) DeleteOutputs(c context.Context, bucket string, keys []string) error {
	err := g.FakeGrants.DeleteOutputs(c, bucket, keys)
	if err == nil {
		for _, k := range keys {
			g.w.cleanedOutputs[bucket+"/"+k] = true
		}
	}
	return err
}

// destroyEvent is a store destroy (or app purge) the world carried out:
// Live is the store's rows with task_stopped 0 at that moment.
type destroyEvent struct {
	App         appRef
	Incarnation string
	Live        int
}

type world struct {
	seed    int64
	rng     *rand.Rand
	verbose bool
	step    int
	now     time.Time

	db        *sql.DB
	engine    *mediatest.FakeEngine
	rec       *recEngine
	grants    *mediatest.FakeGrants
	stores    *storeGuard
	limits    media.Limits
	allowance map[string]int64
	jobs      *mj.Jobs
	held      []heldLaunch

	cancelAfterGrant context.CancelFunc // recGrants runs it after the next grant

	apps    []appRef
	keys    map[appRef][]string
	purging map[appRef]bool

	runs     []runRecord
	grantLog []grantRecord
	// transfers are each granted execution's transfers, as its task's
	// overrides carry them: anyone who may describe the task can read
	// them, so the leaked-put action uses them (drills F1).
	transfers      map[string]media.Transfers
	outputsOf      map[string][]string // each granted execution's outputs, "bucket/key", kept whatever becomes of its row
	cleanedResults map[string]bool     // executions whose result object the job table's cleanup deleted
	cleanedOutputs map[string]bool     // "bucket/key" of each output the job table's cleanup deleted
	recGrants      *recGrants
	mayExist       map[string]bool // executions with a Run not definitively rejected: a task may exist, or appear later
	wrote          map[string]bool // executions whose codec wrote its outputs and success result (create-only, so once)
	observed       map[string]bool // executions whose task the job table was shown: an ARN from Run, or ListByStartedBy found it
	reported       map[string]bool // executions whose codec wrote a result that parses, with source facts
	hi             map[string]bool // of those, the ones whose facts are above 1080p (spec §11 A7)
	readNow        map[string]bool // executions whose result the job table read since the last check
	readAtEnd      map[string]bool // executions whose row settled, or became done before it settled, in a check step whose reads included its result

	retireOnRead string                // recGrants retires this execution's app once its result has been read (a teardown racing the settlement)
	ecs          map[string]media.Task // the last record ECS showed for each execution, kept after it expires
	prev         map[string]row        // the rows at the last check, by rowKey
	destroyed    []destroyEvent

	trace      []string
	violations []string
	stats      map[string]int
	done       map[string]int
	events     map[string]int
}

// newWorld builds seed's world: allowances drawn from {0, 20, 30, 600}
// minutes, default limits.
func newWorld(seed int64, verbose bool) *world {
	rng := rand.New(rand.NewSource(seed))
	allow := map[string]int64{}
	for _, a := range accounts {
		allow[a] = []int64{0, 20, 30, 600}[rng.Intn(4)]
	}
	return buildWorld(seed, rng, verbose, media.DefaultLimits(), allow)
}

func buildWorld(seed int64, rng *rand.Rand, verbose bool, limits media.Limits, allow map[string]int64) *world {
	w := &world{
		seed: seed, rng: rng, verbose: verbose, now: simStart,
		limits: limits, allowance: allow,
		keys: map[appRef][]string{}, purging: map[appRef]bool{},
		mayExist: map[string]bool{}, wrote: map[string]bool{}, observed: map[string]bool{}, reported: map[string]bool{}, hi: map[string]bool{},
		readNow: map[string]bool{}, readAtEnd: map[string]bool{},
		ecs: map[string]media.Task{}, prev: map[string]row{},
		transfers: map[string]media.Transfers{}, outputsOf: map[string][]string{}, cleanedResults: map[string]bool{}, cleanedOutputs: map[string]bool{},
		stats: map[string]int{}, done: map[string]int{}, events: map[string]int{},
	}
	db, err := sql.Open("sqlite", fmt.Sprintf("file:mediasim%d?mode=memory&cache=shared", seed))
	if err != nil {
		panic(err)
	}
	db.SetMaxOpenConns(1)
	// A shared-cache memory database outlives this handle while another is
	// open on the same name; start from an empty table every time.
	if _, err := db.Exec(`DROP TABLE IF EXISTS media_jobs`); err != nil {
		panic(err)
	}
	for _, stmt := range mj.Schema {
		if _, err := db.Exec(stmt); err != nil {
			panic(fmt.Sprintf("schema: %v", err))
		}
	}
	w.db = db
	clock := func() time.Time { return w.now }
	w.engine = mediatest.NewFakeEngine(clock)
	w.rec = &recEngine{w: w, f: w.engine}
	w.grants = mediatest.NewFakeGrants(clock)
	w.recGrants = &recGrants{FakeGrants: w.grants, w: w}
	w.stores = &storeGuard{w: w, mu: map[appRef]*sync.Mutex{}, recs: map[appRef]*storeRec{}}
	for _, a := range accounts {
		for _, n := range appNames {
			ref := appRef{a, n}
			w.apps = append(w.apps, ref)
			w.stores.mu[ref] = &sync.Mutex{}
			w.stores.recs[ref] = &storeRec{Exists: true, Incarnation: w.stores.newIncarnation(), Bucket: "carlos-" + a + "-" + n}
			for i := 1; i <= 6; i++ {
				key := fmt.Sprintf("uploads/clip-%d.mov", i)
				if i%3 == 0 {
					key = fmt.Sprintf("uploads/voice %d.webm", i)
				}
				w.keys[ref] = append(w.keys[ref], key)
				w.putObject(ref, key, w.randSize())
			}
		}
	}
	w.restart()
	return w
}

// close releases the world's database.
func (w *world) close() { w.db.Close() }

// restart is a console restart: held launches are lost and a new Jobs is
// built on the same database.
func (w *world) restart() {
	w.held = nil
	w.jobs = mj.New(w.db, mj.Deps{
		Engine: w.rec,
		Grants: w.recGrants,
		Stores: w.stores,
		Allowance: func(_ context.Context, account string) (int64, error) {
			return w.allowance[account], nil
		},
		Limits: w.limits,
		Logf:   w.jobLog,
	})
}

// jobLog is the job table's log: in the trace when the world is verbose
// (MEDIASIM_SEED and the witnesses), else dropped.
func (w *world) jobLog(format string, args ...any) {
	if w.verbose {
		w.logf("  job table: "+format, args...)
	}
}

// randSize is a source size from 1 KiB to 50 GiB, log-uniform.
func (w *world) randSize() int64 {
	return int64(math.Exp2(10 + w.rng.Float64()*(math.Log2(50<<30)-10)))
}

func (w *world) randHex(n int) string {
	const digits = "0123456789abcdef"
	b := make([]byte, n)
	for i := range b {
		b[i] = digits[w.rng.Intn(16)]
	}
	return string(b)
}

// putObject writes (or overwrites, with a new ETag) a source object.
func (w *world) putObject(ref appRef, key string, size int64) {
	rec := w.stores.recs[ref]
	etag := w.randHex(32)
	if w.rng.Intn(4) == 0 {
		etag += fmt.Sprintf("-%d", 1+w.rng.Intn(20))
	}
	w.grants.Objects[rec.Bucket+"/"+key] = mediatest.Object{Size: size, ETag: etag}
}

func (w *world) logf(format string, args ...any) {
	line := fmt.Sprintf("%04d %s ", w.step, w.now.Format("01-02T15:04:05")) + fmt.Sprintf(format, args...)
	w.trace = append(w.trace, line)
}

// fail records a violation of invariant inv, once per invariant id.
func (w *world) fail(inv, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	w.logf("VIOLATION %s: %s", inv, msg)
	for _, v := range w.violations {
		if invariantOf(v) == inv {
			return
		}
	}
	w.violations = append(w.violations, inv+": "+msg)
}

// invariantOf is the invariant id a violation was recorded under.
func invariantOf(violation string) string {
	if i := strings.Index(violation, ": "); i >= 0 {
		return violation[:i]
	}
	return violation
}

// lastRequest is the latest Run request of execution.
func (w *world) lastRequest(execution string) (media.RunRequest, media.Payload, bool) {
	reqs := w.engine.Requests(execution)
	if len(reqs) == 0 {
		return media.RunRequest{}, media.Payload{}, false
	}
	req := reqs[len(reqs)-1]
	var p media.Payload
	if err := json.Unmarshal(req.Payload, &p); err != nil {
		w.fail("MODEL", "execution's payload does not decode: %v", err)
		return req, p, false
	}
	return req, p, true
}

// outputKeys resolves the payload's output prefix to bucket and key
// prefix, as S3 would.
func outputKeys(p media.Payload) (bucket, prefix string, err error) {
	u, err := url.Parse(p.Transfers.OutPrefix)
	if err != nil {
		return "", "", err
	}
	bucket, ok := strings.CutSuffix(u.Host, ".s3.test")
	if !ok {
		return "", "", fmt.Errorf("output prefix host %q", u.Host)
	}
	prefix, err = url.PathUnescape(strings.TrimPrefix(u.EscapedPath(), "/"))
	return bucket, prefix, err
}

// codecSucceeds plays the codec's success: the three outputs uploaded
// under the payload's prefix and the result object written. pad makes the
// result that many bytes longer (over 64 KiB is refused at ReadResult). A
// video source is 1920x1080 SDR.
func (w *world) codecSucceeds(execution string, durationMS int64, pad int) bool {
	return w.codecSucceedsAs(execution, durationMS, pad, sourcePicture{1920, 1080, false})
}

// sourcePicture is a video source's stored size and transfer, as a
// result's facts report them.
type sourcePicture struct {
	Width, Height int
	HDR           bool
}

// pictures are the video sources the sweep's codec reports: 1080p either
// way up, HDR or not, and 4K either way up (spec §11 A7: above 1080p
// counts twice). A short-class row reporting 4K is a codec that ignored
// its payload's Above1080pNeedsLong: the charge must still not pass the
// row's reservation.
var pictures = []sourcePicture{
	{1920, 1080, false}, {1080, 1920, true}, {1280, 720, false},
	{3840, 2160, true}, {2160, 3840, false}, {2560, 1440, false},
}

// recordFacts notes what a result the job table will parse says of its
// source: whether it has facts, and whether they are above 1080p.
func (w *world) recordFacts(execution, preset string, pic *sourcePicture) {
	w.reported[execution] = pic != nil
	w.hi[execution] = pic != nil && preset == media.PresetVideo720p && media.Above1080p(pic.Width, pic.Height)
}

// codecSucceedsAs is codecSucceeds for a video source of pic.
func (w *world) codecSucceedsAs(execution string, durationMS int64, pad int, pic sourcePicture) bool {
	_, p, ok := w.lastRequest(execution)
	if !ok {
		return false
	}
	bucket, prefix, err := outputKeys(p)
	if err != nil {
		w.fail("MODEL", "payload output prefix: %v", err)
		return false
	}
	res := media.Result{
		V: media.ResultVersion, Execution: execution,
		Source: &media.SourceFacts{DurationMS: durationMS},
		FFmpeg: "7.1.1" + strings.Repeat(" ", pad),
	}
	if p.Preset == media.PresetVideo720p {
		res.Source.Width, res.Source.Height, res.Source.HDR = pic.Width, pic.Height, pic.HDR
		res.Source.VideoCodec, res.Source.AudioCodec = "h264", "aac"
	} else {
		res.Source.AudioCodec = "opus"
	}
	if pad == 0 {
		w.recordFacts(execution, p.Preset, &pic)
	} else {
		w.recordFacts(execution, p.Preset, nil) // refused at ReadResult or ParseResult
	}
	for _, name := range media.OutputNames(p.Preset) {
		size := 1 + int64(w.rng.Intn(1<<20))
		etag := w.randHex(32)
		w.grants.Objects[bucket+"/"+prefix+name] = mediatest.Object{Size: size, ETag: etag}
		res.Outputs = append(res.Outputs, media.OutputFact{Name: name, Bytes: size, ETag: etag, ContentType: media.ContentType(name)})
	}
	b, _ := json.Marshal(res)
	w.grants.Results[execution] = b
	return true
}

// codecFails writes a result object naming a handler error, with the
// probe's facts for a video of pic when pic is not nil (the probe ran).
func (w *world) codecFails(execution, code string, pic *sourcePicture) {
	res := media.Result{V: media.ResultVersion, Execution: execution, Error: code}
	preset := ""
	if _, p, ok := w.lastRequest(execution); ok {
		preset = p.Preset
	}
	if pic != nil {
		res.Source = &media.SourceFacts{DurationMS: 60000, Width: pic.Width, Height: pic.Height, HDR: pic.HDR, VideoCodec: "hevc"}
		if preset != media.PresetVideo720p {
			res.Source = &media.SourceFacts{DurationMS: 60000, AudioCodec: "opus"}
		}
	}
	b, _ := json.Marshal(res)
	w.grants.Results[execution] = b
	w.recordFacts(execution, preset, pic)
}

// tasksBy sorts the fake's tasks into pending, running and stopped.
func (w *world) tasksBy() (pending, running, stopped []media.Task) {
	for _, t := range w.engine.Tasks() {
		switch {
		case t.Stopped:
			stopped = append(stopped, t)
		case t.StartedAt.IsZero():
			pending = append(pending, t)
		default:
			running = append(running, t)
		}
	}
	return
}

// liveRows counts the rows of an app's store incarnation whose task is
// not confirmed stopped, from raw SQL.
func (w *world) liveRows(ref appRef, incarnation string) int {
	var n int
	if err := w.db.QueryRow(`SELECT COUNT(*) FROM media_jobs WHERE account = ? AND app = ? AND incarnation = ? AND task_stopped = 0`, ref.Account, ref.App, incarnation).Scan(&n); err != nil {
		w.fail("MODEL", "count live rows: %v", err)
	}
	return n
}

// shortID is a job id's first eight characters, for the trace.
func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
