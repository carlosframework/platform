package mediajobs

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// The invariants, verbatim from spec §5.3 and plan 2 Task 1:
//
//   - I1. Discoverable. Every job that is not terminal and settled is a
//     queued or running row, or a done one whose task has yet to stop
//     (A11), and the pass finds work only by querying rows. Checked: such
//     a row's state is one of those, a done one holding its task's ARN
//     with task_stopped 0, and every
//     task ECS shows running belongs to a row with that execution and
//     task_stopped 0, and no execution is Run more than GrantMintSlack
//     after its row's dispatch (a stalled launch the row's recovery and
//     cleanup bounds no longer cover).
//   - I2. Charged exactly once. settled goes from false to true in the
//     transaction that writes charged_ms and the terminal state, and
//     nothing writes charged_ms afterwards; a row done before its task
//     stopped settles in the transaction that writes charged_ms (A11).
//     Checked: a settled row is terminal (I1 holds the converse, bar such
//     a row); no charge on an unsettled row; a settled row's state,
//     charged_ms, source_ms, error and weight_tenths never change.
//   - I3. Never undercharged. charged_ms is at least the time ECS reports
//     the task ran, or the row's full bound when ECS cannot say. Amended
//     by A5: this holds for a row whose task was observed (it settled
//     with a task ARN), checked against the last record ECS showed for
//     the execution, kept after it expires, and with none the full bound.
//     A row engine_lost with an ARN is charged exactly its full bound, as
//     before; one with none is charged 0. A row is never settled without
//     an ARN after the job table was shown its task (an ARN from Run, or
//     ListByStartedBy found it). A row that gives its execution up
//     uncharged (back to queued) had no task of it that ran (branch
//     review round 1, P2-1).
//   - I4. Obligations retained. A row that is unsettled, has cleanup_due
//     set, or has task_stopped false is never deleted.
//   - I5. One execution. A done row's outputs are the keys of its own
//     execution_id, and no other execution ever held a request for them.
//     Checked also: they were never deleted, and no execution's outputs
//     are granted more than GrantMintSlack after its row's dispatch (a PUT
//     could then land after the row's cleanup deleted the outputs).
//   - I6. Capacity. The number of rows with a dispatched execution and
//     task_stopped false never exceeds the dispatch cap, whatever their
//     state or retirement: per class, deployment-wide and per account.
//   - I7. Store lifetime. No row is admitted, dispatched or committed
//     against a store incarnation other than its own, and a store is not
//     destroyed while one of its rows has task_stopped false.
//   - I8. Allowance. For every account with a limit, charged plus
//     reserved this UTC month never exceeds twice the limit, in units,
//     with a done row charged w × source_ms. Every settled row's charge
//     is at least 0 and at most its reservation, and no execution is
//     dispatched or run on a revision the fake engine marks misconfigured.
//     The weights are spec §11 A7's (Paul's option A, 2026-11-20), stated
//     here from the spec and not from the job table: a running row is
//     reserved at its class's weight, 2 for a long video (its source may
//     be above 1080p), 1 for a short video (which never converts one) and
//     0.1 for audio; a settled row is charged at the weight its row
//     stores, which is never above that reservation weight and is 2 only
//     on a long video whose codec reported a source above 1080p.
//   - I8 (grant, spec §7.3, §11 A2 and A9). Every dispatched row's
//     granted_s is at most its class's granted figure (the deployment's
//     video_max or audio_max on a long row) and its deadline_s at most
//     its class's deadline, so no reservation passes what its class can
//     cost; a done row's source_ms is at most its granted_s, so its
//     charge is at most w × granted_s. Every Run that was not rejected
//     carries the row's grant and the deployment's maximums in its
//     payload: GrantedMS is granted_s, so the codec converts and reports
//     no more than was reserved, and MaxMS, MaxHDRMS and MaxHiMS are the
//     configured duration maximums for the preset.
//   - I3 (weight). A charged row settles at weight 2 exactly when it is a
//     long video and the job table read, in the step it settled, a result
//     whose source facts its codec wrote above 1080p. Any other charged
//     row settles at its preset's weight at or below 1080p: one that
//     settled without reading a result (retired before the read,
//     engine_lost), one whose result had no facts or did not parse, and
//     every short video. The read is recorded by recGrants.ReadResult, so
//     a row retired after its result was read (commitDone's retired
//     fallback) is held to weight 2 and one retired before it to 1.
//   - I9. No release while a task might exist (whole-branch review round
//     2, A5). A row frees its place (task_stopped false to true) only when
//     ECS's record shows its task stopped, or no Run of its execution
//     could have made a task (none was made, or it was definitively
//     rejected), or it settles engine_lost past its bound; it goes back to
//     queued only on the first two. A done row past the same bound is
//     freed as engine_lost would be, still done (A11). Each execution is
//     Run at most once.
//   - I10. Done is an answer (§11 A11). A row that is done before its task
//     stopped stays done, with the same execution, result, source_ms and
//     weight, whatever its task does afterwards; once it has settled, I2
//     holds it.
//
//   - R1. Results never outlive their job (spec §5.3, §5.4, §11 A8; drills
//     F1). A result object or output the job table's cleanup deleted is
//     never there again, whatever a leaked transfer of its execution
//     sends afterwards (the leaked-put action). The fake's PUT is atomic,
//     checked for expiry and completed at once, so R1 covers requests
//     begun after cleanup; one begun before the grant bound and completing
//     after it is A8's stated residual, which this model cannot play.
//   - R2. Every sent execution keeps a cleanup duty (§11 A8; Astra round 1
//     P2-3). An execution whose RunTask was called, rejected or not, and
//     that no row still runs, is either cleaned (its result deleted by the
//     job table's cleanup) or holds a duty: cleanup_due on the row that
//     holds it, or prior_cleanup_due on the row that gave it up.
//
// Two progress checks run around each cleanup and prune action, since a
// nil error is not proof of work (a Cleanup whose UPDATE matched nothing
// passed every invariant above):
//
//   - P1. Cleanup progress. With deletes that succeed, every row whose
//     cleanup was due (cleanup_due in (0, now], task_stopped) has
//     cleanup_due 0 after Cleanup, its result object is gone, and its
//     three outputs are gone unless it is done.
//   - P2. Prune progress. Every row Prune may delete (settled, stopped,
//     cleaned, retired or failed, ended FailedRetention ago) is gone after
//     it, and every other row is still there.
//
// MODEL is the simulation's own consistency; ERR an error the job table
// answered that the fakes did not cause.

