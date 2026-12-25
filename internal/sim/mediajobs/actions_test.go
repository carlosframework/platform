package mediajobs

import (
	"context"
	"errors"
	"math"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/media/mediatest"
	mj "github.com/carlosframework/platform/internal/mediajobs"
)

// The actions, verbatim from spec §5.3's list: submit, dispatch, launch
// rejection, an ambiguous launch error, task start failure, task stop, a
// crash after launch with the task finishing before recovery (launch with
// an ambiguous-created script, the task finishing, a restart), task record
// expiry, console restart, cleanup, app purge, store destroy and recreate,
// and two accounts' audio and video jobs dispatched and settled
// concurrently, including runs that end exactly at the deadline and
// inside the stop grace.
//
// Beyond that list (whole-branch review rounds 1 and 2): a console that
// dies between the dispatch commit and RunTask; a launch whose context a
// shutdown cancels; and ECS's eventual consistency, an ambiguous RunTask
// whose task is created after the call returned and tasks absent from
// ECS's lists for a while, read by recovery early in a row's life and at
// its engine_lost bound.
//
// Each run reports whether it did anything; an error from the job table
// that the fakes did not cause is an ERR violation.

type action struct {
	name   string
	weight int
	run    func(*world) bool
}

var actions = []action{
	{"submit", 14, actSubmit},
	{"track", 10, actTrack},
	{"recover", 4, actRecover},
	{"dispatch", 10, actDispatch},
	{"launch", 8, actLaunch},
	{"script-launch", 4, actScript},
	{"start", 8, actStart},
	{"fail-start", 2, actFailStart},
	{"write-result", 8, actWriteResult},
	{"finish-done", 8, actFinishDone},
	{"finish-error", 3, actFinishError},
	{"finish-grant-expired", 2, actFinishGrantExpired},
	{"deadline", 3, actDeadline},
	{"expire", 3, actExpire},
	{"misconfigure", 1, actMisconfigure},
	{"restart", 2, actRestart},
	{"crash-before-launch", 2, actCrashBeforeLaunch},
	{"launch-cancelled", 2, actLaunchCancelled},
	{"hide", 2, actHide},
	{"recover-early", 3, actRecoverEarly},
	{"recover-at-bound", 2, actRecoverAtBound},
	{"cleanup", 4, actCleanup},
	// Beyond the plan's list (spec §11 A8, drills F1): a transfer read
	// from a stopped task's overrides is used after its job settled.
	{"leaked-put", 3, actLeakedPut},
	{"prune", 2, actPrune},
	{"purge", 1, actPurge},
	{"destroy", 1, actDestroy},
	{"recreate", 2, actRecreate},
	{"writes-denied", 2, actWritesDenied},
	{"overwrite", 2, actOverwrite},
	{"advance", 10, actAdvance},
	// Beyond the plan's list: once in a while time jumps past
	// FailedRetention, or Prune would never have a row to delete and I4
	// would hold vacuously.
	{"advance-far", 1, actAdvanceFar},
}

// runSeed plays one seed: simSteps actions, each followed by check.
func runSeed(seed int64, verbose bool) *world {
	w := newWorld(seed, verbose)
	w.logf("seed %d allowances %v", seed, w.allowance)
	check(w)
	for w.step = 1; w.step <= simSteps; w.step++ {
		w.doStep()
	}
	return w
}

func (w *world) doStep() {
	total := 0
	for _, a := range actions {
		total += a.weight
	}
	n := w.rng.Intn(total)
	for _, a := range actions {
		if n < a.weight {
			w.stats[a.name]++
			if a.run(w) {
				w.done[a.name]++
			}
			break
		}
		n -= a.weight
	}
	check(w)
}

// errAccepted reports an error as an ERR violation unless ok says it is
// one the fakes caused.
func (w *world) errAccepted(what string, err error, ok bool) {
	if err == nil {
		return
	}
	if ok {
		w.logf("%s: %v (expected)", what, err)
		return
	}
	w.logf("%s: %v", what, err)
	w.fail("ERR", "%s: %v", what, err)
}

