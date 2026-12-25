package mediajobs

import (
	"encoding/json"
	"errors"
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/media/mediatest"
	mj "github.com/carlosframework/platform/internal/mediajobs"
)

// witnessSeq names each witness world's database apart from the sweep's.
var witnessSeq int64 = 1_000_000

var (
	shop  = appRef{"acct1", "shop"}
	video = media.PresetVideo720p
	audio = media.PresetAudioAAC
)

// newWitness is a world for a fixed action list: limits from
// CARLOS_MEDIA_LIMITS syntax, the given allowances (absent: none).
func newWitness(t *testing.T, limits string, allow map[string]int64) *world {
	t.Helper()
	l, err := media.ParseLimits(limits)
	if err != nil {
		t.Fatal(err)
	}
	if allow == nil {
		allow = map[string]int64{}
	}
	witnessSeq++
	w := buildWorld(witnessSeq, rand.New(rand.NewSource(1)), true, l, allow)
	t.Cleanup(w.close)
	t.Cleanup(func() {
		if t.Failed() {
			for _, line := range w.trace {
				t.Log(line)
			}
		}
	})
	return w
}

// object puts a source of size bytes with a fixed ETag.
func (w *world) object(ref appRef, key string, size int64) {
	rec := w.stores.recs[ref]
	w.grants.Objects[rec.Bucket+"/"+key] = mediatest.Object{Size: size, ETag: strings.Repeat("e", 32)}
}

// clean runs the checker and fails on any violation.
func (w *world) clean(t *testing.T) {
	t.Helper()
	check(w)
	if len(w.violations) > 0 {
		t.Fatalf("violations: %v", w.violations)
	}
}

// submit plays the door and requires a new job.
func (w *world) submit(t *testing.T, ref appRef, key, preset, class string) mj.Job {
	t.Helper()
	rec := w.stores.recs[ref]
	h, err := w.grants.Head(ctx, rec.Bucket, key)
	if err != nil {
		t.Fatalf("head %s: %v", key, err)
	}
	unlock := w.stores.Lock(ref.Account, ref.App)
	job, created, err := w.jobs.Submit(ctx, mj.SubmitRequest{
		Account: ref.Account, App: ref.App, Incarnation: rec.Incarnation, Bucket: rec.Bucket,
		Key: key, ETag: h.ETag, Preset: preset, Class: media.PickClass(preset, class, h.Size), Bytes: h.Size, Now: w.now,
	})
	unlock()
	if err != nil || !created {
		t.Fatalf("submit %s: created %v, %v", key, created, err)
	}
	w.logf("submit %s %s: %s", ref, key, shortID(job.ID))
	w.clean(t)
	return job
}

func (w *world) dispatch(t *testing.T, class string) *mj.Launch {
	t.Helper()
	l, err := w.jobs.DispatchNext(ctx, class, w.now)
	if err != nil {
		t.Fatalf("dispatch %s: %v", class, err)
	}
	w.logf("dispatch %s: %v", class, l != nil)
	w.clean(t)
	return l
}

// mustDispatch dispatches and requires a launch.
func (w *world) mustDispatch(t *testing.T, class string) *mj.Launch {
	t.Helper()
	l := w.dispatch(t, class)
	if l == nil {
		t.Fatalf("dispatch %s: nothing eligible", class)
	}
	return l
}

// launch launches; an error is logged (an ambiguous Run may answer one).
func (w *world) launch(t *testing.T, l *mj.Launch) {
	t.Helper()
	err := w.jobs.Launch(ctx, l, w.now)
	w.logf("launch: %v", err)
	w.clean(t)
}

func (w *world) track(t *testing.T) {
	t.Helper()
	if err := w.jobs.Track(ctx, w.now); err != nil {
		t.Fatalf("track: %v", err)
	}
	w.clean(t)
}

func (w *world) recover(t *testing.T) {
	t.Helper()
	if err := w.jobs.Recover(ctx, w.now); err != nil {
		t.Fatalf("recover: %v", err)
	}
	w.clean(t)
}

// rowOf reads a job's row in the app's current store incarnation.
func (w *world) rowOf(t *testing.T, ref appRef, id string) row {
	t.Helper()
	return w.rowIn(t, ref, w.stores.recs[ref].Incarnation, id)
}

func (w *world) rowIn(t *testing.T, ref appRef, incarnation, id string) row {
	t.Helper()
	for _, r := range w.readRows() {
		if r.app() == ref && r.Incarnation == incarnation && r.JobID == id {
			return r
		}
	}
	t.Fatalf("no row %s in %s", shortID(id), ref)
	return row{}
}

// taskOf is the engine's task for execution.
func (w *world) taskOf(t *testing.T, execution string) media.Task {
	t.Helper()
	task, ok, err := w.engine.ListByStartedBy(ctx, execution)
	if err != nil || !ok {
		t.Fatalf("no task for the execution: %v", err)
	}
	return task
}

// runJob submits, dispatches and launches one job, and starts its task.
func (w *world) runJob(t *testing.T, ref appRef, key, preset, class string) (mj.Job, media.Task) {
	t.Helper()
	job := w.submit(t, ref, key, preset, class)
	w.launch(t, w.mustDispatch(t, job.Class))
	r := w.rowOf(t, ref, job.ID)
	task := w.taskOf(t, r.Execution)
	if err := w.engine.Start(task.ARN, w.now); err != nil {
		t.Fatal(err)
	}
	w.clean(t)
	return job, task
}

func (w *world) finish(t *testing.T, task media.Task, exit int) {
	t.Helper()
	if err := w.engine.Finish(task.ARN, w.now, exit); err != nil {
		t.Fatal(err)
	}
	w.clean(t)
}

func wantRow(t *testing.T, r row, state, code string, chargedMS int64) {
	t.Helper()
	if r.State != state || r.Error != code || r.ChargedMS != chargedMS {
		t.Fatalf("row %s is %s %q charged %d ms, want %s %q charged %d ms", shortID(r.JobID), r.State, r.Error, r.ChargedMS, state, code, chargedMS)
	}
	if r.terminal() && (!r.Settled || !r.TaskStopped) {
		t.Fatalf("row %s is %s with settled %v, task_stopped %v", shortID(r.JobID), r.State, r.Settled, r.TaskStopped)
	}
}

// TestWitnessCrashAfterLaunchTaskFinishesBeforeRecovery (spec §9): the
// console dies after RunTask and before the ARN is saved, the task
// finishes before the restart; the job completes, charged ECS's time.
func TestWitnessCrashAfterLaunchTaskFinishesBeforeRecovery(t *testing.T) {
	w := newWitness(t, "", nil)
	w.object(shop, "uploads/clip-1.mov", 50<<20)
	job := w.submit(t, shop, "uploads/clip-1.mov", video, "")
	w.engine.Script(mediatest.RunAmbiguousCreated)
	w.launch(t, w.mustDispatch(t, media.ClassShort))
	r := w.rowOf(t, shop, job.ID)
	if r.State != "running" || r.TaskARN != "" {
		t.Fatalf("after an ambiguous launch the row is %s with ARN %q, want running with none", r.State, r.TaskARN)
	}
	task := w.taskOf(t, r.Execution)
	w.now = w.now.Add(30 * time.Second)
	if err := w.engine.Start(task.ARN, w.now); err != nil {
		t.Fatal(err)
	}
	w.now = w.now.Add(4 * time.Minute)
	w.codecSucceeds(r.Execution, 120000, 0)
	w.finish(t, task, media.ExitDone)
	w.restart()
	w.recover(t)
	if r := w.rowOf(t, shop, job.ID); r.TaskARN != task.ARN {
		t.Fatalf("recovery saved ARN %q, want %q", r.TaskARN, task.ARN)
	}
	w.track(t)
	r = w.rowOf(t, shop, job.ID)
	wantRow(t, r, "done", "", (4 * time.Minute).Milliseconds())
	if r.SourceMS != 120000 {
		t.Fatalf("source_ms %d", r.SourceMS)
	}
	if n := len(w.engine.Requests(r.Execution)); n != 1 {
		t.Fatalf("%d Runs for the execution; recovery never runs again", n)
	}
}