// row is one media_jobs row as raw SQL reads it.
type row struct {
	Account, App, Incarnation, JobID, Key, ETag string
	Bytes                                       int64
	Preset, Class, Bucket, State                string
	SubmittedAt                                 int64
	Execution, TaskARN                          string
	DispatchedAt, GrantedS, DeadlineS           int64
	TaskStopped                                 bool
	StartFailures                               int
	ChargedMS                                   int64
	Settled                                     bool
	SourceMS                                    int64
	Result, Error                               string
	CleanupDue, RetiredAt, EndedAt              int64
	WeightTenths                                int64
	PriorExecution                              string
	PriorCleanupDue                             int64
}

const rowColumns = `account, app, incarnation, job_id, key, etag, bytes, preset, class, bucket, state, submitted_at,
	execution_id, task_arn, dispatched_at, granted_s, deadline_s, task_stopped, start_failures, charged_ms,
	settled, source_ms, result, error, cleanup_due, retired_at, ended_at, weight_tenths,
	prior_execution, prior_cleanup_due`

func (r row) id() string {
	return r.Account + "/" + r.App + "/" + r.Incarnation + "/" + r.JobID
}

func (r row) app() appRef { return appRef{r.Account, r.App} }

func (r row) terminal() bool { return r.State == "done" || r.State == "failed" }

// readRows reads every row, ordered by its key.
func (w *world) readRows() []row {
	rs, err := w.db.Query(`SELECT ` + rowColumns + ` FROM media_jobs ORDER BY account, app, incarnation, job_id`)
	if err != nil {
		w.fail("MODEL", "read rows: %v", err)
		return nil
	}
	defer rs.Close()
	var out []row
	for rs.Next() {
		var r row
		if err := rs.Scan(&r.Account, &r.App, &r.Incarnation, &r.JobID, &r.Key, &r.ETag, &r.Bytes, &r.Preset, &r.Class, &r.Bucket, &r.State, &r.SubmittedAt,
			&r.Execution, &r.TaskARN, &r.DispatchedAt, &r.GrantedS, &r.DeadlineS, &r.TaskStopped, &r.StartFailures, &r.ChargedMS,
			&r.Settled, &r.SourceMS, &r.Result, &r.Error, &r.CleanupDue, &r.RetiredAt, &r.EndedAt, &r.WeightTenths,
			&r.PriorExecution, &r.PriorCleanupDue); err != nil {
			w.fail("MODEL", "scan row: %v", err)
			return nil
		}
		out = append(out, r)
	}
	if err := rs.Err(); err != nil {
		w.fail("MODEL", "read rows: %v", err)
	}
	return out
}