func (w *world) pickApp() appRef { return w.apps[w.rng.Intn(len(w.apps))] }

// actSubmit plays the door: under the store walk lock, the store record,
// writes-denied, the HEAD and the size cap, then Submit.
func actSubmit(w *world) bool {
	ref := w.pickApp()
	key := w.keys[ref][w.rng.Intn(len(w.keys[ref]))]
	preset := presets[w.rng.Intn(len(presets))]
	requested := []string{"", media.ClassShort, media.ClassLong}[w.rng.Intn(3)]
	unlock := w.stores.Lock(ref.Account, ref.App)
	defer unlock()
	cur, _ := w.stores.Current(ctx, ref.Account, ref.App)
	if !cur.Exists {
		w.logf("submit %s %s: no store", ref, key)
		w.events["door-no-store"]++
		return false
	}
	if cur.WritesDenied {
		w.logf("submit %s %s: writes denied", ref, key)
		w.events["door-writes-denied"]++
		return false
	}
	h, err := w.grants.Head(ctx, cur.Bucket, key)
	if err != nil {
		w.logf("submit %s %s: head: %v", ref, key, err)
		return false
	}
	if h.Size == 0 || h.Size > w.limits.MaxBytes(preset) {
		w.logf("submit %s %s %s: %d bytes refused", ref, key, preset, h.Size)
		w.events["door-too-large"]++
		return false
	}
	class := media.PickClass(preset, requested, h.Size)
	job, created, err := w.jobs.Submit(ctx, mj.SubmitRequest{
		Account: ref.Account, App: ref.App, Incarnation: cur.Incarnation, Bucket: cur.Bucket,
		Key: key, ETag: h.ETag, Preset: preset, Class: class, Bytes: h.Size, Now: w.now,
	})
	if errors.Is(err, mj.ErrRetired) {
		w.logf("submit %s %s %s/%s: retired", ref, key, preset, class)
		w.events["door-retired"]++
		return true
	}
	if errors.Is(err, mj.ErrAccountBusy) || errors.Is(err, mj.ErrQueueFull) {
		w.logf("submit %s %s %s/%s: %v", ref, key, preset, class, err)
		return false
	}
	w.errAccepted("submit", err, false)
	if err != nil {
		return false
	}
	w.logf("submit %s %s %s/%s %d bytes: job %s created=%v state=%s", ref, key, preset, class, h.Size, shortID(job.ID), created, job.State)
	if created {
		w.events["submitted"]++
	} else {
		w.events["repeat-submit"]++
	}
	return true
}

func actTrack(w *world) bool {
	err := w.jobs.Track(ctx, w.now)
	w.logf("track: %v", err)
	w.errAccepted("track", err, false)
	return err == nil
}

func actRecover(w *world) bool {
	err := w.jobs.Recover(ctx, w.now)
	w.logf("recover: %v", err)
	w.errAccepted("recover", err, false)
	return err == nil
}

func actDispatch(w *world) bool {
	class := []string{media.ClassShort, media.ClassLong}[w.rng.Intn(2)]
	before := map[string]string{}
	for _, r := range w.readRows() {
		before[r.id()] = r.Execution
	}
	l, err := w.jobs.DispatchNext(ctx, class, w.now)
	var mis *media.Misconfigured
	w.errAccepted("dispatch "+class, err, errors.As(err, &mis))
	if l == nil {
		w.logf("dispatch %s: nothing (%v)", class, err)
		return false
	}
	h := heldLaunch{l: l, at: w.now}
	for _, r := range w.readRows() {
		if r.State == "running" && r.Execution != "" && r.Execution != before[r.id()] {
			h.execution = r.Execution
		}
	}
	w.held = append(w.held, h)
	w.logf("dispatch %s: launch held (%d held)", class, len(w.held))
	w.events["dispatched"]++
	return true
}