// TestWitnessRejectedVersusAmbiguous (spec §9): a rejected RunTask is
// told apart from an ambiguous transport error. Amended twice by the
// whole-branch review: round 1 released an ambiguous launch that made no
// task once recovery read both of ECS's lists empty inside a window after
// dispatch; round 2 cut that (A5), as ECS's lists are eventually
// consistent. An ambiguous launch keeps its execution and its place
// through every empty read until its engine_lost bound, then fails
// engine_lost, charged nothing when no task was ever observed.
func TestWitnessRejectedVersusAmbiguous(t *testing.T) {
	w := newWitness(t, "", nil)
	for _, k := range []string{"uploads/clip-1.mov", "uploads/clip-2.mov", "uploads/clip-4.mov"} {
		w.object(shop, k, 10<<20)
	}

	// A final rejection: failed engine_unavailable, uncharged, at once.
	a := w.submit(t, shop, "uploads/clip-1.mov", video, "")
	w.engine.Script(mediatest.RunRejectedFinal)
	w.launch(t, w.mustDispatch(t, media.ClassShort))
	wantRow(t, w.rowOf(t, shop, a.ID), "failed", media.CodeEngineUnavailable, 0)

	// A retryable one: back to queued once, engine_unavailable the second
	// time.
	b := w.submit(t, shop, "uploads/clip-2.mov", video, "")
	w.engine.Script(mediatest.RunRejectedRetryable, mediatest.RunRejectedRetryable)
	w.launch(t, w.mustDispatch(t, media.ClassShort))
	if r := w.rowOf(t, shop, b.ID); r.State != "queued" || r.StartFailures != 1 || !r.TaskStopped || r.Settled || r.ChargedMS != 0 {
		t.Fatalf("after one retryable rejection: %+v", r)
	}
	w.launch(t, w.mustDispatch(t, media.ClassShort))
	if r := w.rowOf(t, shop, b.ID); r.StartFailures != 2 {
		t.Fatalf("start_failures %d, want 2", r.StartFailures)
	}
	wantRow(t, w.rowOf(t, shop, b.ID), "failed", media.CodeEngineUnavailable, 0)

	// Ambiguous, never created: every read up to the bound, including
	// round 1's window (6 to 60 minutes), leaves the row running on its
	// execution, holding its place.
	c := w.submit(t, shop, "uploads/clip-4.mov", video, "")
	w.engine.Script(mediatest.RunAmbiguousNotCreated)
	w.launch(t, w.mustDispatch(t, media.ClassShort))
	if n := len(w.engine.Tasks()); n != 0 {
		t.Fatalf("the ambiguous launch made %d tasks, want none", n)
	}
	r := w.rowOf(t, shop, c.ID)
	bound := lostBound(r)
	for _, at := range []time.Time{w.now, time.UnixMilli(r.DispatchedAt).Add(6 * time.Minute), time.UnixMilli(r.DispatchedAt).Add(59 * time.Minute), bound} {
		w.now = at
		w.recover(t)
		got := w.rowOf(t, shop, c.ID)
		if got.State != "running" || got.Execution != r.Execution || got.TaskStopped || got.StartFailures != 0 {
			t.Fatalf("%s after dispatch: %+v", at.Sub(time.UnixMilli(r.DispatchedAt)), got)
		}
		if n := w.liveRows(shop, r.Incarnation); n != 1 {
			t.Fatalf("%s after dispatch: %d rows hold a place, want 1", at.Sub(time.UnixMilli(r.DispatchedAt)), n)
		}
	}

	// Past the bound: engine_lost, charged nothing, as no task was
	// observed, and cleaned once the grant can no longer be used.
	w.now = bound.Add(time.Second)
	w.recover(t)
	r = w.rowOf(t, shop, c.ID)
	wantRow(t, r, "failed", media.CodeEngineLost, 0)
	if want := time.UnixMilli(r.DispatchedAt).Add(media.GrantLifetime + media.GrantMintSlack).UnixMilli(); r.CleanupDue != want {
		t.Fatalf("cleanup_due %d, want the grant's expiry plus slack %d", r.CleanupDue, want)
	}
	if n := len(w.engine.Requests(r.Execution)); n != 1 {
		t.Fatalf("%d Runs for the execution, want 1", n)
	}
}

// TestWitnessLateAndHiddenTaskKeepsItsRow (whole-branch review round 2,
// A5; Astra's P1): RunTask's response is lost, ECS creates the task after
// the call returned and its lists do not show it for a while. Every empty
// read in that time, inside round 1's window, leaves the row its
// execution, its place, its reservation and its cleanup duty; once ECS
// lists the task, recovery saves its ARN and the job settles as usual,
// charged ECS's time, and the next row takes the place only then.
func TestWitnessLateAndHiddenTaskKeepsItsRow(t *testing.T) {
	w := newWitness(t, "short=1", nil)
	for _, k := range []string{"uploads/clip-1.mov", "uploads/clip-2.mov"} {
		w.object(shop, k, 10<<20)
	}
	a := w.submit(t, shop, "uploads/clip-1.mov", video, "")
	w.now = w.now.Add(time.Second) // a is the older, so dispatched first
	b := w.submit(t, shop, "uploads/clip-2.mov", video, "")
	w.engine.SetLag(mediatest.Lag{Create: 8 * time.Minute, Hidden: 12 * time.Minute})
	w.engine.Script(mediatest.RunAmbiguousCreatedLate)
	w.launch(t, w.mustDispatch(t, media.ClassShort))
	r := w.rowOf(t, shop, a.ID)
	dispatched := time.UnixMilli(r.DispatchedAt)
	reserved := func() int64 {
		u, err := w.jobs.Usage(ctx, shop.Account, dispatched)
		if err != nil {
			t.Fatal(err)
		}
		return u.Reserved
	}
	want := reserved()
	if want == 0 {
		t.Fatal("nothing reserved for the dispatched row")
	}

	// 6 minutes: no task yet. 15 minutes: the task exists, unlisted.
	for _, d := range []time.Duration{6 * time.Minute, 15 * time.Minute} {
		w.now = dispatched.Add(d)
		w.recover(t)
		w.track(t)
		got := w.rowOf(t, shop, a.ID)
		if got.State != "running" || got.Execution != r.Execution || got.TaskARN != "" || got.TaskStopped || got.CleanupDue != 0 {
			t.Fatalf("%s after dispatch: %+v", d, got)
		}
		if n := w.liveRows(shop, r.Incarnation); n != 1 {
			t.Fatalf("%s after dispatch: %d rows hold a place, want 1", d, n)
		}
		if got := reserved(); got != want {
			t.Fatalf("%s after dispatch: reserved %d, want %d", d, got, want)
		}
		if l := w.dispatch(t, media.ClassShort); l != nil {
			t.Fatalf("%s after dispatch: b took a's place", d)
		}
	}
	tasks := w.engine.Tasks()
	if len(tasks) != 1 || tasks[0].StartedBy != r.Execution {
		t.Fatalf("tasks %+v, want the late one of a's execution", tasks)
	}
	task := tasks[0]
	if err := w.engine.Start(task.ARN, w.now); err != nil {
		t.Fatal(err)
	}
	w.clean(t)

	// 20 minutes: listed; recovery saves the ARN.
	w.now = dispatched.Add(20 * time.Minute)
	w.recover(t)
	if got := w.rowOf(t, shop, a.ID); got.TaskARN != task.ARN || got.Execution != r.Execution {
		t.Fatalf("once listed: %+v", got)
	}
	w.now = w.now.Add(time.Minute)
	w.codecSucceeds(r.Execution, 60000, 0)
	w.finish(t, task, media.ExitDone)
	w.track(t)
	got := w.rowOf(t, shop, a.ID)
	wantRow(t, got, "done", "", w.now.Sub(dispatched.Add(15*time.Minute)).Milliseconds())
	if n := len(w.engine.Requests(r.Execution)); n != 1 {
		t.Fatalf("%d Runs for the execution, want 1", n)
	}

	// Now the place is free.
	w.launch(t, w.mustDispatch(t, media.ClassShort))
	if rb := w.rowOf(t, shop, b.ID); rb.State != "running" {
		t.Fatalf("b: %+v", rb)
	}
}