// insertRow writes a row directly (the checker's witnesses and fixtures).
func (w *world) insertRow(r row) {
	_, err := w.db.Exec(`INSERT INTO media_jobs (`+rowColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.Account, r.App, r.Incarnation, r.JobID, r.Key, r.ETag, r.Bytes, r.Preset, r.Class, r.Bucket, r.State, r.SubmittedAt,
		r.Execution, r.TaskARN, r.DispatchedAt, r.GrantedS, r.DeadlineS, r.TaskStopped, r.StartFailures, r.ChargedMS,
		r.Settled, r.SourceMS, r.Result, r.Error, r.CleanupDue, r.RetiredAt, r.EndedAt, r.WeightTenths,
		r.PriorExecution, r.PriorCleanupDue)
	if err != nil {
		panic(fmt.Sprintf("insert row: %v", err))
	}
}

// The weights in tenths, from spec §7.3 and §11 A7, written out here so
// the checker does not take them from the code it checks.
const (
	simVideoWeight   = 10 // a video minute at or below 1080p
	simVideoHiWeight = 20 // a video minute above 1080p (Paul's option A)
	simAudioWeight   = 1  // an audio minute
)

// baseWeight is a preset's weight at or below 1080p.
func baseWeight(preset string) int64 {
	switch preset {
	case media.PresetVideo720p:
		return simVideoWeight
	case media.PresetAudioAAC:
		return simAudioWeight
	}
	return 0
}

// reserveWeight is the weight a running row is reserved at: the most its
// class can charge. Only the long video class converts a source above
// 1080p.
func reserveWeight(r row) int64 {
	if r.Preset == media.PresetVideo720p && r.Class == media.ClassLong {
		return simVideoHiWeight
	}
	return baseWeight(r.Preset)
}

// reservation is what a dispatched row may cost at most, in units:
// w × max(granted_s, deadline_s + stop grace), in milliseconds, w its
// reservation weight.
func reservation(r row) int64 {
	if r.Execution == "" {
		return 0
	}
	ms := r.GrantedS * 1000
	if b := (r.DeadlineS + int64(media.StopGrace/time.Second)) * 1000; b > ms {
		ms = b
	}
	return reserveWeight(r) * ms
}

// chargedWeight is the weight a settled row's charge is read at: the
// weight it stores, or its preset's base weight for a row that stores
// none (settled before the column, or charged nothing).
func chargedWeight(r row) int64 {
	if r.WeightTenths > 0 {
		return r.WeightTenths
	}
	return baseWeight(r.Preset)
}

// charge is a settled row's charge in units: w × source_ms for done,
// w × charged_ms otherwise, w its charged weight.
func charge(r row) int64 {
	ms := r.ChargedMS
	if r.State == "done" {
		ms = r.SourceMS
	}
	if ms > math.MaxInt64/simVideoHiWeight {
		return math.MaxInt64 // never wraps to a small figure
	}
	return chargedWeight(r) * ms
}