// actLaunch launches one held dispatch. An error is accepted only when the
// engine answered this launch's Run ambiguously, or the launch is stale.
//
// The console launches in the pass that dispatched, and the job table's
// cleanup bound (dispatched_at + GrantLifetime + GrantMintSlack) assumes
// the grant is minted within GrantMintSlack of dispatch. A launch older
// than that (a console that stalled between DispatchNext and Launch) is
// still handed to Launch, which must refuse it: no Grant and no Run (I1
// and I5 report a late Run or Grant); the row then settles through the
// ordinary paths.
func actLaunch(w *world) bool {
	if len(w.held) == 0 {
		return false
	}
	i := w.rng.Intn(len(w.held))
	h := w.held[i]
	w.held = append(w.held[:i], w.held[i+1:]...)
	stale := w.now.Sub(h.at) > media.GrantMintSlack
	before := len(w.runs)
	err := w.jobs.Launch(ctx, h.l, w.now)
	ran := len(w.runs) > before
	if stale {
		w.logf("launch: stale, dispatched %s ago: ran=%v err=%v", w.now.Sub(h.at), ran, err)
		w.events["launch-stale"]++
		w.errAccepted("launch", err, errors.Is(err, mj.ErrLaunchStale)) // only the named refusal
		return true
	}
	ambiguous := ran && w.runs[len(w.runs)-1].Ambiguous
	w.errAccepted("launch", err, ambiguous)
	if ran {
		r := w.runs[len(w.runs)-1]
		w.logf("launch %s: rejected=%v ambiguous=%v err=%v", r.Class, r.Rejected, r.Ambiguous, err)
		switch {
		case r.Rejected:
			w.events["launch-rejected"]++
		case r.Ambiguous:
			w.events["launch-ambiguous"]++
		default:
			w.events["launched"]++
		}
	} else {
		w.logf("launch: no Run (%v)", err)
	}
	return true
}

// maxCreateLag and maxListLag bound the fake's eventual consistency: an
// ambiguous RunTask's task is created at most maxCreateLag after the call,
// and absent from ECS's lists at most maxListLag after its creation or a
// hide. Together they stay well inside every row's engine_lost bound
// (over an hour after dispatch), at which the row settles by design (A5).
const (
	maxCreateLag = 10 * time.Minute
	maxListLag   = 20 * time.Minute
)

// actScript scripts the next Run's answer and sets the lags of later
// Runs' tasks: half the time none, else a creation lag up to maxCreateLag
// and a list lag up to maxListLag.
func actScript(w *world) bool {
	o := []mediatest.RunOutcome{mediatest.RunRejectedRetryable, mediatest.RunRejectedFinal, mediatest.RunAmbiguousCreated,
		mediatest.RunAmbiguousNotCreated, mediatest.RunAmbiguousCreatedLate}[w.rng.Intn(5)]
	w.engine.Script(o)
	lag := mediatest.Lag{}
	if w.rng.Intn(2) == 0 {
		lag.Create = time.Duration(1 + w.rng.Int63n(int64(maxCreateLag)))
		lag.Hidden = time.Duration(w.rng.Int63n(int64(maxListLag) + 1))
	}
	w.engine.SetLag(lag)
	w.logf("script next Run: %s, lag %+v", o, lag)
	return true
}

func pickTask(w *world, ts []media.Task) (media.Task, bool) {
	if len(ts) == 0 {
		return media.Task{}, false
	}
	return ts[w.rng.Intn(len(ts))], true
}

func actStart(w *world) bool {
	pending, _, _ := w.tasksBy()
	t, ok := pickTask(w, pending)
	if !ok {
		return false
	}
	if err := w.engine.Start(t.ARN, w.now); err != nil {
		w.fail("MODEL", "start %s: %v", t.ARN, err)
		return false
	}
	w.logf("engine start %s", t.ARN)
	return true
}

func actFailStart(w *world) bool {
	pending, _, _ := w.tasksBy()
	t, ok := pickTask(w, pending)
	if !ok {
		return false
	}
	if err := w.engine.FailStart(t.ARN, w.now); err != nil {
		w.fail("MODEL", "fail start %s: %v", t.ARN, err)
		return false
	}
	w.logf("engine start failure %s", t.ARN)
	w.events["start-failed"]++
	return true
}

