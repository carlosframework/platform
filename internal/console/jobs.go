package console

import (
	"context"
	"fmt"
	"log"
	"maps"
	"math"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/perf"
)

// The background job registry: every claim worker (claim_workers.go) wraps
// each run of its pass in Server.jobs.Run, so the operator pages can say
// which jobs ran, when, and whether the last run failed. It lives in memory
// only (spec 3.4: one console process; after a restart a job is Not run yet
// until its next run). A pass that logs a failure and steps over it calls
// jobFailed beside the log line, so a run that "succeeded" while it
// swallowed an error still shows as Failed.
//
// Each run also carries a perf.Counter on its context: the S3 and box
// requests the pass makes through the console's timed clients are charged
// to the job (perf.TimeDoer), counted since the console started and per
// finished run, rather than to the recorder's unattributed background
// count.

// JobState is a job's last outcome.
type JobState int

const (
	JobNotRun JobState = iota
	JobOK
	JobFailed
)

// JobSkip is why a job's last check did not run its pass.
type JobSkip int

const (
	JobSkipNone    JobSkip = iota
	JobSkipWaiting         // a switch the job needs is off
	JobSkipIdle            // it looked and had nothing to do
)

// JobStatus is one job as the registry last saw it. LastRan is when the
// last run finished; Err is that run's error, "" when it succeeded. Note is
// what a run that succeeded still had to say (jobNoteOn): a condition the
// job works around rather than a failure of it.
//
// Runs is how many runs have finished since the console started. Calls is
// every outbound request the job's runs made since then, by span name
// ("s3", "box"), the run in progress and work a run left behind
// included; RunCalls is the finished runs' alone, so RunCalls/Runs is
// the requests per run.
//
// LastChecked is the last Run start or Skipped call. Skip is why the
// last check did not run the pass (cleared by Run), with SkipNote its
// words; neither touches State, Err or LastRan.
type JobStatus struct {
	Name        string
	State       JobState
	LastRan     time.Time
	LastChecked time.Time
	Skip        JobSkip
	SkipNote    string
	Err         string
	Note        string
	Runs        int64
	Calls       map[string]int64
	RunCalls    map[string]int64
}

// jobEntry is one job's record. configured is false once the worker has
// returned without ever running: a worker with nothing to do on this
// deployment (no relay regions, no catalog) is not a job here.
type jobEntry struct {
	configured bool
	running    bool
	started    time.Time
	status     JobStatus
}

// A nil *jobRegistry is usable and records nothing: Run still runs the pass
// with its panic recovery, and declare, exited and Snapshot are no-ops. A
// Server built as a bare &Server{...} (older tests) has no registry, and its
// passes must run exactly as they did before the registry existed.
type jobRegistry struct {
	now  func() time.Time
	mu   sync.Mutex
	jobs map[string]*jobEntry
}

func newJobRegistry(now func() time.Time) *jobRegistry {
	if now == nil {
		now = time.Now
	}
	return &jobRegistry{now: now, jobs: map[string]*jobEntry{}}
}

// entry is name's record, made on first sight. j.mu is held.
func (j *jobRegistry) entry(name string) *jobEntry {
	e, ok := j.jobs[name]
	if !ok {
		e = &jobEntry{configured: true, status: JobStatus{Name: name}}
		j.jobs[name] = e
	}
	return e
}

// declare names a job the console runs; it is Not run yet until its first
// run finishes.
func (j *jobRegistry) declare(name string) {
	if j == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.entry(name)
}

// exited records that name's worker returned. A job that never recorded a
// run is marked not configured and drops out of Snapshot; one that ran
// keeps its last outcome.
func (j *jobRegistry) exited(name string) {
	if j == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	e, ok := j.jobs[name]
	if !ok {
		return
	}
	e.running = false
	if e.status.State == JobNotRun && e.status.Skip == JobSkipNone {
		e.configured = false
	}
}

// Skipped records that name looked and did not run its pass: waiting on a
// switch, or idle with nothing to do. It never touches State, Err or
// LastRan, so a job that last failed stays Failed. A nil registry ignores it.
func (j *jobRegistry) Skipped(name string, why JobSkip, note string) {
	if j == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	e := j.entry(name)
	e.configured = true
	e.status.LastChecked = j.now()
	e.status.Skip = why
	e.status.SkipNote = note
}