// satAdd adds without wrapping past math.MaxInt64.
func satAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func monthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// check evaluates I1 to I10 and keeps the snapshot the cross-step checks
// (I2, I4, and I7's transitions) compare against.
func check(w *world) {
	rows := w.readRows()
	cur := map[string]row{}
	for _, r := range rows {
		cur[r.id()] = r
	}
	byExec := map[string]row{}
	for _, r := range rows {
		if r.Execution != "" {
			byExec[r.Execution] = r
		}
	}
	tasks := w.engine.Tasks()
	shown := map[string]bool{} // executions ECS still has a record of
	for _, t := range tasks {
		w.ecs[t.StartedBy] = t
		shown[t.StartedBy] = true
	}

	// I1.
	for _, r := range rows {
		finished := r.State == "done" && !r.TaskStopped && r.TaskARN != ""
		if !(r.terminal() && r.Settled) && r.State != "queued" && r.State != "running" && !finished {
			w.fail("I1", "row %s is %q, settled %v, task_stopped %v: not terminal and settled, yet no query of the pass finds it", shortID(r.JobID), r.State, r.Settled, r.TaskStopped)
		}
	}
	for _, t := range tasks {
		if t.Stopped {
			continue
		}
		if r, ok := byExec[t.StartedBy]; !ok || r.TaskStopped {
			w.fail("I1", "task %s runs, and no row with task_stopped 0 holds its execution", t.ARN)
		}
	}

	// I2.
	for _, r := range rows {
		if r.Settled && !r.terminal() {
			w.fail("I2", "row %s is %q with settled %v", shortID(r.JobID), r.State, r.Settled)
		}
		if !r.Settled && r.ChargedMS != 0 {
			w.fail("I2", "row %s is charged %d ms before it settled", shortID(r.JobID), r.ChargedMS)
		}
	}
	for id, p := range w.prev {
		if !p.Settled {
			continue
		}
		if r, ok := cur[id]; ok && (!r.Settled || r.State != p.State || r.ChargedMS != p.ChargedMS || r.SourceMS != p.SourceMS || r.Error != p.Error || r.WeightTenths != p.WeightTenths || r.Execution != p.Execution || r.Result != p.Result) {
			w.fail("I2", "settled row %s changed: %s %d ms (source %d, %q, weight %d) became %s %d ms (source %d, %q, weight %d), settled %v",
				shortID(p.JobID), p.State, p.ChargedMS, p.SourceMS, p.Error, p.WeightTenths, r.State, r.ChargedMS, r.SourceMS, r.Error, r.WeightTenths, r.Settled)
		}
	}

	checkAnswers(w, rows, cur, shown)

	// I3.
	for _, r := range rows {
		if !r.Settled || !r.terminal() || r.Execution == "" {
			continue
		}
		t, seen := w.ecs[r.Execution]
		bound := (r.DeadlineS + int64(media.StopGrace/time.Second)) * 1000
		if p, had := w.prev[r.id()]; had && !p.Settled && r.Error == media.CodeEngineLost {
			if r.TaskARN == "" {
				w.events["engine-lost-unobserved"]++
			} else {
				w.events["engine-lost-observed"]++
			}
		}
		switch {
		case seen && !t.Stopped:
			w.fail("I3", "row %s settled at %d ms while its task %s still runs", shortID(r.JobID), r.ChargedMS, t.ARN)
		case r.TaskARN == "" && w.observed[r.Execution]:
			w.fail("I3", "row %s settled %s with no ARN, though the job table was shown its task", shortID(r.JobID), r.State)
		case r.TaskARN == "" && r.Error == media.CodeEngineLost && r.ChargedMS != 0:
			w.fail("I3", "row %s is engine_lost with no task observed, charged %d ms, want 0", shortID(r.JobID), r.ChargedMS)
		case r.TaskARN == "":
			// No task observed: nothing to charge. A task that ran unseen
			// by every recovery read is the one undercharge A5 accepts.
		case r.Error == media.CodeEngineLost && r.ChargedMS != bound:
			w.fail("I3", "row %s is engine_lost with its task observed, charged %d ms, want its full bound %d ms", shortID(r.JobID), r.ChargedMS, bound)
		case seen && !t.StartedAt.IsZero():
			if ran := t.StoppedAt.Sub(t.StartedAt).Milliseconds(); r.ChargedMS < ran {
				w.fail("I3", "row %s charged %d ms, ECS reports %d ms", shortID(r.JobID), r.ChargedMS, ran)
			}
		case !seen:
			// A done row whose record expired after the checker saw its stop
			// is above: its full bound is TestDoneBeforeItsTaskStops's.
			if r.ChargedMS < bound {
				w.fail("I3", "row %s charged %d ms, ECS cannot say, full bound %d ms", shortID(r.JobID), r.ChargedMS, bound)
			}
		}
	}

	// I3, never started: a row that gives its execution up and goes back
	// to queued (a launch rejected or cancelled, or a task that never
	// started) is charged nothing, so no task of that execution may ever
	// have run.
	for id, p := range w.prev {
		r, ok := cur[id]
		if !ok || p.Execution == "" || p.Settled || r.Execution == p.Execution {
			continue
		}
		if t, seen := w.ecs[p.Execution]; seen && !t.StartedAt.IsZero() {
			w.fail("I3", "row %s gave up execution %s uncharged, though its task %s ran", shortID(p.JobID), shortID(p.Execution), t.ARN)
		}
	}

	// I9.
	for id, p := range w.prev {
		r, ok := cur[id]
		if !ok || p.Execution == "" || p.TaskStopped || !r.TaskStopped {
			continue
		}
		t, seen := w.ecs[p.Execution]
		stopped := seen && t.Stopped
		noTask := !w.mayExist[p.Execution]
		lost := (r.Error == media.CodeEngineLost || p.State == "done") && w.now.After(lostBound(p))
		// lost is a failed row, or one done already, so a row back to queued needs stopped or
		// noTask.
		if !stopped && !noTask && !lost {
			w.fail("I9", "row %s freed its place (%s %q) while a task of execution %s might exist, before its bound", shortID(p.JobID), r.State, r.Error, shortID(p.Execution))
		}
		if r.State == "queued" {
			w.events["requeued"]++
		}
	}
	runs := map[string]int{}
	for _, r := range w.runs {
		if runs[r.Execution]++; runs[r.Execution] == 2 {
			w.fail("I9", "execution %s was Run more than once", shortID(r.Execution))
		}
	}

	// I3 (weight) and I8 (weight): the weight a charged row settles at.
	// A row first seen settled, or done, takes the reads of this step as
	// the ones its settlement made.
	for _, r := range rows {
		if !r.terminal() || r.Execution == "" {
			continue
		}
		if p, had := w.prev[r.id()]; !had || !p.terminal() {
			w.readAtEnd[r.Execution] = w.readNow[r.Execution]
		}
		if r.State != "done" && r.ChargedMS == 0 {
			continue
		}
		longVideo := r.Preset == media.PresetVideo720p && r.Class == media.ClassLong
		reportedHi := w.reported[r.Execution] && w.hi[r.Execution]
		want := baseWeight(r.Preset)
		if longVideo && reportedHi && w.readAtEnd[r.Execution] {
			want = simVideoHiWeight
		}
		got := chargedWeight(r)
		switch {
		case got > reserveWeight(r):
			w.fail("I8", "row %s %s is charged at weight %d, over its class's reservation weight %d", shortID(r.JobID), r.State, got, reserveWeight(r))
		case got == simVideoHiWeight && !(longVideo && reportedHi):
			w.fail("I8", "row %s %s is charged at weight %d, and no long-class result reported a source above 1080p", shortID(r.JobID), r.State, got)
		case got != want:
			w.fail("I3", "row %s %s %q is charged at weight %d, want %d from the result its settlement read", shortID(r.JobID), r.State, r.Error, got, want)
		}
		if p, had := w.prev[r.id()]; had && !p.terminal() {
			switch {
			case got == simVideoHiWeight:
				w.events["charged-above-1080p"]++
			case reportedHi && !longVideo:
				w.events["above-1080p-on-short"]++
			}
		}
	}

	// I4.
	for id, p := range w.prev {
		if _, ok := cur[id]; ok {
			continue
		}
		if !p.Settled || p.CleanupDue != 0 || p.PriorCleanupDue != 0 || !p.TaskStopped {
			w.fail("I4", "row %s was deleted while settled %v, cleanup_due %d, prior_cleanup_due %d, task_stopped %v", shortID(p.JobID), p.Settled, p.CleanupDue, p.PriorCleanupDue, p.TaskStopped)
		}
	}

	// I5.
	deleted := map[string]bool{}
	for _, k := range w.grants.Deleted {
		deleted[k] = true
	}
	for _, r := range rows {
		if r.State != "done" {
			continue
		}
		var res media.Result
		if err := json.Unmarshal([]byte(r.Result), &res); err != nil || res.Execution != r.Execution {
			w.fail("I5", "done row %s has no result of its own execution (%v)", shortID(r.JobID), err)
			continue
		}
		names := map[string]bool{}
		for _, o := range res.Outputs {
			names[o.Name] = true
		}
		for _, n := range media.OutputNames(r.Preset) {
			if !names[n] {
				w.fail("I5", "done row %s lacks output %s", shortID(r.JobID), n)
				continue
			}
			k := r.Bucket + "/" + media.OutputPrefix(r.Key, r.ETag, r.Preset, r.Execution) + n
			if g := w.grants.Granted[k]; len(g) != 1 || g[0] != r.Execution {
				w.fail("I5", "done row %s output %s was granted to %d executions", shortID(r.JobID), n, len(g))
			}
			if deleted[k] {
				w.fail("I5", "done row %s output %s was deleted", shortID(r.JobID), n)
			}
		}
	}

	// I6.
	deployment := map[string]int{}
	account := map[string]int{}
	for _, r := range rows {
		if r.Execution != "" && !r.TaskStopped {
			deployment[r.Class]++
			account[r.Account+"/"+r.Class]++
		}
	}
	caps := map[string][2]int{media.ClassShort: {w.limits.Short, w.limits.AccountShort}, media.ClassLong: {w.limits.Long, w.limits.AccountLong}}
	for _, class := range []string{media.ClassShort, media.ClassLong} {
		if n := deployment[class]; n > caps[class][0] {
			w.fail("I6", "%d %s rows hold places, cap %d", n, class, caps[class][0])
		}
		for _, a := range accounts {
			if n := account[a+"/"+class]; n > caps[class][1] {
				w.fail("I6", "%s holds %d %s places, cap %d", a, n, class, caps[class][1])
			}
		}
	}

	// I7.
	store := func(r row) (string, bool) {
		rec := w.stores.recs[r.app()]
		if rec == nil || !rec.Exists {
			return "", false
		}
		return rec.Incarnation, true
	}
	for _, r := range rows {
		inc, ok := store(r)
		if !r.TaskStopped && (!ok || inc != r.Incarnation) {
			w.fail("I7", "row %s's task may still run, and its store incarnation is gone", shortID(r.JobID))
		}
		p, had := w.prev[r.id()]
		var what string
		switch {
		case !had:
			what = "admitted"
		case r.State == "running" && r.Execution != "" && r.Execution != p.Execution:
			what = "dispatched"
		case r.State == "done" && p.State != "done":
			what = "committed"
		}
		if what != "" && (!ok || inc != r.Incarnation) {
			w.fail("I7", "row %s was %s against an incarnation that is not its store's", shortID(r.JobID), what)
		}
		if what == "dispatched" {
			if err := w.engine.CheckRevision(ctx, media.ClassKey{Preset: r.Preset, Class: r.Class}); err != nil {
				w.fail("I8", "row %s was dispatched while its class's revision is refused: %v", shortID(r.JobID), err)
			}
		}
	}
	for _, d := range w.destroyed {
		if d.Live > 0 {
			w.fail("I7", "store %s (%s) was destroyed with %d rows whose task may still run", d.App, shortID(d.Incarnation), d.Live)
		}
	}
	w.destroyed = nil

	// I8.
	month := monthStart(w.now)
	next := month.AddDate(0, 1, 0)
	used := map[string]int64{}
	for _, r := range rows {
		switch {
		case r.Settled && r.EndedAt >= month.UnixMilli() && r.EndedAt < next.UnixMilli():
			used[r.Account] = satAdd(used[r.Account], charge(r))
		case !r.Settled && (r.State == "running" || r.State == "done"):
			used[r.Account] = satAdd(used[r.Account], reservation(r))
		}
		if r.Settled {
			if c, res := charge(r), reservation(r); c < 0 || c > res {
				w.fail("I8", "row %s %s is charged %d units, reservation %d", shortID(r.JobID), r.State, c, res)
			}
		}
	}
	checkGrants(w, rows)
	for _, a := range accounts {
		if limit := w.allowance[a]; limit > 0 {
			if most := 2 * limit * 600000; used[a] > most {
				w.fail("I8", "%s has %d units charged and reserved in %s, twice its limit is %d", a, used[a], month.Format("2006-01"), most)
			}
		}
	}
	for i := range w.runs {
		if r := &w.runs[i]; !r.Checked {
			r.Checked = true
			if r.Misconfigured != "" {
				w.fail("I8", "an execution of %s was run on a revision refused for %s", r.Class, r.Misconfigured)
			}
			if row, ok := byExec[r.Execution]; ok && !r.Rejected {
				w.checkPayload(row)
			}
			if row, ok := byExec[r.Execution]; ok && r.At.Sub(time.UnixMilli(row.DispatchedAt)) > media.GrantMintSlack {
				w.fail("I1", "row %s's execution was run %s after its dispatch, past the %s the pass's bounds allow", shortID(row.JobID), r.At.Sub(time.UnixMilli(row.DispatchedAt)), media.GrantMintSlack)
			}
		}
	}
	for i := range w.grantLog {
		if g := &w.grantLog[i]; !g.Checked {
			g.Checked = true
			if row, ok := byExec[g.Execution]; ok && g.At.Sub(time.UnixMilli(row.DispatchedAt)) > media.GrantMintSlack {
				w.fail("I5", "row %s's outputs were granted %s after its dispatch, so a PUT could land after its cleanup", shortID(row.JobID), g.At.Sub(time.UnixMilli(row.DispatchedAt)))
			}
		}
	}

	checkCleanupDuties(w, rows)

	w.prev = cur
	w.readNow = map[string]bool{}
}