// codecWrites plays the codec's last act before it exits: the outputs and
// a success result, once per execution, as its transfers are create-only.
// One in five is hostile, reporting a duration of -1 ms, 0, the grant plus
// 1 ms, math.MaxInt64 or 1 ms; one in eight writes a result over 64 KiB.
func (w *world) codecWrites(t media.Task) bool {
	if w.wrote[t.StartedBy] {
		return true
	}
	_, p, ok := w.lastRequest(t.StartedBy)
	if !ok {
		return false
	}
	granted := p.Limits.GrantedMS
	d := w.rng.Int63n(granted + 1)
	kind := "ok"
	if w.rng.Intn(5) == 0 {
		d = []int64{-1, 0, granted + 1, math.MaxInt64, 1}[w.rng.Intn(5)]
		kind = "hostile"
		w.events["hostile-result"]++
	}
	pad := 0
	if w.rng.Intn(8) == 0 {
		pad = media.MaxResultBytes
		kind += "+oversized"
		w.events["oversized-result"]++
	}
	pic := pictures[w.rng.Intn(len(pictures))]
	if !w.codecSucceedsAs(t.StartedBy, d, pad, pic) {
		return false
	}
	w.wrote[t.StartedBy] = true
	w.logf("codec of %s wrote its result, duration %d ms, %dx%d (%s)", t.ARN, d, pic.Width, pic.Height, kind)
	return true
}

// actWriteResult: the codec has written its outputs and result and its
// task still runs, as ECS shows it for some seconds (spec §11 A11). A
// pending task is started first when none runs. Most times a pass reads
// the result there and then, and what becomes of the task follows, the
// rarer ends drawn here because the other actions seldom reach them: a bad
// exit, a teardown of its app, or a record that expires while the console
// is down. Else the task is left to any later action.
func actWriteResult(w *world) bool {
	pending, running, _ := w.tasksBy()
	var ts []media.Task
	for _, t := range running {
		if !w.wrote[t.StartedBy] {
			ts = append(ts, t)
		}
	}
	t, ok := pickTask(w, ts)
	if !ok {
		if t, ok = pickTask(w, pending); !ok {
			return false
		}
		if err := w.engine.Start(t.ARN, w.now); err != nil {
			w.fail("MODEL", "start %s: %v", t.ARN, err)
			return false
		}
	}
	if !w.codecWrites(t) {
		return false
	}
	if w.rng.Intn(4) == 0 {
		return true
	}
	actTrack(w)
	check(w)
	switch w.rng.Intn(6) {
	case 0:
		w.finishTask(t, media.ExitFailed)
	case 1:
		for _, r := range w.readRows() {
			if r.Execution == t.StartedBy {
				w.teardown("destroy", r.app())
			}
		}
	case 2:
		w.finishTask(t, media.ExitDone)
		check(w) // the checker sees the stop; the console, down, does not
		for _, r := range w.readRows() {
			if at := lostBound(r); r.Execution == t.StartedBy && at.After(w.now) {
				w.now = at.Add(time.Second)
			}
		}
		if err := w.engine.Expire(t.ARN); err != nil {
			w.fail("MODEL", "expire %s: %v", t.ARN, err)
		}
		w.events["expired"]++
		w.logf("engine record of %s expired unseen", t.ARN)
	}
	return true
}

// finishTask ends a running task's codec with exit.
func (w *world) finishTask(t media.Task, exit int) {
	if err := w.engine.Finish(t.ARN, w.now, exit); err != nil {
		w.fail("MODEL", "finish %s: %v", t.ARN, err)
		return
	}
	w.logf("engine finish %s exit %d after its result", t.ARN, exit)
}

// actFinishDone: codec exit 0, its outputs and result written now unless
// they already were.
func actFinishDone(w *world) bool {
	_, running, _ := w.tasksBy()
	t, ok := pickTask(w, running)
	if !ok || !w.codecWrites(t) {
		return false
	}
	if err := w.engine.Finish(t.ARN, w.now, media.ExitDone); err != nil {
		w.fail("MODEL", "finish %s: %v", t.ARN, err)
		return false
	}
	w.logf("engine finish %s exit 0", t.ARN)
	return true
}