// jobRun is the handle one run carries on its context, where jobFailed
// finds it, and the perf.Counter its outbound requests are charged to. A
// pass may fan out (the mail push sends per app in parallel), hence the
// lock.
type jobRun struct {
	mu   sync.Mutex
	err  error
	note []string

	reg  *jobRegistry
	name string
	// calls is this run's requests, until finished is set; a request
	// after that (work the run detached) counts in the job's total only.
	calls    map[string]int64
	finished bool
}

// CountCall charges one outbound request to the run's job: to the job's
// total at once, so the operator pages see a long run's requests as it
// makes them, and to the run's own count until the run has finished.
func (r *jobRun) CountCall(name string) {
	r.reg.mu.Lock()
	e := r.reg.entry(r.name)
	if e.status.Calls == nil {
		e.status.Calls = map[string]int64{}
	}
	e.status.Calls[name]++
	r.reg.mu.Unlock()
	r.mu.Lock()
	if !r.finished {
		if r.calls == nil {
			r.calls = map[string]int64{}
		}
		r.calls[name]++
	}
	r.mu.Unlock()
}

type jobRunKey struct{}

// Run runs one pass of the job name: it records the start, runs pass with a
// run handle on ctx, and records the finish with pass's error, else the
// first error jobFailed recorded during the run. It returns pass's own
// error, so the worker's loop logs exactly what it logged before; the
// failures jobFailed recorded were logged where they happened.
//
// An undeclared name is recorded too: a typo must never panic, since a
// panic in a pass goroutine would take the console down
// (TestEveryWorkerReportsItsRuns keeps the names right). A pass that panics
// is recovered here: the panic is logged with its stack, the run is Failed
// with "panic: <value>" and that error is returned, so the worker carries on
// to its next run and the console keeps serving. On a nil registry the pass
// runs the same way, recovered, and nothing is recorded.
func (j *jobRegistry) Run(ctx context.Context, name string, pass func(context.Context) error) error {
	if j == nil {
		return runRecovered(ctx, name, pass)
	}
	j.mu.Lock()
	e := j.entry(name)
	e.configured = true
	e.running = true
	e.started = j.now()
	e.status.LastChecked = e.started
	j.mu.Unlock()

	run := &jobRun{reg: j, name: name}
	runCtx := perf.WithCounter(context.WithValue(ctx, jobRunKey{}, run), run)
	err := runRecovered(runCtx, name, pass)

	run.mu.Lock()
	recorded := err
	if recorded == nil {
		recorded = run.err
	}
	run.finished = true
	calls := run.calls
	note := strings.Join(run.note, "; ")
	run.mu.Unlock()
	j.mu.Lock()
	e = j.entry(name)
	e.configured = true
	e.running = false
	e.status.Runs++
	for k, n := range calls {
		if e.status.RunCalls == nil {
			e.status.RunCalls = map[string]int64{}
		}
		e.status.RunCalls[k] += n
	}
	e.status.LastRan = j.now()
	e.status.Skip, e.status.SkipNote = JobSkipNone, ""
	e.status.Note = note
	if recorded != nil {
		e.status.State = JobFailed
		e.status.Err = recorded.Error()
	} else {
		e.status.State = JobOK
		e.status.Err = ""
	}
	j.mu.Unlock()
	return err
}

// runRecovered runs pass, turning a panic into an error.
func runRecovered(ctx context.Context, name string, pass func(context.Context) error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			log.Printf("console: job %s: panic: %v\n%s", name, p, debug.Stack())
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return pass(ctx)
}

// jobFailed records err on the run ctx carries, if it is the run's first
// failure. It is a no-op with no run on ctx (a door calling a pass's helper
// directly) or a nil error.
func jobFailed(ctx context.Context, err error) {
	if err == nil || ctx == nil {
		return
	}
	run, ok := ctx.Value(jobRunKey{}).(*jobRun)
	if !ok || run == nil {
		return
	}
	run.mu.Lock()
	if run.err == nil {
		run.err = err
	}
	run.mu.Unlock()
}