// TestWitnessDeadlineExactAndInsideGrace: tasks ended by the deadline
// container exactly at the deadline, inside the stop grace, and at the
// bound after a clock jump (pre-flight F18), each fail deadline_exceeded,
// charged ECS's time and never more than the reservation.
func TestWitnessDeadlineExactAndInsideGrace(t *testing.T) {
	w := newWitness(t, "account_short=3", nil)
	keys := []string{"uploads/clip-1.mov", "uploads/clip-2.mov", "uploads/clip-4.mov"}
	var jobs []mj.Job
	for _, k := range keys {
		w.object(shop, k, 10<<20)
		jobs = append(jobs, w.submit(t, shop, k, video, ""))
	}
	for range keys {
		w.launch(t, w.mustDispatch(t, media.ClassShort))
	}
	w.now = w.now.Add(10 * time.Second)
	start := w.now
	var tasks []media.Task
	for _, j := range jobs {
		task := w.taskOf(t, w.rowOf(t, shop, j.ID).Execution)
		if err := w.engine.Start(task.ARN, start); err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
	}
	deadline := time.Duration(w.rowOf(t, shop, jobs[0].ID).DeadlineS) * time.Second
	if deadline != 15*time.Minute {
		t.Fatalf("deadline %s, want the short class's 15 minutes", deadline)
	}
	if err := w.engine.DeadlineFires(tasks[0].ARN, start.Add(deadline)); err != nil {
		t.Fatal(err)
	}
	if err := w.engine.DeadlineFires(tasks[1].ARN, start.Add(deadline+17*time.Second)); err != nil {
		t.Fatal(err)
	}
	w.now = start.Add(deadline + 17*time.Second)
	w.clean(t)
	w.now = start.Add(2 * time.Hour)
	w.finish(t, tasks[2], media.ExitDone) // the deadline already ended it: a no-op
	w.track(t)
	for i, want := range []time.Duration{deadline, deadline + 17*time.Second, deadline + media.StopGrace} {
		r := w.rowOf(t, shop, jobs[i].ID)
		wantRow(t, r, "failed", media.CodeDeadlineExceeded, want.Milliseconds())
		if charge(r) > reservation(r) {
			t.Fatalf("row %d charged %d units over its reservation %d", i, charge(r), reservation(r))
		}
	}
}

// TestWitnessStoreDestroyRefusedWhileRunning (spec §9): destroy is
// refused until the task has stopped; after destroy and recreate, the
// same key and bytes make a new job.
func TestWitnessStoreDestroyRefusedWhileRunning(t *testing.T) {
	w := newWitness(t, "", nil)
	w.object(shop, "uploads/clip-1.mov", 10<<20)
	job, task := w.runJob(t, shop, "uploads/clip-1.mov", video, "")
	old := w.stores.recs[shop].Incarnation
	w.now = w.now.Add(time.Minute)
	if !w.teardown("destroy", shop) || w.events["destroy-refused"] != 1 || !w.stores.recs[shop].Exists {
		t.Fatalf("destroy with a task running was not refused: %v", w.events)
	}
	w.clean(t)
	if got := w.taskOf(t, task.StartedBy); !got.Stopped {
		t.Fatal("the refused destroy did not stop the task")
	}
	w.track(t)
	r := w.rowIn(t, shop, old, job.ID)
	wantRow(t, r, "failed", media.CodeRetired, time.Minute.Milliseconds())
	if r.RetiredAt == 0 {
		t.Fatal("retired_at is not set")
	}
	if !w.teardown("destroy", shop) || w.stores.recs[shop].Exists {
		t.Fatalf("destroy after the task stopped: %v", w.events)
	}
	w.clean(t)
	rec := w.stores.recs[shop]
	rec.Exists, rec.Incarnation = true, w.stores.newIncarnation()
	again := w.submit(t, shop, "uploads/clip-1.mov", video, "")
	if again.ID != job.ID || again.Incarnation == old {
		t.Fatalf("the recreated store's job is %s in %s, want id %s in a new incarnation", shortID(again.ID), shortID(again.Incarnation), shortID(job.ID))
	}
}

// TestWitnessRestartStartsNoFifthTask (spec §9): with short=4 and four
// tasks running, a restart starts no fifth until one is confirmed stopped.
func TestWitnessRestartStartsNoFifthTask(t *testing.T) {
	w := newWitness(t, "short=4,account_short=4", nil)
	keys := []string{"uploads/clip-1.mov", "uploads/clip-2.mov", "uploads/clip-4.mov", "uploads/clip-5.mov", "uploads/voice 3.webm"}
	for _, k := range keys {
		w.object(shop, k, 10<<20)
		w.submit(t, shop, k, video, "")
	}
	var tasks []media.Task
	for i := 0; i < 4; i++ {
		w.launch(t, w.mustDispatch(t, media.ClassShort))
	}
	for _, task := range w.engine.Tasks() {
		if err := w.engine.Start(task.ARN, w.now); err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
	}
	if len(tasks) != 4 {
		t.Fatalf("%d tasks, want 4", len(tasks))
	}
	w.restart()
	if l := w.dispatch(t, media.ClassShort); l != nil {
		t.Fatal("a fifth dispatch after the restart")
	}
	w.recover(t)
	w.track(t)
	if l := w.dispatch(t, media.ClassShort); l != nil {
		t.Fatal("a fifth dispatch with four tasks running")
	}
	w.now = w.now.Add(3 * time.Minute)
	w.codecSucceeds(tasks[0].StartedBy, 60000, 0)
	w.finish(t, tasks[0], media.ExitDone)
	if l := w.dispatch(t, media.ClassShort); l != nil {
		t.Fatal("a fifth dispatch before the stop is confirmed")
	}
	w.track(t)
	w.mustDispatch(t, media.ClassShort)
}

// TestWitnessTwentyMinutesLeft (spec §9): an account with 20 minutes left
// submits a long audio file and a video together; it is never reserved or
// charged past 20 (I8 checks every step).
func TestWitnessTwentyMinutesLeft(t *testing.T) {
	w := newWitness(t, "", map[string]int64{"acct1": 10}) // refused at twice 10: 20 minutes
	w.object(shop, "uploads/voice 3.webm", 300<<20)
	w.object(shop, "uploads/clip-1.mov", 100<<20)
	a := w.submit(t, shop, "uploads/voice 3.webm", audio, media.ClassLong)
	v := w.submit(t, shop, "uploads/clip-1.mov", video, "")

	w.launch(t, w.mustDispatch(t, media.ClassLong))
	ra := w.rowOf(t, shop, a.ID)
	// R = 20 video minutes = 200 audio minutes: granted min(8 h, 200 min),
	// deadline min(50 min, 200 min - 30 s).
	if ra.GrantedS != 12000 || ra.DeadlineS != 3000 {
		t.Fatalf("audio granted %d s, deadline %d s; want 12000 and 3000", ra.GrantedS, ra.DeadlineS)
	}
	if l := w.dispatch(t, media.ClassShort); l != nil {
		t.Fatal("the video dispatched with no allowance left")
	}
	if r := w.rowOf(t, shop, v.ID); r.State != "queued" {
		t.Fatalf("the video is %s, want queued while the audio runs", r.State)
	}
	at := w.taskOf(t, ra.Execution)
	if err := w.engine.Start(at.ARN, w.now); err != nil {
		t.Fatal(err)
	}
	w.now = w.now.Add(20 * time.Minute)
	w.codecSucceeds(ra.Execution, (100 * time.Minute).Milliseconds(), 0)
	w.finish(t, at, media.ExitDone)
	w.track(t)
	if r := w.rowOf(t, shop, a.ID); r.State != "done" || r.SourceMS != 6000000 {
		t.Fatalf("audio %s source %d", r.State, r.SourceMS)
	}

	// 10 minutes left: granted min(10, 10) min, deadline min(15, 10 - 0.5).
	w.launch(t, w.mustDispatch(t, media.ClassShort))
	rv := w.rowOf(t, shop, v.ID)
	if rv.GrantedS != 600 || rv.DeadlineS != 570 {
		t.Fatalf("video granted %d s, deadline %d s; want 600 and 570", rv.GrantedS, rv.DeadlineS)
	}
	vt := w.taskOf(t, rv.Execution)
	if err := w.engine.Start(vt.ARN, w.now); err != nil {
		t.Fatal(err)
	}
	// 9 minutes: inside the 570 s deadline, so codec's exit 0 is what
	// stops the task (at 10 minutes the deadline container would have).
	w.now = w.now.Add(9 * time.Minute)
	w.codecSucceeds(rv.Execution, (9 * time.Minute).Milliseconds(), 0)
	w.finish(t, vt, media.ExitDone)
	w.track(t)
	if r := w.rowOf(t, shop, v.ID); r.State != "done" {
		t.Fatalf("video %s %q", r.State, r.Error)
	}
	total := charge(w.rowOf(t, shop, a.ID)) + charge(w.rowOf(t, shop, v.ID))
	if total > 20*600000 {
		t.Fatalf("charged %d units, over 20 minutes", total)
	}
}