// actFinishError: codec exit 1 with a result naming a handler error, or,
// when it had already written its success, with that result left as it is.
func actFinishError(w *world) bool {
	_, running, _ := w.tasksBy()
	t, ok := pickTask(w, running)
	if !ok {
		return false
	}
	codes := make([]string, 0, len(media.HandlerCodes))
	for c := range media.HandlerCodes {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	code := codes[w.rng.Intn(len(codes))]
	// Half the failures carry the probe's facts, as a refusal after the
	// probe does.
	var pic *sourcePicture
	if w.rng.Intn(2) == 0 {
		pic = &pictures[w.rng.Intn(len(pictures))]
	}
	if w.wrote[t.StartedBy] {
		code = "after its result"
	} else {
		w.codecFails(t.StartedBy, code, pic)
	}
	if err := w.engine.Finish(t.ARN, w.now, media.ExitFailed); err != nil {
		w.fail("MODEL", "finish %s: %v", t.ARN, err)
		return false
	}
	w.logf("engine finish %s exit 1 %s", t.ARN, code)
	return true
}

func actFinishGrantExpired(w *world) bool {
	_, running, _ := w.tasksBy()
	t, ok := pickTask(w, running)
	if !ok {
		return false
	}
	if err := w.engine.Finish(t.ARN, w.now, media.ExitGrantExpired); err != nil {
		w.fail("MODEL", "finish %s: %v", t.ARN, err)
		return false
	}
	w.logf("engine finish %s exit 75", t.ARN)
	return true
}

// actDeadline: the deadline container ends a running task exactly at its
// deadline, or at a random instant inside the stop grace. The clock moves
// to that instant when it is still ahead.
func actDeadline(w *world) bool {
	_, running, _ := w.tasksBy()
	t, ok := pickTask(w, running)
	if !ok {
		return false
	}
	req, _, ok := w.lastRequest(t.StartedBy)
	if !ok {
		return false
	}
	sleep := media.DeadlineSleep(t.StartedAt, time.Duration(req.DeadlineS)*time.Second, req.GrantExpiry)
	if sleep < 0 {
		sleep = 0
	}
	at := t.StartedAt.Add(sleep)
	kind := "exact"
	if w.rng.Intn(2) == 0 {
		at = at.Add(time.Duration(w.rng.Int63n(int64(media.StopGrace))))
		kind = "inside-grace"
	}
	if at.After(w.now) {
		w.now = at
	}
	if err := w.engine.DeadlineFires(t.ARN, at); err != nil {
		w.fail("MODEL", "deadline %s: %v", t.ARN, err)
		return false
	}
	w.logf("engine deadline %s (%s)", t.ARN, kind)
	w.events["deadline-"+kind]++
	return true
}

func actExpire(w *world) bool {
	_, _, stopped := w.tasksBy()
	var old []media.Task
	for _, t := range stopped {
		if !w.now.Before(t.StoppedAt.Add(media.EngineRecordRetention)) {
			old = append(old, t)
		}
	}
	t, ok := pickTask(w, old)
	if !ok {
		return false
	}
	if err := w.engine.Expire(t.ARN); err != nil {
		w.fail("MODEL", "expire %s: %v", t.ARN, err)
		return false
	}
	w.logf("engine record expired %s", t.ARN)
	w.events["expired"]++
	return true
}

// actMisconfigure gives a class an unsafe revision (or, when it has one,
// sometimes a sound one again), paired with a console restart so queued
// rows meet the unsafe revision with no new POST.
func actMisconfigure(w *world) bool {
	k := classKeys[w.rng.Intn(len(classKeys))]
	check := []string{"depends_on", "stop_timeout", "task_role"}[w.rng.Intn(3)]
	if w.engine.CheckRevision(ctx, k) != nil && w.rng.Intn(2) == 0 {
		check = ""
	}
	w.engine.Misconfigure(k, check)
	w.restart()
	w.logf("misconfigure %s %q, restart", k, check)
	w.events["misconfigured"]++
	return true
}

// actCrashBeforeLaunch dispatches the next row of a class and restarts
// the console before its launch: the row is running with no task, and
// keeps its execution and its place until its engine_lost bound, where it
// settles uncharged, as no task was ever observed (A5).
func actCrashBeforeLaunch(w *world) bool {
	if !actDispatch(w) {
		return false
	}
	w.logf("console restart before the launch (%d held launches lost)", len(w.held))
	w.events["crash-before-launch"]++
	w.restart()
	return true
}

// actLaunchCancelled launches one held dispatch while a shutdown cancels
// its context: before the grant, so the grant fails with the context's
// error, or between the grant and RunTask. Either way Run is never called
// and the row goes back to queued with no strike (P3-4), or fails retired.
func actLaunchCancelled(w *world) bool {
	if len(w.held) == 0 {
		return false
	}
	i := w.rng.Intn(len(w.held))
	h := w.held[i]
	w.held = append(w.held[:i], w.held[i+1:]...)
	before := len(w.runs)
	var prev row
	for _, r := range w.readRows() {
		if r.Execution == h.execution && h.execution != "" {
			prev = r
		}
	}
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	when := "grant"
	if w.rng.Intn(2) == 0 {
		cancel()
	} else {
		when = "before-run"
		w.cancelAfterGrant = cancel
	}
	err := w.jobs.Launch(c, h.l, w.now)
	w.cancelAfterGrant = nil
	stale := w.now.Sub(h.at) > media.GrantMintSlack
	w.errAccepted("cancelled launch", err, stale && errors.Is(err, mj.ErrLaunchStale))
	if len(w.runs) > before {
		w.fail("MODEL", "a launch on a cancelled context called Run")
	}
	for _, r := range w.readRows() {
		if prev.Execution == "" || r.id() != prev.id() || stale {
			continue
		}
		if r.State == "queued" && r.StartFailures != prev.StartFailures {
			w.fail("ERR", "row %s went back to queued from a cancelled launch with start_failures %d, was %d", shortID(r.JobID), r.StartFailures, prev.StartFailures)
		}
	}
	w.logf("launch cancelled (%s): %v", when, err)
	if !stale {
		w.events["launch-cancelled-"+when]++
	}
	return true
}

// waitingRows are the running rows with no ARN: recovery's.
func (w *world) waitingRows() []row {
	var waiting []row
	for _, r := range w.readRows() {
		if r.State == "running" && r.TaskARN == "" && !r.TaskStopped && r.Execution != "" {
			waiting = append(waiting, r)
		}
	}
	return waiting
}

// lostBound is a row's engine_lost bound: dispatched_at + deadline_s +
// stop grace + EngineRecordRetention.
func lostBound(r row) time.Time {
	return time.UnixMilli(r.DispatchedAt).Add(time.Duration(r.DeadlineS)*time.Second + media.StopGrace + media.EngineRecordRetention)
}

// actHide keeps a waiting row's task out of ECS's lists for up to
// maxListLag, as a status change the lists have not caught up with, never
// past a minute before the row's engine_lost bound.
func actHide(w *world) bool {
	waiting := map[string]row{}
	for _, r := range w.waitingRows() {
		waiting[r.Execution] = r
	}
	var ts []media.Task
	for _, t := range w.engine.Tasks() {
		if _, ok := waiting[t.StartedBy]; ok {
			ts = append(ts, t)
		}
	}
	t, ok := pickTask(w, ts)
	if !ok {
		return false
	}
	until := w.now.Add(time.Duration(1 + w.rng.Int63n(int64(maxListLag))))
	if last := lostBound(waiting[t.StartedBy]).Add(-time.Minute); until.After(last) {
		until = last
	}
	if !until.After(w.now) {
		return false
	}
	if err := w.engine.Hide(t.ARN, until); err != nil {
		w.fail("MODEL", "hide %s: %v", t.ARN, err)
		return false
	}
	w.logf("engine lists hide %s until %s", t.ARN, until.Format("01-02T15:04:05"))
	w.events["hidden"]++
	return true
}

// actRecoverEarly picks a waiting row, moves the clock to an instant in
// the first 40 minutes after its dispatch when that is still ahead (where
// round 1's empty-list release acted, and where ECS's lags fall), and
// recovers.
func actRecoverEarly(w *world) bool {
	waiting := w.waitingRows()
	if len(waiting) == 0 {
		return false
	}
	r := waiting[w.rng.Intn(len(waiting))]
	at := time.UnixMilli(r.DispatchedAt).Add(time.Duration(w.rng.Int63n(int64(40*time.Minute) + 1)))
	if at.After(w.now) {
		w.now = at
	}
	err := w.jobs.Recover(ctx, w.now)
	w.logf("recover early for %s: %v", shortID(r.JobID), err)
	w.errAccepted("recover", err, false)
	return err == nil
}

// actRecoverAtBound picks a waiting row, moves the clock to a second
// before, at or after its engine_lost bound when that is still ahead, and
// recovers.
func actRecoverAtBound(w *world) bool {
	waiting := w.waitingRows()
	if len(waiting) == 0 {
		return false
	}
	r := waiting[w.rng.Intn(len(waiting))]
	at := lostBound(r).Add(time.Duration(w.rng.Intn(3)-1) * time.Second)
	if at.After(w.now) {
		w.now = at
	}
	err := w.jobs.Recover(ctx, w.now)
	w.logf("recover at the bound of %s: %v", shortID(r.JobID), err)
	w.errAccepted("recover", err, false)
	return err == nil
}

func actRestart(w *world) bool {
	w.logf("console restart (%d held launches lost)", len(w.held))
	w.restart()
	return true
}

func actCleanup(w *world) bool {
	err := w.checkCleanup(func() error { return w.jobs.Cleanup(ctx, w.now) })
	w.logf("cleanup: %v", err)
	w.errAccepted("cleanup", err, false)
	return err == nil
}

// actLeakedPut sends a create-only PUT, through a transfer of an execution
// that was sent to RunTask and that no row still runs (a settled row's, or
// one a row gave up when it went back to queued), of its result object or
// one of its outputs: what anyone allowed to describe the stopped task, or
// to read the audit trail, can do until the grant expires (drills F1). The deployment bucket is versioned and a
// create-only PUT succeeds over a delete marker, which the fake grants
// model as a deleted object being absent. R1 then holds that nothing the
// job table's cleanup deleted ever comes back.
func actLeakedPut(w *world) bool {
	// The candidates are kept by the grant log, not by the rows, so an
	// execution stays one after its cleanup has cleared every trace of it
	// from its row (Astra round 2, P2-1).
	rows := w.readRows()
	var sent []int // indexes into grantLog
	for i, g := range w.grantLog {
		if len(w.engine.Requests(g.Execution)) == 0 {
			continue
		}
		live := false
		for _, r := range rows {
			if r.Execution == g.Execution && !(r.Settled && r.TaskStopped) {
				live = true
			}
		}
		if !live {
			sent = append(sent, i)
		}
	}
	if len(sent) == 0 {
		return false
	}
	i := sent[w.rng.Intn(len(sent))]
	tr := w.transfers[w.grantLog[i].Execution]
	target, what := tr.Result, "result"
	if n := w.rng.Intn(len(tr.Outputs) + 1); n < len(tr.Outputs) {
		target, what = tr.Outputs[n], "output "+tr.Outputs[n].Name
	}
	err := w.grants.Put(tr.URL(target), []byte("leaked"))
	w.logf("leaked put of grant %d's %s: %v", i, what, err)
	switch {
	case err == nil:
		w.events["leaked-put-accepted"]++
	case errors.Is(err, media.ErrDenied):
		w.events["leaked-put-expired"]++
	case errors.Is(err, mediatest.ErrPreconditionFailed):
	default:
		w.fail("MODEL", "leaked put: %v", err)
	}
	return true
}

func actPrune(w *world) bool {
	err := w.checkPrune(func() error { return w.jobs.Prune(ctx, w.now) })
	w.logf("prune: %v", err)
	w.errAccepted("prune", err, false)
	return err == nil
}

// teardown retires the app's rows under its lock and, when none is still
// pending, removes its store. Refused while pending; retried later.
func (w *world) teardown(kind string, ref appRef) bool {
	unlock := w.stores.Lock(ref.Account, ref.App)
	defer unlock()
	rec := w.stores.recs[ref]
	pending, err := w.jobs.Retire(ctx, mj.Scope{Account: ref.Account, App: ref.App}, w.now)
	w.errAccepted(kind+" retire", err, false)
	if err != nil {
		return false
	}
	if pending > 0 {
		w.purging[ref] = true
		w.logf("%s %s: refused, %d pending", kind, ref, pending)
		w.events[kind+"-refused"]++
		return true
	}
	if !rec.Exists {
		delete(w.purging, ref)
		return false
	}
	w.destroyed = append(w.destroyed, destroyEvent{App: ref, Incarnation: rec.Incarnation, Live: w.liveRows(ref, rec.Incarnation)})
	rec.Exists, rec.WritesDenied = false, false
	delete(w.purging, ref)
	w.logf("%s %s: done", kind, ref)
	w.events[kind]++
	return true
}

// pickTeardown prefers an app whose teardown was refused before.
func (w *world) pickTeardown() appRef {
	var waiting []appRef
	for _, ref := range w.apps {
		if w.purging[ref] {
			waiting = append(waiting, ref)
		}
	}
	if len(waiting) > 0 && w.rng.Intn(2) == 0 {
		return waiting[w.rng.Intn(len(waiting))]
	}
	return w.pickApp()
}

func actPurge(w *world) bool   { return w.teardown("purge", w.pickTeardown()) }
func actDestroy(w *world) bool { return w.teardown("destroy", w.pickTeardown()) }

// actRecreate makes a new store (a new incarnation) for an app with none:
// the same bucket name, so the same keys and bytes are there again.
func actRecreate(w *world) bool {
	var gone []appRef
	for _, ref := range w.apps {
		if !w.stores.recs[ref].Exists && !w.purging[ref] {
			gone = append(gone, ref)
		}
	}
	if len(gone) == 0 {
		return false
	}
	ref := gone[w.rng.Intn(len(gone))]
	unlock := w.stores.Lock(ref.Account, ref.App)
	defer unlock()
	rec := w.stores.recs[ref]
	rec.Exists, rec.Incarnation, rec.WritesDenied = true, w.stores.newIncarnation(), false
	w.logf("recreate %s", ref)
	w.events["recreated"]++
	return true
}

func actWritesDenied(w *world) bool {
	ref := w.pickApp()
	rec := w.stores.recs[ref]
	if !rec.Exists {
		return false
	}
	rec.WritesDenied = !rec.WritesDenied
	w.logf("writes denied %s = %v", ref, rec.WritesDenied)
	return true
}

// actOverwrite gives one of an app's first two keys new bytes and a new
// ETag.
func actOverwrite(w *world) bool {
	ref := w.pickApp()
	key := w.keys[ref][w.rng.Intn(2)]
	w.putObject(ref, key, w.randSize())
	w.logf("overwrite %s %s", ref, key)
	return true
}

func actAdvance(w *world) bool {
	steps := []time.Duration{time.Second, 10 * time.Second, 30 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 2 * time.Hour}
	d := steps[w.rng.Intn(len(steps))]
	d += time.Duration(w.rng.Int63n(int64(d)))
	if d > 2*time.Hour {
		d = 2 * time.Hour
	}
	w.now = w.now.Add(d)
	w.logf("advance %s", d)
	return true
}

func actAdvanceFar(w *world) bool {
	d := media.FailedRetention + time.Duration(1+w.rng.Intn(48))*time.Hour
	w.now = w.now.Add(d)
	w.logf("advance %s", d)
	return true
}