// checkAnswers checks I10 over cur, the rows by id, and counts how jobs
// done before their task stopped ended. shown is the executions ECS still
// has a record of.
func checkAnswers(w *world, rows []row, cur map[string]row, shown map[string]bool) {
	for id, p := range w.prev {
		r, ok := cur[id]
		if !ok || p.State != "done" || p.Settled {
			continue
		}
		if r.State != "done" || r.Error != "" || r.Execution != p.Execution || r.Result != p.Result || r.SourceMS != p.SourceMS || r.WeightTenths != p.WeightTenths {
			w.fail("I10", "row %s was answered done and became %s %q (source %d ms, weight %d, was %d ms, weight %d)",
				shortID(p.JobID), r.State, r.Error, r.SourceMS, r.WeightTenths, p.SourceMS, p.WeightTenths)
		}
		if !r.Settled {
			continue
		}
		t, seen := w.ecs[r.Execution]
		switch {
		case !shown[r.Execution]:
			w.events["finished-then-lost"]++
		case seen && !(t.CodecExit != nil && *t.CodecExit == media.ExitDone):
			w.events["finished-then-bad-exit"]++
		}
		if r.RetiredAt > 0 {
			w.events["finished-then-retired"]++
		}
	}
	for _, r := range rows {
		if r.State == "done" && !r.Settled && w.prev[r.id()].State != "done" {
			w.events["finished-before-stop"]++
		}
	}
}