// jobPart runs part, one part of a run, and returns the first failure
// jobFailed recorded in it (nil for none), whether or not ctx carries a
// run. The failure and any notes are the run's too, as they would be had
// part been called directly. Requests are charged as before: the counter is
// carried apart from the run.
func jobPart(ctx context.Context, part func(context.Context)) error {
	run := &jobRun{}
	part(context.WithValue(ctx, jobRunKey{}, run))
	run.mu.Lock()
	defer run.mu.Unlock()
	for _, note := range run.note {
		jobNoteOn(ctx, note)
	}
	jobFailed(ctx, run.err)
	return run.err
}

// jobNoteOn adds note to the run ctx carries: shown with a run that
// succeeded, for a condition the pass works around and reports elsewhere
// (the alert engine's unusable seal key, which seal_key alerts on). A no-op
// with no run on ctx.
func jobNoteOn(ctx context.Context, note string) {
	if note == "" || ctx == nil {
		return
	}
	run, ok := ctx.Value(jobRunKey{}).(*jobRun)
	if !ok || run == nil {
		return
	}
	run.mu.Lock()
	run.note = append(run.note, note)
	run.mu.Unlock()
}

// Snapshot is every configured job, sorted by name.
// A nil registry has none.
func (j *jobRegistry) Snapshot() []JobStatus {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make([]JobStatus, 0, len(j.jobs))
	for _, e := range j.jobs {
		if e.configured {
			st := e.status
			st.Calls, st.RunCalls = maps.Clone(st.Calls), maps.Clone(st.RunCalls)
			out = append(out, st)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// jobLabels names each worker on the operator pages (copy record OPS-83 to
// OPS-102 and OPS-149 to OPS-153), keyed by its claim worker name.
var jobLabels = map[string]string{
	"StartHostReports":              "Host reports",
	"StartAlertEngine":              "Alert checks",
	"StartGeoipJobs":                "Location data",
	"PublishMovesConsole":           "Move records",
	"StartClaimRecoveryPass":        "Claim recovery",
	"StartEconomicsPass":            "Economics",
	"StartInfraPass":                "Architecture",
	"StartScanPass":                 "Virus scan",
	"StartScanDrain":                "Scan queue",
	"StartMediaPass":                mediaCopy["jobs.label.media_pass"],
	"StartExpiryPass":               "Temporary app expiry",
	"StartPlanLimitsPass":           "Plan limits",
	"StartPlanGracePass":            "Plan grace",
	"StartOperatorEmails":           operatorCopy["job.emails"],
	"PublishPlansMarker":            "Plan switch for boxes",
	"StartRunSweep":                 "Run cleanup",
	"StartSeedsPass":                "Seed cleanup",
	"StartRelay":                    "Connection relay",
	"StartMailEventPush":            "Email events",
	"StartDoorKeyResign":            "Door keys",
	"ReportApexSquats":              "Apex names",
	"LogPlacementDiscrepancies":     "Placement",
	"StartBillingSyncPass":          "Billing sync",
	"StartDomainPurchasePass":       "Domain purchases",
	"StartLifetimesCutoverWatch":    "Lifetime switch check",
	"StartLifetimeRecoveryPass":     "Lifetime recovery",
	"StartIncarnationMigrationPass": "Incarnation migration",
	"StartInferencePublisher":       inferenceJobLabel,
	"StartEgressReport":             jobsLabelEgress,
	"FleetRelabel":                  "Fleet box placement",
	"ManagedFleets":                 "Managed fleet provisioning", // COPY
	"ManagedOrphanSweep":            "Managed orphan sweep",       // COPY
	"LinkSync":                      copyLinkJobLabel,
	"SigninAttemptSweep":            "Sign-in attempt cleanup",     // copy id jobs.signin_attempt_sweep
	"SigninRevocationSweep":         "Old member removals cleanup", // copy id jobs.signin_revocation_sweep
	"SigninDrain":                   "Member removals to boxes",    // copy id jobs.signin_drain
	"SigninRenew":                   "Member list renewal",         // copy id jobs.signin_renew
	"SigninFinish":                  "Sign-in gate switching",      // copy id jobs.signin_finish
	"IconFinder":                    "App icons",
	// A request job (requestJobs).
	"InstanceUsageRead": "Instance usage reads",
}

// requestJobs are the jobs a door runs per request rather than a worker
// per tick: a read whose fault is filed as the job's failed run, so the
// operator pages show it (instance usage design §8).
// TestEveryWorkerReportsItsRuns holds .jobs.Run names to the claim
// workers and these.
var requestJobs = []string{"InstanceUsageRead"}

// requestJobOn reports whether name's door is served on this console:
// a request job is declared only where it can run.
func requestJobOn(c Config, name string) bool {
	switch name {
	case "InstanceUsageRead":
		return c.InstanceUsage
	}
	return false
}

// The job status words (OPS-80 to OPS-82).
const (
	jobWordOK     = "OK"
	jobWordFailed = "Failed"
	jobWordNotRun = "Not run yet"
	// jobs.word.waiting, jobs.word.idle (copy deck, 2026-12-12).
	jobWordWaiting = "Waiting"
	jobWordIdle    = "Idle"
)

// The notes of a job that did not run (jobs.note.*) and the egress job's
// label (jobs.label.egress).
const (
	jobNoteLifetimesOff = "Waits until lifetimes are switched on."
	jobNoteEgressIdle   = "No outbound address permissions to check."
	jobsLabelEgress     = "Outbound address checks"
)

// jobNoteRunes caps a job's note: the first line of a long error is still
// one line in the table.
const jobNoteRunes = 160

// opJobRow is op_jobs's data: one job's label, status pill, last finish,
// its S3 requests since the console started and per finished run, and the
// first line of its last error, or of a successful run's note.
type opJobRow struct {
	Label   string
	Status  opPill
	LastRan time.Time
	// LastChecked is the last run start or skipped check.
	LastChecked time.Time
	S3          int64
	// S3PerRun is the finished runs' S3 requests over their number, to a
	// whole number; "" before the first run finishes.
	S3PerRun string
	Note     string
}

// opJobRows is snap as the jobs table's rows, sorted by label. A name with
// no label (never in production: TestEveryWorkerReportsItsRuns) shows as
// itself.
func opJobRows(snap []JobStatus) []opJobRow {
	rows := make([]opJobRow, 0, len(snap))
	for _, st := range snap {
		label, ok := jobLabels[st.Name]
		if !ok {
			label = st.Name
		}
		row := opJobRow{Label: label, LastRan: st.LastRan, LastChecked: st.LastChecked, S3: st.Calls["s3"]}
		if st.Runs > 0 {
			row.S3PerRun = strconv.FormatInt(int64(math.Round(float64(st.RunCalls["s3"])/float64(st.Runs))), 10)
		}
		switch {
		case st.State == JobFailed:
			row.Status = opPill{Label: jobWordFailed, Tone: "negative"}
			row.Note = jobNote(st.Err)
		case st.Skip == JobSkipWaiting:
			row.Status = opPill{Label: jobWordWaiting, Tone: "neutral"}
			row.Note = jobNote(st.SkipNote)
		case st.Skip == JobSkipIdle:
			row.Status = opPill{Label: jobWordIdle, Tone: "neutral"}
			row.Note = jobNote(st.SkipNote)
		case st.State == JobOK:
			row.Status = opPill{Label: jobWordOK, Tone: "positive"}
			row.Note = jobNote(st.Note)
		default:
			row.Status = opPill{Label: jobWordNotRun, Tone: "neutral"}
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(a, b int) bool { return rows[a].Label < rows[b].Label })
	return rows
}

// jobNote is an error's first line, trimmed, capped at jobNoteRunes runes
// with the last one an ellipsis. The template escapes it.
func jobNote(err string) string {
	line, _, _ := strings.Cut(err, "\n")
	line = strings.TrimSpace(line)
	r := []rune(line)
	if len(r) > jobNoteRunes {
		line = string(r[:jobNoteRunes-1]) + "…"
	}
	return line
}