// TestWitnessAbove1080pWeighsTwice (spec §11 A7, Paul's option A): an
// account with a limit of 30 (R = 60 minutes) runs a long video, which
// reserves at weight 2 and so is granted 30 minutes; its codec reports 30
// minutes of 4K, charged 60, exactly twice the limit and never past it. A
// short video whose codec ignores Above1080pNeedsLong and reports 4K is
// charged at weight 1, its reservation's.
func TestWitnessAbove1080pWeighsTwice(t *testing.T) {
	w := newWitness(t, "", map[string]int64{"acct1": 30})
	w.object(shop, "uploads/clip-1.mov", 2<<30)
	job, task := w.runJob(t, shop, "uploads/clip-1.mov", video, "")
	r := w.rowOf(t, shop, job.ID)
	if r.Class != media.ClassLong || r.GrantedS != 1800 || r.DeadlineS != 1770 || reservation(r) != 60*600000 {
		t.Fatalf("long video: class %s, granted %d s, deadline %d s, reserved %d", r.Class, r.GrantedS, r.DeadlineS, reservation(r))
	}
	_, p, _ := w.lastRequest(r.Execution)
	if p.Limits.Above1080pNeedsLong || p.Limits.GrantedMS != 1800000 {
		t.Fatalf("long payload limits %+v", p.Limits)
	}
	w.now = w.now.Add(25 * time.Minute)
	w.codecSucceedsAs(r.Execution, (30 * time.Minute).Milliseconds(), 0, sourcePicture{3840, 2160, true})
	w.finish(t, task, media.ExitDone)
	w.track(t)
	r = w.rowOf(t, shop, job.ID)
	if r.State != "done" || r.WeightTenths != 20 || charge(r) != 60*600000 {
		t.Fatalf("4K done: %s weight %d charge %d", r.State, r.WeightTenths, charge(r))
	}
	if m, err := w.jobs.ChargedMinutes(ctx, "acct1", w.now); err != nil || m != 60 {
		t.Fatalf("charged %d minutes, want 60 (%v)", m, err)
	}

	other := appRef{"acct2", "shop"}
	w.object(other, "uploads/clip-2.mov", 10<<20)
	sj, st := w.runJob(t, other, "uploads/clip-2.mov", video, "")
	sr := w.rowOf(t, other, sj.ID)
	if _, p, _ := w.lastRequest(sr.Execution); sr.Class != media.ClassShort || !p.Limits.Above1080pNeedsLong {
		t.Fatalf("short payload limits %+v (class %s)", p.Limits, sr.Class)
	}
	w.now = w.now.Add(5 * time.Minute)
	w.codecSucceedsAs(sr.Execution, (4 * time.Minute).Milliseconds(), 0, sourcePicture{2160, 3840, false})
	w.finish(t, st, media.ExitDone)
	w.track(t)
	if sr = w.rowOf(t, other, sj.ID); sr.State != "done" || sr.WeightTenths != 10 || charge(sr) > reservation(sr) {
		t.Fatalf("short 4K: %s weight %d charge %d reservation %d", sr.State, sr.WeightTenths, charge(sr), reservation(sr))
	}
}

// TestWitnessThreeHourSDR (spec §11 A9): with the default limits, an
// account with a limit of 180 (R = 360 minutes) runs a long video, which
// reserves at weight 2 and so is granted the full 3 hours, exactly twice
// the limit; its codec reports 3 hours of 1080p SDR, charged 180 at
// weight 1. A codec reporting 1 ms over its 3-hour grant fails the job,
// and the charge stays inside the reservation. Every step is checked
// against I1 to I9, the payload's grant and maximums among them.
func TestWitnessThreeHourSDR(t *testing.T) {
	w := newWitness(t, "", map[string]int64{"acct1": 180})
	w.object(shop, "uploads/stream-1.mp4", 3<<30)
	job, task := w.runJob(t, shop, "uploads/stream-1.mp4", video, media.ClassLong)
	r := w.rowOf(t, shop, job.ID)
	if r.GrantedS != 10800 || r.DeadlineS != 3000 || reservation(r) != 2*180*600000 {
		t.Fatalf("long video: granted %d s, deadline %d s, reserved %d", r.GrantedS, r.DeadlineS, reservation(r))
	}
	if _, p, _ := w.lastRequest(r.Execution); p.Limits.GrantedMS != 10_800_000 || p.Limits.MaxMS != 10_800_000 ||
		p.Limits.MaxHDRMS != 4_500_000 || p.Limits.MaxHiMS != 1_800_000 {
		t.Fatalf("payload limits %+v", p.Limits)
	}
	w.now = w.now.Add(32 * time.Minute)
	w.codecSucceedsAs(r.Execution, (3 * time.Hour).Milliseconds(), 0, sourcePicture{1920, 1080, false})
	w.finish(t, task, media.ExitDone)
	w.track(t)
	r = w.rowOf(t, shop, job.ID)
	if r.State != "done" || r.SourceMS != 10_800_000 || r.WeightTenths != 10 || charge(r) != 180*600000 {
		t.Fatalf("3 h done: %s source %d weight %d charge %d", r.State, r.SourceMS, r.WeightTenths, charge(r))
	}
	if m, err := w.jobs.ChargedMinutes(ctx, "acct1", w.now); err != nil || m != 180 {
		t.Fatalf("charged %d minutes, want 180 (%v)", m, err)
	}

	other := appRef{"acct2", "shop"}
	w.object(other, "uploads/stream-2.mp4", 3<<30)
	oj, ot := w.runJob(t, other, "uploads/stream-2.mp4", video, media.ClassLong)
	or := w.rowOf(t, other, oj.ID)
	w.now = w.now.Add(32 * time.Minute)
	w.codecSucceedsAs(or.Execution, (3*time.Hour).Milliseconds()+1, 0, sourcePicture{1920, 1080, false})
	w.finish(t, ot, media.ExitDone)
	w.track(t)
	if or = w.rowOf(t, other, oj.ID); or.State != "failed" || or.SourceMS != 0 || charge(or) > reservation(or) {
		t.Fatalf("1 ms over the grant: %s %q source %d charge %d reservation %d", or.State, or.Error, or.SourceMS, charge(or), reservation(or))
	}
}