// checkCleanupDuties checks R2 and R1 (spec §11 A8).
func checkCleanupDuties(w *world, rows []row) {
	// R2, in the order of the grant log: execution ids are random, so a
	// violation names the row, or the grant's place in the log.
	for i, g := range w.grantLog {
		x := g.Execution
		if len(w.engine.Requests(x)) == 0 || w.cleanedResults[x] {
			continue
		}
		held, duty, name := false, false, fmt.Sprintf("grant %d", i)
		for _, r := range rows {
			switch {
			case r.Execution == x:
				held, name = true, "row "+shortID(r.JobID)
				duty = !r.TaskStopped || r.CleanupDue > 0
			case r.PriorExecution == x:
				held, name = true, "row "+shortID(r.JobID)
				duty = r.PriorCleanupDue > 0
			}
		}
		if !held || !duty {
			w.fail("R2", "%s's execution was sent to RunTask and has no cleanup duty", name)
		}
	}

	// R1. Execution ids are random, so a violation names the row.
	// The objects are the grant's, recorded when it was minted, so the
	// check holds after a cleanup or a prune has removed every trace of
	// the execution from the rows.
	for i, g := range w.grantLog {
		x := g.Execution
		if _, ok := w.grants.Results[x]; ok && w.cleanedResults[x] {
			w.fail("R1", "grant %d's result object is back after its cleanup deleted it", i)
		}
		for _, k := range w.outputsOf[x] {
			if _, ok := w.grants.Objects[k]; ok && w.cleanedOutputs[k] {
				w.fail("R1", "grant %d's output %s is back after its cleanup deleted it", i, k[strings.LastIndex(k, "/")+1:])
			}
		}
	}
}

// cleanupDue reports whether a row's cleanup is due at now (P1).
func cleanupDue(r row, now time.Time) bool {
	return r.CleanupDue > 0 && r.CleanupDue <= now.UnixMilli() && r.TaskStopped
}

// pruneDue reports whether Prune may delete a row at now (P2), from the
// spec's rule, not the job table's query.
func pruneDue(r row, now time.Time) bool {
	return r.Settled && r.TaskStopped && r.CleanupDue == 0 && r.PriorCleanupDue == 0 && (r.RetiredAt > 0 || r.State == "failed") &&
		r.EndedAt < now.Add(-media.FailedRetention).UnixMilli()
}

// checkCleanup runs cleanup (the job table's, or a witness's stand-in) and
// checks P1 against the rows as they were before it. The fake's deletes
// never fail, so every due row must be cleaned.
func (w *world) checkCleanup(cleanup func() error) error {
	before := w.readRows()
	if err := cleanup(); err != nil {
		return err
	}
	after := map[string]row{}
	for _, r := range w.readRows() {
		after[r.id()] = r
	}
	for _, b := range before {
		if !cleanupDue(b, w.now) {
			continue
		}
		a, ok := after[b.id()]
		if !ok {
			w.fail("P1", "cleanup deleted row %s", shortID(b.JobID))
			continue
		}
		if a.CleanupDue != 0 {
			w.fail("P1", "row %s's cleanup was due and is still due after Cleanup", shortID(b.JobID))
		}
		if b.Execution == "" {
			continue
		}
		if _, ok := w.grants.Results[b.Execution]; ok {
			w.fail("P1", "row %s's result object survived its cleanup", shortID(b.JobID))
		}
		if b.State == "done" {
			continue
		}
		prefix := b.Bucket + "/" + media.OutputPrefix(b.Key, b.ETag, b.Preset, b.Execution)
		for _, n := range media.OutputNames(b.Preset) {
			if _, ok := w.grants.Objects[prefix+n]; ok {
				w.fail("P1", "%s row %s's output %s survived its cleanup", b.State, shortID(b.JobID), n)
			}
		}
	}
	// A given-up execution's duty, due before, is done after.
	for _, b := range before {
		if b.PriorCleanupDue == 0 || b.PriorCleanupDue > w.now.UnixMilli() {
			continue
		}
		if a, ok := after[b.id()]; ok && (a.PriorCleanupDue != 0 || a.PriorExecution != "") {
			w.fail("P1", "row %s's given-up execution is still due after Cleanup", shortID(b.JobID))
		}
		if _, ok := w.grants.Results[b.PriorExecution]; ok {
			w.fail("P1", "row %s's given-up execution's result survived its cleanup", shortID(b.JobID))
		}
		prefix := b.Bucket + "/" + media.OutputPrefix(b.Key, b.ETag, b.Preset, b.PriorExecution)
		for _, n := range media.OutputNames(b.Preset) {
			if _, ok := w.grants.Objects[prefix+n]; ok {
				w.fail("P1", "row %s's given-up execution's output %s survived its cleanup", shortID(b.JobID), n)
			}
		}
	}
	return nil
}