// TestWitnessRetiredBeforeAndAfterTheRead (spec §11 A7; Astra round 1,
// P2-1): a long 4K video whose app is retired after the job table read its
// result settles failed retired at weight 2, the weight of the facts it
// read (commitDone's retired fallback); one retired before the read
// settles at weight 1, as no facts were read.
func TestWitnessRetiredBeforeAndAfterTheRead(t *testing.T) {
	w := newWitness(t, "", nil)
	four := sourcePicture{3840, 2160, true}

	w.object(shop, "uploads/clip-1.mov", 2<<30)
	after, task := w.runJob(t, shop, "uploads/clip-1.mov", video, "")
	ra := w.rowOf(t, shop, after.ID)
	w.now = w.now.Add(5 * time.Minute)
	w.codecSucceedsAs(ra.Execution, (5 * time.Minute).Milliseconds(), 0, four)
	w.finish(t, task, media.ExitDone)
	w.retireOnRead = ra.Execution
	w.track(t)
	if w.retireOnRead != "" {
		t.Fatal("the result was never read")
	}
	ra = w.rowOf(t, shop, after.ID)
	wantRow(t, ra, "failed", media.CodeRetired, (5 * time.Minute).Milliseconds())
	if ra.WeightTenths != 20 {
		t.Fatalf("retired after the read: weight %d, want 20", ra.WeightTenths)
	}

	blog := appRef{"acct1", "blog"}
	w.object(blog, "uploads/clip-2.mov", 2<<30)
	before, task2 := w.runJob(t, blog, "uploads/clip-2.mov", video, "")
	rb := w.rowOf(t, blog, before.ID)
	w.now = w.now.Add(5 * time.Minute)
	w.codecSucceedsAs(rb.Execution, (5 * time.Minute).Milliseconds(), 0, four)
	w.finish(t, task2, media.ExitDone)
	if _, err := w.jobs.Retire(ctx, mj.Scope{Account: blog.Account, App: blog.App}, w.now); err != nil {
		t.Fatal(err)
	}
	w.clean(t)
	w.track(t)
	rb = w.rowOf(t, blog, before.ID)
	wantRow(t, rb, "failed", media.CodeRetired, (5 * time.Minute).Milliseconds())
	if rb.WeightTenths != 10 {
		t.Fatalf("retired before the read: weight %d, want 10", rb.WeightTenths)
	}
}

// TestWitnessHostileResults (spec §11 A2): durations outside 0 to the
// grant fail engine_failed charged ECS's runtime; 0 and 1 ms commit done,
// charged by duration, with charged_ms still ECS's 9-minute runtime.
func TestWitnessHostileResults(t *testing.T) {
	w := newWitness(t, "account_short=6", nil)
	type tc struct {
		key       string
		duration  int64
		state     string
		code      string
		sourceMS  int64
		chargedMS int64
	}
	runtime := (9 * time.Minute).Milliseconds()
	cases := []tc{
		{"uploads/clip-1.mov", -1, "failed", media.CodeEngineFailed, 0, runtime},
		{"uploads/clip-2.mov", 600000 + 1, "failed", media.CodeEngineFailed, 0, runtime},
		{"uploads/clip-4.mov", math.MaxInt64, "failed", media.CodeEngineFailed, 0, runtime},
		{"uploads/clip-5.mov", 0, "done", "", 0, runtime},
		{"uploads/voice 3.webm", 1, "done", "", 1, runtime},
	}
	var jobs []mj.Job
	for _, c := range cases {
		w.object(shop, c.key, 10<<20)
		jobs = append(jobs, w.submit(t, shop, c.key, video, ""))
	}
	for range cases {
		w.launch(t, w.mustDispatch(t, media.ClassShort))
	}
	var tasks []media.Task
	for _, j := range jobs {
		task := w.taskOf(t, w.rowOf(t, shop, j.ID).Execution)
		if err := w.engine.Start(task.ARN, w.now); err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
	}
	w.now = w.now.Add(9 * time.Minute)
	for i, c := range cases {
		w.codecSucceeds(tasks[i].StartedBy, c.duration, 0)
		w.finish(t, tasks[i], media.ExitDone)
	}
	w.track(t)
	for i, c := range cases {
		r := w.rowOf(t, shop, jobs[i].ID)
		wantRow(t, r, c.state, c.code, c.chargedMS)
		if c.state == "done" && r.SourceMS != c.sourceMS {
			t.Errorf("%s: source_ms %d, want %d", c.key, r.SourceMS, c.sourceMS)
		}
		if charge(r) > reservation(r) {
			t.Errorf("%s: charged %d units over its reservation %d", c.key, charge(r), reservation(r))
		}
	}
}

// TestWitnessUnsafeRevisionAfterRestart (spec §5.5): a queued row meets a
// revision without the START dependency after a restart: no Run, the row
// stays queued, nothing reserved.
func TestWitnessUnsafeRevisionAfterRestart(t *testing.T) {
	w := newWitness(t, "", nil)
	w.object(shop, "uploads/clip-1.mov", 10<<20)
	job := w.submit(t, shop, "uploads/clip-1.mov", video, "")
	w.engine.Misconfigure(media.ClassKey{Preset: video, Class: media.ClassShort}, "depends_on")
	w.restart()
	l, err := w.jobs.DispatchNext(ctx, media.ClassShort, w.now)
	var mis *media.Misconfigured
	if err != nil && !errors.As(err, &mis) {
		t.Fatalf("dispatch: %v", err)
	}
	if l != nil {
		t.Fatal("a row dispatched on a refused revision")
	}
	w.clean(t)
	if x := w.engine.Executions(); len(x) != 0 {
		t.Fatalf("%d Runs on a refused revision", len(x))
	}
	r := w.rowOf(t, shop, job.ID)
	if r.State != "queued" || r.Execution != "" || r.GrantedS != 0 || r.DeadlineS != 0 || !r.TaskStopped || reservation(r) != 0 {
		t.Fatalf("the row after a refused dispatch: %+v", r)
	}
}

// fixture is a clean world built by direct writes, so the checker's
// witnesses do not depend on the job table: Q queued, R running with a
// live task, D done, settled and cleaned. acct2 has a 20-minute allowance.
type fixture struct {
	w       *world
	q, r, d row
}