// checkPrune runs prune and checks P2 against the rows before it.
func (w *world) checkPrune(prune func() error) error {
	before := w.readRows()
	if err := prune(); err != nil {
		return err
	}
	after := map[string]bool{}
	for _, r := range w.readRows() {
		after[r.id()] = true
	}
	for _, b := range before {
		switch due := pruneDue(b, w.now); {
		case due && after[b.id()]:
			w.fail("P2", "row %s (%s, ended %s) may be pruned and was kept", shortID(b.JobID), b.State, time.UnixMilli(b.EndedAt).UTC().Format(time.RFC3339))
		case !due && !after[b.id()]:
			w.fail("P2", "row %s (%s) was pruned though the rule keeps it", shortID(b.JobID), b.State)
		}
	}
	return nil
}

// checkGrants is I8 (grant) over the rows: each dispatched row's grant and
// deadline within its class's figures, and a done row's source no longer
// than its grant.
func checkGrants(w *world, rows []row) {
	for _, r := range rows {
		if r.Execution == "" {
			continue
		}
		k := media.ClassKey{Preset: r.Preset, Class: r.Class}
		spec, ok := media.Class(k)
		if !ok {
			w.fail("I8", "row %s was dispatched in class %s, which has no row", shortID(r.JobID), k)
			continue
		}
		if most := w.limits.Granted(k).Milliseconds(); r.GrantedS*1000 > most {
			w.fail("I8", "row %s %s was granted %d s, over its class's %d ms", shortID(r.JobID), k, r.GrantedS, most)
		}
		if most := min(spec.Deadline, media.MaxDeadline).Milliseconds(); r.DeadlineS*1000 > most {
			w.fail("I8", "row %s %s has a deadline of %d s, over its class's %d ms", shortID(r.JobID), k, r.DeadlineS, most)
		}
		if r.State == "done" && r.SourceMS > r.GrantedS*1000 {
			w.fail("I8", "row %s is done with a %d ms source, longer than its %d s grant", shortID(r.JobID), r.SourceMS, r.GrantedS)
		}
	}
}

// checkPayload is I8 (grant) for one Run: the payload's limits are the
// row's grant and the deployment's duration maximums for its preset.
func (w *world) checkPayload(r row) {
	_, p, ok := w.lastRequest(r.Execution)
	if !ok {
		return // lastRequest reported a payload that does not decode
	}
	maxMS, hdrMS, hiMS := w.limits.AudioMax.Milliseconds(), int64(0), int64(0)
	if r.Preset == media.PresetVideo720p {
		maxMS, hdrMS, hiMS = w.limits.VideoMax.Milliseconds(), w.limits.MaxHDR().Milliseconds(), w.limits.VideoMaxHi.Milliseconds()
	}
	l := p.Limits
	if l.GrantedMS != r.GrantedS*1000 || l.MaxMS != maxMS || l.MaxHDRMS != hdrMS || l.MaxHiMS != hiMS {
		w.fail("I8", "execution %s's payload grants %d ms with maximums %d, %d and %d ms; its row was granted %d s, and the deployment's maximums are %d, %d and %d ms",
			shortID(r.Execution), l.GrantedMS, l.MaxMS, l.MaxHDRMS, l.MaxHiMS, r.GrantedS, maxMS, hdrMS, hiMS)
	}
}