func cleanFixture(t *testing.T) fixture {
	t.Helper()
	w := newWitness(t, "", map[string]int64{"acct2": 20})
	w.now = w.now.Add(time.Hour)
	rec := w.stores.recs[shop]
	now := w.now.UnixMilli()
	base := row{Account: shop.Account, App: shop.App, Incarnation: rec.Incarnation, Bucket: rec.Bucket,
		Preset: video, Class: media.ClassShort, Bytes: 1 << 20, SubmittedAt: now, TaskStopped: true, ETag: strings.Repeat("e", 32)}
	k := media.ClassKey{Preset: video, Class: media.ClassShort}

	q := base
	q.Key, q.State = "uploads/clip-1.mov", "queued"
	q.JobID = media.JobID(q.Key, q.ETag, video, media.ClassShort)

	x1 := strings.Repeat("1", 32)
	arn1, err := w.engine.Run(ctx, media.RunRequest{Execution: x1, Class: k, DeadlineS: 900, GrantExpiry: w.now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.engine.Start(arn1, w.now); err != nil {
		t.Fatal(err)
	}
	r := base
	r.Key, r.State, r.Execution, r.TaskARN = "uploads/clip-2.mov", "running", x1, arn1
	r.JobID = media.JobID(r.Key, r.ETag, video, media.ClassShort)
	r.DispatchedAt, r.GrantedS, r.DeadlineS, r.TaskStopped = now, 600, 900, false

	x2 := strings.Repeat("2", 32)
	d := base
	d.Key = "uploads/clip-4.mov"
	d.JobID = media.JobID(d.Key, d.ETag, video, media.ClassShort)
	arn2, err := w.engine.Run(ctx, media.RunRequest{Execution: x2, Class: k, DeadlineS: 900, GrantExpiry: w.now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.engine.Start(arn2, w.now.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := w.engine.Finish(arn2, w.now.Add(-5*time.Minute), media.ExitDone); err != nil {
		t.Fatal(err)
	}
	gr := media.GrantRequest{Bucket: d.Bucket, SourceKey: d.Key, SourceETag: d.ETag, OutputPrefix: media.OutputPrefix(d.Key, d.ETag, video, x2), Execution: x2}
	for _, n := range media.OutputNames(video) {
		gr.Outputs = append(gr.Outputs, media.OutputFile{Name: n, ContentType: media.ContentType(n)})
	}
	if _, _, err := w.grants.Grant(ctx, gr); err != nil {
		t.Fatal(err)
	}
	w.codecSucceedsAt(x2, d.Bucket, gr.OutputPrefix, 120000)
	d.State, d.Execution, d.TaskARN = "done", x2, arn2
	d.DispatchedAt, d.GrantedS, d.DeadlineS = now-(11*time.Minute).Milliseconds(), 600, 900
	d.ChargedMS, d.Settled, d.SourceMS, d.Result, d.EndedAt = (5 * time.Minute).Milliseconds(), true, 120000, string(w.grants.Results[x2]), now

	for _, x := range []row{q, r, d} {
		w.insertRow(x)
	}
	w.clean(t)
	return fixture{w: w, q: q, r: r, d: d}
}

// codecSucceedsAt writes three outputs and a result for an execution the
// fixture granted directly.
func (w *world) codecSucceedsAt(execution, bucket, prefix string, durationMS int64) {
	res := media.Result{V: 1, Execution: execution, Source: &media.SourceFacts{DurationMS: durationMS, Width: 1920, Height: 1080}, FFmpeg: "7.1.1"}
	for _, n := range media.OutputNames(media.PresetVideo720p) {
		w.grants.Objects[bucket+"/"+prefix+n] = mediatest.Object{Size: 100, ETag: strings.Repeat("0", 32)}
		res.Outputs = append(res.Outputs, media.OutputFact{Name: n, Bytes: 100, ETag: strings.Repeat("0", 32), ContentType: media.ContentType(n)})
	}
	b, _ := json.Marshal(res)
	w.grants.Results[execution] = b
}

// TestCheckerCatchesEachInvariant: from a clean fixture, one direct SQL or
// fake write that breaks exactly one invariant is reported under that
// invariant's id and no other.
func TestCheckerCatchesEachInvariant(t *testing.T) {
	cases := []struct {
		inv    string
		name   string
		mutate func(t *testing.T, f fixture)
	}{
		{"I1", "a queued row put in a state the pass never queries", func(t *testing.T, f fixture) {
			f.w.exec(t, `UPDATE media_jobs SET state = 'paused' WHERE job_id = ?`, f.q.JobID)
		}},
		{"I2", "a running row marked settled with no state change", func(t *testing.T, f fixture) {
			f.w.exec(t, `UPDATE media_jobs SET settled = 1 WHERE job_id = ?`, f.r.JobID)
		}},
		{"I3", "a row settled engine_lost below its full bound, its task observed", func(t *testing.T, f fixture) {
			x := f.q
			x.Key, x.State, x.Error = "uploads/clip-5.mov", "failed", media.CodeEngineLost
			x.JobID = media.JobID(x.Key, x.ETag, video, media.ClassShort)
			x.Execution, x.TaskARN, x.GrantedS, x.DeadlineS = strings.Repeat("9", 32), "arn:aws:ecs:test:task/media/gone", 600, 900
			x.ChargedMS, x.Settled, x.TaskStopped, x.EndedAt = 1000, true, true, f.w.now.UnixMilli()
			f.w.insertRow(x)
		}},
		{"I3", "a row settled engine_lost with no task observed, charged its full bound", func(t *testing.T, f fixture) {
			x := f.q
			x.Key, x.State, x.Error = "uploads/clip-5.mov", "failed", media.CodeEngineLost
			x.JobID = media.JobID(x.Key, x.ETag, video, media.ClassShort)
			x.Execution, x.GrantedS, x.DeadlineS = strings.Repeat("9", 32), 600, 900
			x.ChargedMS, x.Settled, x.TaskStopped, x.EndedAt = 930000, true, true, f.w.now.UnixMilli()
			f.w.insertRow(x)
		}},
		{"I3", "a row settled with no ARN after recovery was shown its task", func(t *testing.T, f fixture) {
			f.w.observed[f.r.Execution] = true
			if err := f.w.engine.Stop(ctx, f.r.TaskARN, "test"); err != nil {
				t.Fatal(err)
			}
			f.w.exec(t, `UPDATE media_jobs SET state = 'failed', error = ?, task_arn = '', charged_ms = 0, settled = 1, task_stopped = 1, ended_at = ? WHERE job_id = ?`,
				media.CodeEngineLost, f.w.now.UnixMilli(), f.r.JobID)
		}},
		{"I3", "a row back to queued, uncharged, after its task ran", func(t *testing.T, f fixture) {
			if err := f.w.engine.Finish(f.r.TaskARN, f.w.now, media.ExitFailed); err != nil {
				t.Fatal(err)
			}
			f.w.exec(t, `UPDATE media_jobs SET state = 'queued', execution_id = '', task_arn = '', task_stopped = 1, start_failures = 1 WHERE job_id = ?`, f.r.JobID)
		}},
		{"I9", "a row back to queued while its ambiguous Run's task is still to be made", func(t *testing.T, f fixture) {
			x := f.q
			x.Key, x.State = "uploads/clip-5.mov", "running"
			x.JobID = media.JobID(x.Key, x.ETag, video, media.ClassShort)
			x.Execution, x.DispatchedAt, x.GrantedS, x.DeadlineS, x.TaskStopped = strings.Repeat("7", 32), f.w.now.UnixMilli(), 600, 900, false
			f.w.insertRow(x)
			f.w.engine.SetLag(mediatest.Lag{Create: 5 * time.Minute})
			f.w.engine.Script(mediatest.RunAmbiguousCreatedLate)
			if _, err := f.w.rec.Run(ctx, media.RunRequest{Execution: x.Execution, Class: media.ClassKey{Preset: video, Class: media.ClassShort}, Payload: f.w.payloadFor(t, x, nil)}); err == nil {
				t.Fatal("the scripted ambiguous answer did not happen")
			}
			check(f.w)
			if len(f.w.violations) != 0 {
				t.Fatalf("before the release: %v", f.w.violations)
			}
			f.w.exec(t, `UPDATE media_jobs SET state = 'queued', execution_id = '', task_stopped = 1, start_failures = 1, granted_s = 0, deadline_s = 0 WHERE job_id = ?`, x.JobID)
		}},
		{"I9", "an execution Run twice", func(t *testing.T, f fixture) {
			f.w.engine.Script(mediatest.RunRejectedFinal, mediatest.RunRejectedFinal)
			for range 2 {
				if _, err := f.w.rec.Run(ctx, media.RunRequest{Execution: f.r.Execution, Class: media.ClassKey{Preset: video, Class: media.ClassShort}}); err == nil {
					t.Fatal("the scripted rejection did not happen")
				}
			}
		}},
		{"I4", "an unsettled row deleted", func(t *testing.T, f fixture) {
			f.w.exec(t, `DELETE FROM media_jobs WHERE job_id = ?`, f.q.JobID)
		}},
		{"I5", "a done row's output also granted to another execution", func(t *testing.T, f fixture) {
			k := f.d.Bucket + "/" + media.OutputPrefix(f.d.Key, f.d.ETag, video, f.d.Execution) + "video.mp4"
			f.w.grants.Granted[k] = append(f.w.grants.Granted[k], strings.Repeat("3", 32))
		}},
		{"I6", "an account holding three short places", func(t *testing.T, f fixture) {
			for i, key := range []string{"uploads/clip-5.mov", "uploads/voice 6.webm"} {
				x := f.r
				x.Key, x.TaskARN = key, ""
				x.JobID = media.JobID(x.Key, x.ETag, video, media.ClassShort)
				x.Execution = strings.Repeat(string(rune('5'+i)), 32)
				f.w.insertRow(x)
			}
		}},
		{"I7", "a store destroyed while a row's task runs", func(t *testing.T, f fixture) {
			f.w.stores.recs[shop].Exists = false
		}},
		{"I8", "a long video reserved past twice a 20-minute allowance", func(t *testing.T, f fixture) {
			ref := appRef{"acct2", "shop"}
			rec := f.w.stores.recs[ref]
			x := f.r
			x.Account, x.Incarnation, x.Bucket, x.Class, x.TaskARN = ref.Account, rec.Incarnation, rec.Bucket, media.ClassLong, ""
			x.JobID = media.JobID(x.Key, x.ETag, video, media.ClassLong)
			x.Execution, x.GrantedS, x.DeadlineS = strings.Repeat("8", 32), 7200, 3000
			f.w.insertRow(x)
		}},
		{"I8", "a long video granted past the video maximum", func(t *testing.T, f fixture) {
			x := f.r
			x.Class, x.TaskARN, x.Key = media.ClassLong, "", "uploads/clip-6.mov"
			x.JobID = media.JobID(x.Key, x.ETag, video, media.ClassLong)
			x.Execution, x.GrantedS, x.DeadlineS = strings.Repeat("9", 32), int64(f.w.limits.VideoMax/time.Second)+1, 3000
			f.w.insertRow(x)
		}},
		{"I8", "a long video with a deadline past its class's", func(t *testing.T, f fixture) {
			x := f.r
			x.Class, x.TaskARN, x.Key = media.ClassLong, "", "uploads/clip-6.mov"
			x.JobID = media.JobID(x.Key, x.ETag, video, media.ClassLong)
			x.Execution, x.GrantedS, x.DeadlineS = strings.Repeat("9", 32), 600, 3001
			f.w.insertRow(x)
		}},
		{"I8", "a done row with a source longer than its grant", func(t *testing.T, f fixture) {
			f.w.exec(t, `UPDATE media_jobs SET granted_s = ? WHERE job_id = ?`, f.d.SourceMS/1000-1, f.d.JobID)
		}},
		{"I8", "a Run whose payload grants more than its row", func(t *testing.T, f fixture) {
			b := f.w.payloadFor(t, f.r, func(l *media.JobLimits) { l.GrantedMS++ })
			f.w.engine.Script(mediatest.RunAmbiguousNotCreated)
			if _, err := f.w.rec.Run(ctx, media.RunRequest{Execution: f.r.Execution, Class: media.ClassKey{Preset: video, Class: media.ClassShort}, Payload: b}); err == nil {
				t.Fatal("the scripted transport error did not happen")
			}
		}},
		{"I8", "a Run whose payload names a shorter video maximum", func(t *testing.T, f fixture) {
			b := f.w.payloadFor(t, f.r, func(l *media.JobLimits) { l.MaxMS -= 60000 })
			f.w.engine.Script(mediatest.RunAmbiguousNotCreated)
			if _, err := f.w.rec.Run(ctx, media.RunRequest{Execution: f.r.Execution, Class: media.ClassKey{Preset: video, Class: media.ClassShort}, Payload: b}); err == nil {
				t.Fatal("the scripted transport error did not happen")
			}
		}},
		{"I1", "an execution Run more than GrantMintSlack after its dispatch", func(t *testing.T, f fixture) {
			f.w.now = f.w.now.Add(media.GrantMintSlack + time.Second)
			f.w.engine.Script(mediatest.RunRejectedFinal) // no task, so only the late Run is wrong
			if _, err := f.w.rec.Run(ctx, media.RunRequest{Execution: f.r.Execution, Class: media.ClassKey{Preset: video, Class: media.ClassShort}}); err == nil {
				t.Fatal("the scripted rejection did not happen")
			}
		}},
		{"I5", "outputs granted more than GrantMintSlack after dispatch", func(t *testing.T, f fixture) {
			f.w.now = f.w.now.Add(media.GrantMintSlack + time.Second)
			gr := media.GrantRequest{Bucket: f.r.Bucket, SourceKey: f.r.Key, SourceETag: f.r.ETag, OutputPrefix: media.OutputPrefix(f.r.Key, f.r.ETag, video, f.r.Execution), Execution: f.r.Execution}
			for _, n := range media.OutputNames(video) {
				gr.Outputs = append(gr.Outputs, media.OutputFile{Name: n, ContentType: media.ContentType(n)})
			}
			if _, _, err := f.w.recGrants.Grant(ctx, gr); err != nil {
				t.Fatal(err)
			}
		}},
		{"I3", "a long video settled at weight 1 after reading a 4K result", func(t *testing.T, f fixture) {
			x := settledFailed(f, media.ClassLong, 10)
			f.w.reported[x.Execution], f.w.hi[x.Execution], f.w.readNow[x.Execution] = true, true, true
			f.w.insertRow(x)
		}},
		{"I8", "a short video settled at weight 2", func(t *testing.T, f fixture) {
			x := settledFailed(f, media.ClassShort, 20)
			f.w.reported[x.Execution], f.w.hi[x.Execution], f.w.readNow[x.Execution] = true, true, true
			f.w.insertRow(x)
		}},
		{"I8", "a long video settled at weight 2 with no report above 1080p", func(t *testing.T, f fixture) {
			f.w.insertRow(settledFailed(f, media.ClassLong, 20))
		}},
		{"I2", "a settled row's stored weight rewritten, its charge the same", func(t *testing.T, f fixture) {
			f.w.exec(t, `UPDATE media_jobs SET weight_tenths = 10 WHERE job_id = ?`, f.d.JobID)
		}},
		{"I1", "a done row, unsettled, that Track no longer reads", func(t *testing.T, f fixture) {
			x := finishedBeforeStop(t, f)
			f.w.exec(t, `UPDATE media_jobs SET task_stopped = 1 WHERE job_id = ?`, x.JobID)
		}},
		{"I10", "a job answered done that fails once its task stops", func(t *testing.T, f fixture) {
			x := finishedBeforeStop(t, f)
			f.w.exec(t, `UPDATE media_jobs SET state = 'failed', error = ?, settled = 1, task_stopped = 1, charged_ms = ?, ended_at = ? WHERE job_id = ?`,
				media.CodeEngineFailed, f.d.ChargedMS, f.d.EndedAt, x.JobID)
		}},
		{"I8", "an execution run on a refused revision", func(t *testing.T, f fixture) {
			k := media.ClassKey{Preset: audio, Class: media.ClassShort}
			f.w.engine.Misconfigure(k, "depends_on")
			f.w.engine.Script(mediatest.RunRejectedFinal)
			if _, err := f.w.rec.Run(ctx, media.RunRequest{Execution: strings.Repeat("a", 32), Class: k}); err == nil {
				t.Fatal("the scripted rejection did not happen")
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.inv+" "+c.name, func(t *testing.T) {
			f := cleanFixture(t)
			c.mutate(t, f)
			check(f.w)
			var ids []string
			for _, v := range f.w.violations {
				ids = append(ids, invariantOf(v))
			}
			if len(ids) != 1 || ids[0] != c.inv {
				t.Fatalf("violations %v, want exactly %s", f.w.violations, c.inv)
			}
		})
	}
}

// finishedBeforeStop puts the fixture's done row back to how it was before
// its task's stop was recorded: done, unsettled, holding its place.
func finishedBeforeStop(t *testing.T, f fixture) row {
	t.Helper()
	f.w.exec(t, `UPDATE media_jobs SET settled = 0, task_stopped = 0, charged_ms = 0, ended_at = 0 WHERE job_id = ?`, f.d.JobID)
	f.w.prev = map[string]row{} // the fixture is rebuilt here, not changed by the job table
	f.w.clean(t)
	return f.d
}

// payloadFor is a Run payload for row r's execution as the job table
// writes its limits (I8, grant): r's grant and the deployment's
// maximums, edited by mutate when it is not nil.
func (w *world) payloadFor(t *testing.T, r row, mutate func(*media.JobLimits)) []byte {
	t.Helper()
	l := media.JobLimits{GrantedMS: r.GrantedS * 1000, MaxMS: w.limits.AudioMax.Milliseconds()}
	if r.Preset == video {
		l.MaxMS, l.MaxHDRMS, l.MaxHiMS = w.limits.VideoMax.Milliseconds(), w.limits.MaxHDR().Milliseconds(), w.limits.VideoMaxHi.Milliseconds()
	}
	if mutate != nil {
		mutate(&l)
	}
	b, err := json.Marshal(media.Payload{V: media.PayloadVersion, Execution: r.Execution, Preset: r.Preset, Limits: l})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// settledFailed is a video row of class that failed engine_failed and
// settled at weight, charged 1 s, with no task ever observed (so I3's
// charge checks pass and only the weight is in question).
func settledFailed(f fixture, class string, weight int64) row {
	x := f.q
	x.Key, x.Class = "uploads/clip-5.mov", class
	x.JobID = media.JobID(x.Key, x.ETag, video, class)
	x.State, x.Error, x.Execution = "failed", media.CodeEngineFailed, strings.Repeat("6", 32)
	x.GrantedS, x.DeadlineS, x.ChargedMS, x.Settled, x.TaskStopped = 600, 900, 1000, true, true
	x.EndedAt, x.WeightTenths = f.w.now.UnixMilli(), weight
	return x
}

func (w *world) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	res, err := w.db.Exec(q, args...)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("%s touched %d rows", q, n)
	}
}

// progressFixture is a clean world with one failed row whose cleanup is
// due (its result object and outputs present) and one cleaned failed row
// that ended past FailedRetention.
type progressFixture struct {
	w             *world
	due, prunable row
}

func newProgressFixture(t *testing.T) progressFixture {
	t.Helper()
	w := newWitness(t, "", nil)
	w.now = w.now.Add(media.FailedRetention + 48*time.Hour)
	rec := w.stores.recs[shop]
	now := w.now.UnixMilli()
	base := row{Account: shop.Account, App: shop.App, Incarnation: rec.Incarnation, Bucket: rec.Bucket,
		Preset: video, Class: media.ClassShort, Bytes: 1 << 20, ETag: strings.Repeat("e", 32),
		State: "failed", Error: media.CodeEngineFailed, TaskStopped: true, Settled: true, GrantedS: 600, DeadlineS: 900}
	// No ECS record and no rejection: charged the full bound, so I3 holds.
	d := base
	d.Key, d.Execution = "uploads/clip-1.mov", strings.Repeat("4", 32)
	d.JobID = media.JobID(d.Key, d.ETag, video, media.ClassShort)
	d.SubmittedAt, d.DispatchedAt, d.ChargedMS, d.EndedAt, d.CleanupDue = now, now, 930000, now, now
	w.codecSucceedsAt(d.Execution, d.Bucket, media.OutputPrefix(d.Key, d.ETag, video, d.Execution), 1000)
	p := base
	p.Key, p.Execution = "uploads/clip-2.mov", strings.Repeat("5", 32)
	p.JobID = media.JobID(p.Key, p.ETag, video, media.ClassShort)
	old := w.now.Add(-media.FailedRetention - time.Hour).UnixMilli()
	p.SubmittedAt, p.DispatchedAt, p.ChargedMS, p.EndedAt = old, old, 930000, old
	w.insertRow(d)
	w.insertRow(p)
	w.clean(t)
	return progressFixture{w: w, due: d, prunable: p}
}

// TestProgressChecksCatchNoOps: P1 and P2 report a Cleanup or Prune that
// answers nil and does nothing, and a Cleanup that deletes the objects
// but never clears cleanup_due (the guard argument-order bug Task 2's
// first draft had); the job table's own Cleanup and Prune pass them.
func TestProgressChecksCatchNoOps(t *testing.T) {
	cases := []struct {
		inv  string
		name string
		run  func(f progressFixture) error
	}{
		{"P1", "a Cleanup that does nothing", func(f progressFixture) error {
			return f.w.checkCleanup(func() error { return nil })
		}},
		{"P1", "a Cleanup that deletes but never clears cleanup_due", func(f progressFixture) error {
			return f.w.checkCleanup(func() error {
				d := f.due
				if err := f.w.grants.DeleteResult(ctx, d.Execution); err != nil {
					return err
				}
				var keys []string
				for _, n := range media.OutputNames(d.Preset) {
					keys = append(keys, media.OutputPrefix(d.Key, d.ETag, d.Preset, d.Execution)+n)
				}
				return f.w.grants.DeleteOutputs(ctx, d.Bucket, keys)
			})
		}},
		{"P2", "a Prune that does nothing", func(f progressFixture) error {
			return f.w.checkPrune(func() error { return nil })
		}},
		{"", "the job table's Cleanup", func(f progressFixture) error {
			return f.w.checkCleanup(func() error { return f.w.jobs.Cleanup(ctx, f.w.now) })
		}},
		{"", "the job table's Prune", func(f progressFixture) error {
			return f.w.checkPrune(func() error { return f.w.jobs.Prune(ctx, f.w.now) })
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newProgressFixture(t)
			if err := c.run(f); err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, v := range f.w.violations {
				ids = append(ids, invariantOf(v))
			}
			switch {
			case c.inv == "" && len(ids) != 0:
				t.Fatalf("violations %v, want none", f.w.violations)
			case c.inv != "" && (len(ids) != 1 || ids[0] != c.inv):
				t.Fatalf("violations %v, want exactly %s", f.w.violations, c.inv)
			}
		})
	}
}

// TestWitnessGivenUpExecutionCleanedOnce (spec §11 A8; Astra round 2,
// P2-1): a task that never starts sends its row back to queued with its
// execution's cleanup duty in prior_execution. Cleaned at its grant bound,
// a leaked PUT through its transfers is refused and R1 holds. A cleanup
// run early, before the transfers expire, clears every trace of the
// execution from the row, and a leaked PUT then recreates its objects: R1
// must still see them, from the grant alone.
func TestWitnessGivenUpExecutionCleanedOnce(t *testing.T) {
	for _, early := range []bool{false, true} {
		name := "at the grant bound"
		if early {
			name = "too early"
		}
		t.Run(name, func(t *testing.T) {
			w := newWitness(t, "", nil)
			w.object(shop, "uploads/clip.mov", 10<<20)
			job := w.submit(t, shop, "uploads/clip.mov", video, "")
			w.launch(t, w.mustDispatch(t, job.Class))
			first := w.rowOf(t, shop, job.ID)
			x := first.Execution
			if err := w.engine.FailStart(w.taskOf(t, x).ARN, w.now); err != nil {
				t.Fatal(err)
			}
			w.track(t)
			r := w.rowOf(t, shop, job.ID)
			if r.State != "queued" || r.PriorExecution != x || r.PriorCleanupDue == 0 {
				t.Fatalf("after the start failure: %s, prior %q due %d", r.State, shortID(r.PriorExecution), r.PriorCleanupDue)
			}
			if early {
				// A cleanup that does not wait for the grant.
				w.exec(t, `UPDATE media_jobs SET prior_cleanup_due = ? WHERE job_id = ?`, w.now.UnixMilli(), job.ID)
			} else {
				w.now = time.UnixMilli(r.PriorCleanupDue)
			}
			if err := w.jobs.Cleanup(ctx, w.now); err != nil {
				t.Fatal(err)
			}
			if r := w.rowOf(t, shop, job.ID); r.PriorExecution != "" || r.PriorCleanupDue != 0 {
				t.Fatalf("the duty is still %q due %d", shortID(r.PriorExecution), r.PriorCleanupDue)
			}
			tr := w.transfers[x]
			errResult := w.grants.Put(tr.URL(tr.Result), []byte("leaked"))
			errOutput := w.grants.Put(tr.URL(tr.Outputs[0]), []byte("leaked"))
			check(w)
			if !early {
				if !errors.Is(errResult, media.ErrDenied) || !errors.Is(errOutput, media.ErrDenied) {
					t.Fatalf("leaked PUTs after the bound: %v, %v; want refused", errResult, errOutput)
				}
				if len(w.violations) != 0 {
					t.Fatalf("violations %v, want none", w.violations)
				}
				return
			}
			if errResult != nil || errOutput != nil {
				t.Fatalf("leaked PUTs inside the grant: %v, %v; want accepted", errResult, errOutput)
			}
			if len(w.violations) != 1 || invariantOf(w.violations[0]) != "R1" {
				t.Fatalf("violations %v, want exactly R1", w.violations)
			}
		})
	}
}
