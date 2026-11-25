package console

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/media/mediatest"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
)

// mediaRow is one media_jobs row as the retirement tests read it, straight
// from the table (Lookup hides retired rows).
type mediaRow struct {
	incarnation, state, code    string
	retiredAt, endedAt, cleanup int64
	chargedMS                   int64
	settled, taskStopped        bool
}

func readMediaRows(t *testing.T, fx *consoleFixture, account, app, id string) []mediaRow {
	t.Helper()
	rows, err := fx.st.db.Query(`SELECT incarnation, state, error, retired_at, ended_at, cleanup_due, charged_ms, settled, task_stopped
		FROM media_jobs WHERE account = ? AND app = ? AND job_id = ?`, account, app, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []mediaRow
	for rows.Next() {
		var r mediaRow
		if err := rows.Scan(&r.incarnation, &r.state, &r.code, &r.retiredAt, &r.endedAt, &r.cleanup, &r.chargedMS, &r.settled, &r.taskStopped); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// mediaRowOf is the one row of id.
func (f *mediaDoorFixture) mediaRowOf(id string) mediaRow {
	f.t.Helper()
	rows := readMediaRows(f.t, f.consoleFixture, f.sqid, "titogo", id)
	if len(rows) != 1 {
		f.t.Fatalf("job %s: %d rows, want 1: %+v", id, len(rows), rows)
	}
	return rows[0]
}

// running submits key and drives it to a running task: the pass dispatches
// and launches it, the fake engine starts it, and the clock moves on 30 s.
func (f *mediaDoorFixture) running(key string) (id, arn string) {
	f.t.Helper()
	sub := f.submit(key)
	if sub.status != http.StatusAccepted {
		f.t.Fatalf("submit %s: %d %s", key, sub.status, sub.raw)
	}
	before := len(f.engine.Tasks())
	if err := f.srv.media.Pass(context.Background(), f.clock); err != nil {
		f.t.Fatal(err)
	}
	tasks := f.engine.Tasks()
	if len(tasks) != before+1 {
		f.t.Fatalf("pass started %d tasks, want 1", len(tasks)-before)
	}
	arn = tasks[len(tasks)-1].ARN
	if err := f.engine.Start(arn, f.clock); err != nil {
		f.t.Fatal(err)
	}
	f.clock = f.clock.Add(30 * time.Second)
	return sub.job.ID, arn
}

func (f *mediaDoorFixture) taskStopped(arn string) bool {
	f.t.Helper()
	for _, task := range f.engine.Tasks() {
		if task.ARN == arn {
			return task.Stopped
		}
	}
	f.t.Fatalf("no task %s", arn)
	return false
}

func (f *mediaDoorFixture) track() {
	f.t.Helper()
	if err := f.srv.media.Track(context.Background(), f.clock); err != nil {
		f.t.Fatal(err)
	}
}

// destroyPage posts the store destroy form for titogo's own store, through
// the passkey, and answers the page the redirect shows.
func (f *mediaDoorFixture) destroyPage(c *http.Client, csrf, confirm string) string {
	f.t.Helper()
	status, loc, body := postGated(f.t, f.consoleFixture, c, f.u("/apps/titogo/store/destroy"),
		url.Values{"csrf": {csrf}, "confirm": {confirm}})
	if status != http.StatusSeeOther || loc != f.path("/apps/titogo/settings/storage") {
		f.t.Fatalf("destroy = %d -> %q:\n%s", status, loc, body)
	}
	return flashAfter(f.t, f.consoleFixture, c, status, loc, body)
}

// owner signs Paul, the account's owner, into a browser: the fixture's
// last sign-in was alice, a member, for her CLI token.
func (f *mediaDoorFixture) owner() (*http.Client, string) {
	f.t.Helper()
	f.setUser("paul@keymail.dev")
	c := signInPaul(f.t, f.consoleFixture)
	return c, sessionToken(f.t, f.consoleFixture, c)
}

func (f *mediaDoorFixture) provisioner() *objstore.MemProvisioner {
	return f.srv.cfg.StoreProvisioner.(*objstore.MemProvisioner)
}

// The store standing: its record naming the bucket, and the bucket.
func (f *mediaDoorFixture) storeStanding(what string) {
	f.t.Helper()
	if rec := storedRecord(f.t, f.consoleFixture, "titogo"); rec == nil || rec.Provisioned == nil {
		f.t.Fatalf("%s: the store record went: %+v", what, rec)
	}
	if _, ok := f.provisioner().Buckets[f.bucket]; !ok {
		f.t.Fatalf("%s: bucket %s went", what, f.bucket)
	}
}

// mediaWorld is a console with a fake engine and grants on one clock, for
// rows seeded straight into media_jobs (no store needed).
type mediaWorld struct {
	fx     *consoleFixture
	clock  time.Time
	engine *mediatest.FakeEngine
}

func armMedia(fx *consoleFixture) *mediaWorld {
	m := &mediaWorld{fx: fx, clock: time.Now().UTC().Truncate(time.Millisecond)}
	now := func() time.Time { return m.clock }
	fx.srv.opNow = now
	m.engine = mediatest.NewFakeEngine(now)
	fx.srv.cfg.MediaEngine = m.engine
	fx.srv.cfg.MediaGrants = mediatest.NewFakeGrants(now)
	fx.srv.cfg.MediaRegion = "eu-west-1"
	fx.srv.cfg.MediaLimits = media.DefaultLimits()
	fx.srv.media = fx.srv.newMediaJobs()
	return m
}

func (m *mediaWorld) advance(d time.Duration) time.Time {
	m.clock = m.clock.Add(d)
	return m.clock
}

// task is a started task of the fake engine for the execution made of c.
func (m *mediaWorld) task(t *testing.T, c string) string {
	t.Helper()
	arn, err := m.engine.Run(context.Background(), media.RunRequest{Execution: strings.Repeat(c, 32), DeadlineS: 600, GrantExpiry: m.clock.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.engine.Start(arn, m.clock.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	return arn
}

func (m *mediaWorld) insert(t *testing.T, account, app, id, state, execution, taskARN string, stopped int) {
	t.Helper()
	if _, err := m.fx.st.db.Exec(`INSERT INTO media_jobs
		(account, app, incarnation, job_id, key, etag, bytes, preset, class, bucket, state, submitted_at,
		 execution_id, task_arn, dispatched_at, granted_s, deadline_s, task_stopped)
		VALUES (?, ?, 'inc', ?, 'uploads/a.mov', 'e', 1, 'video-720p', 'short', 'b', ?, ?, ?, ?, ?, 600, 600, ?)`,
		account, app, id, state, m.clock.UnixMilli(), execution, taskARN, m.clock.UnixMilli(), stopped); err != nil {
		t.Fatal(err)
	}
}

// seedQueuedAndRunning puts one queued and one running job (its task
// started) on account/app, with no store record behind them.
func (m *mediaWorld) seedQueuedAndRunning(t *testing.T, account, app string) (arn string) {
	t.Helper()
	arn = m.task(t, "r")
	m.insert(t, account, app, "q1", "queued", "", "", 1)
	m.insert(t, account, app, "r1", "running", strings.Repeat("r", 32), arn, 0)
	return arn
}

func (m *mediaWorld) stopped(arn string) bool {
	for _, task := range m.engine.Tasks() {
		if task.ARN == arn {
			return task.Stopped
		}
	}
	return false
}

// wantRetiredPair: the queued row failed retired uncharged, the running
// one retired with its task stopped.
func (m *mediaWorld) wantRetiredPair(t *testing.T, account, app, arn string) {
	t.Helper()
	if q := readMediaRows(t, m.fx, account, app, "q1"); len(q) != 1 || q[0].state != "failed" || q[0].code != media.CodeRetired || q[0].chargedMS != 0 {
		t.Fatalf("the queued row: %+v", q)
	}
	if r := readMediaRows(t, m.fx, account, app, "r1"); len(r) != 1 || r[0].retiredAt == 0 {
		t.Fatalf("the running row: %+v", r)
	}
	if !m.stopped(arn) {
		t.Fatal("the running task was not stopped")
	}
}

// TestStoreDestroyRefusedWhileATaskRuns (spec §9): a store whose job is
// running is not destroyed. The destroy page retires the row and stops its
// task, refuses with the deck's sentence and leaves the store standing
// (TeardownIn never ran); a mistyped confirmation retires nothing. Once
// the task's stop is confirmed (Finish, then Track), the destroy goes
// through.
func TestStoreDestroyRefusedWhileATaskRuns(t *testing.T) {
	f := newMediaDoor(t, "code-media-destroy-running")
	id, arn := f.running(mediaTestKey)
	c, csrf := f.owner()

	f.destroyPage(c, csrf, "titogo")
	if r := f.mediaRowOf(id); r.retiredAt != 0 || f.taskStopped(arn) {
		t.Fatalf("a mistyped destroy retired the job: %+v", r)
	}

	page := f.destroyPage(c, csrf, f.bucket)
	if want := mediaText("media.retire_pending", "titogo"); !strings.Contains(page, html.EscapeString(want)) {
		t.Fatalf("the refusal is not the deck's %q:\n%s", want, page)
	}
	f.storeStanding("a destroy refused while a task runs")
	if !f.taskStopped(arn) {
		t.Fatal("the destroy did not stop the running task")
	}
	r := f.mediaRowOf(id)
	if r.retiredAt == 0 || r.state != "running" || r.taskStopped || r.settled {
		t.Fatalf("the running row after the refusal: %+v", r)
	}

	// Asked again before ECS confirms: still refused.
	f.destroyPage(c, csrf, f.bucket)
	f.storeStanding("a second destroy before the stop was confirmed")

	if err := f.engine.Finish(arn, f.clock.Add(time.Minute), media.ExitDone); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(2 * time.Minute)
	f.track()
	if r := f.mediaRowOf(id); r.state != "failed" || r.code != media.CodeRetired || !r.taskStopped || !r.settled {
		t.Fatalf("the row after Track: %+v", r)
	}
	page = f.destroyPage(c, csrf, f.bucket)
	if !strings.Contains(page, html.EscapeString("Destroyed “titogo”'s object store")) {
		t.Fatalf("the destroy after the stop did not go through:\n%s", page)
	}
	if rec := storedRecord(t, f.consoleFixture, "titogo"); rec != nil {
		t.Fatalf("the record survived the destroy: %+v", rec)
	}
	if _, ok := f.provisioner().Buckets[f.bucket]; ok {
		t.Fatal("the bucket survived the destroy")
	}
}

// TestRecreatedStoreMakesANewJob (spec §9): destroy, recreate, the same
// key and bytes. The job id is the same hash, but the submission makes a
// new row under the new store's incarnation (202, queued), and the old
// row, retired with the old store, is invisible to GET.
func TestRecreatedStoreMakesANewJob(t *testing.T) {
	f := newMediaDoor(t, "code-media-recreate-job")
	first := f.submit(mediaTestKey)
	if first.status != http.StatusAccepted {
		t.Fatalf("submit %d %s", first.status, first.raw)
	}
	oldInc := storedRecord(t, f.consoleFixture, "titogo").Conversion.Incarnation
	c, csrf := f.owner()
	page := f.destroyPage(c, csrf, f.bucket)
	if !strings.Contains(page, html.EscapeString("Destroyed “titogo”'s object store")) {
		t.Fatalf("a destroy with only a queued job was refused:\n%s", page)
	}
	if r := f.mediaRowOf(first.job.ID); r.state != "failed" || r.code != media.CodeRetired || r.chargedMS != 0 || !r.settled || r.retiredAt == 0 {
		t.Fatalf("the queued row after the destroy: %+v", r)
	}

	f.buckets.DropBucket(f.bucket)
	grantStore(t, f.consoleFixture, f.member)
	f.buckets.Facts[f.bucket] = goodBucket()
	again := f.submit(mediaTestKey)
	if again.status != http.StatusAccepted || again.job.State != "queued" {
		t.Fatalf("the same key on the recreated store: %d %s, want 202 queued", again.status, again.raw)
	}
	newInc := storedRecord(t, f.consoleFixture, "titogo").Conversion.Incarnation
	if newInc == oldInc {
		t.Fatalf("the recreated store kept incarnation %s", oldInc)
	}
	rows := readMediaRows(t, f.consoleFixture, f.sqid, "titogo", again.job.ID)
	byInc := map[string]mediaRow{}
	for _, r := range rows {
		byInc[r.incarnation] = r
	}
	if old, cur := byInc[oldInc], byInc[newInc]; len(rows) != 2 || len(byInc) != 2 ||
		old.state != "failed" || old.retiredAt == 0 || cur.state != "queued" || cur.retiredAt != 0 {
		t.Fatalf("rows of job %s: %+v, want the old incarnation's retired and the new one's queued", again.job.ID, rows)
	}
	if r := f.get(again.job.ID); r.status != http.StatusOK || r.job.State != "queued" || r.job.Error != nil {
		t.Fatalf("GET shows %d %s, want the new queued row", r.status, r.raw)
	}
}

// TestAppPurgeRetiresQueuedAndRunning (spec §9): an app purged with one job
// queued and one running. The queued row fails retired, uncharged, at
// once; the running one's task is stopped and the purge refused until ECS
// confirms it, when the row is charged ECS's time and cleaned. The store
// made again under the app's name sees neither through GET.
func TestAppPurgeRetiresQueuedAndRunning(t *testing.T) {
	f := newMediaDoor(t, "code-media-purge")
	ctx := context.Background()
	f.put("uploads/b.mov", 5<<20, "bbbb")
	f.put("uploads/c.mov", 5<<20, "cccc")
	runID, arn := f.running(mediaTestKey)
	queued := f.submit("uploads/b.mov")
	if queued.status != http.StatusAccepted {
		t.Fatalf("submit %d %s", queued.status, queued.raw)
	}
	acct := mediaAcct(f.consoleFixture)

	if msg := f.srv.purgeAppStores(ctx, acct, "titogo", "paul@keymail.dev"); msg != mediaText("media.retire_pending", "titogo") {
		t.Fatalf("purge with a running task = %q, want the deck's refusal", msg)
	}
	f.storeStanding("a purge refused while a task runs")
	if r := f.mediaRowOf(queued.job.ID); r.state != "failed" || r.code != media.CodeRetired || r.chargedMS != 0 ||
		!r.settled || r.retiredAt == 0 || r.endedAt == 0 || r.cleanup != 0 {
		t.Fatalf("the queued row: %+v, want failed retired, uncharged, settled", r)
	}
	if !f.taskStopped(arn) {
		t.Fatal("the purge did not stop the running task")
	}
	if r := f.mediaRowOf(runID); r.retiredAt == 0 || r.settled || r.taskStopped {
		t.Fatalf("the running row before Track: %+v", r)
	}

	// The fake stopped the task at the retire, 30 s after it started.
	f.clock = f.clock.Add(time.Minute)
	f.track()
	r := f.mediaRowOf(runID)
	if r.state != "failed" || r.code != media.CodeRetired || !r.settled || !r.taskStopped {
		t.Fatalf("the running row after Track: %+v", r)
	}
	var started, stopped time.Time
	for _, task := range f.engine.Tasks() {
		if task.ARN == arn {
			started, stopped = task.StartedAt, task.StoppedAt
		}
	}
	if want := stopped.Sub(started).Milliseconds(); want <= 0 || r.chargedMS != want {
		t.Fatalf("charged %d ms, ECS ran it %d ms", r.chargedMS, want)
	}
	if r.cleanup == 0 {
		t.Fatalf("no cleanup due on the stopped row: %+v", r)
	}
	// Cleanup waits until every transfer of the execution has expired
	// (spec §11 A8): nothing at the stop, everything at cleanup_due.
	if err := f.srv.media.Cleanup(ctx, f.clock); err != nil {
		t.Fatal(err)
	}
	if r := f.mediaRowOf(runID); r.cleanup == 0 {
		t.Fatalf("cleaned before the grant expired: %+v", r)
	}
	if err := f.srv.media.Cleanup(ctx, time.UnixMilli(r.cleanup)); err != nil {
		t.Fatal(err)
	}
	if r := f.mediaRowOf(runID); r.cleanup != 0 {
		t.Fatalf("cleanup did not run: %+v", r)
	}

	if msg := f.srv.purgeAppStores(ctx, acct, "titogo", "paul@keymail.dev"); msg != "" {
		t.Fatalf("purge after the stop was confirmed: %q", msg)
	}
	if rec := storedRecord(t, f.consoleFixture, "titogo"); rec != nil {
		t.Fatalf("the store record survived the purge: %+v", rec)
	}

	f.buckets.DropBucket(f.bucket)
	grantStore(t, f.consoleFixture, f.member)
	f.buckets.Facts[f.bucket] = goodBucket()
	if sub := f.submit("uploads/c.mov"); sub.status != http.StatusAccepted {
		t.Fatalf("a job on the new store: %d %s", sub.status, sub.raw)
	}
	notFound := mediaText("media.job_not_found")
	wantMediaRefusal(t, f.get(runID), 404, "job_not_found", notFound)
	wantMediaRefusal(t, f.get(queued.job.ID), 404, "job_not_found", notFound)
}

// TestAppPurgeRetiresWithNoStoreLeft: purgeOneStore's order. A console
// that cannot tear the store down refuses first and retires nothing (no
// wait would change that answer); an app whose store record is already
// gone still has its jobs retired by the purge.
func TestAppPurgeRetiresWithNoStoreLeft(t *testing.T) {
	f := newMediaDoor(t, "code-media-purge-nostore")
	ctx := context.Background()
	sub := f.submit(mediaTestKey)
	if sub.status != http.StatusAccepted {
		t.Fatalf("submit %d %s", sub.status, sub.raw)
	}
	acct := mediaAcct(f.consoleFixture)
	prov := f.srv.cfg.StoreProvisioner
	f.srv.cfg.StoreProvisioner = nil
	if msg := f.srv.purgeAppStores(ctx, acct, "titogo", "paul@keymail.dev"); !strings.Contains(msg, "CARLOS_STORE_BACKEND") {
		t.Fatalf("purge with no backend = %q", msg)
	}
	if r := f.mediaRowOf(sub.job.ID); r.retiredAt != 0 || r.state != "queued" {
		t.Fatalf("a refused purge retired the job: %+v", r)
	}
	f.srv.cfg.StoreProvisioner = prov
	func() {
		defer f.srv.storeWalks.lock(f.sqid, "titogo", "")()
		if err := objstore.TeardownIn(ctx, f.rel, prov, nil, f.sqid, "titogo", ""); err != nil {
			t.Fatal(err)
		}
	}()
	if msg := f.srv.purgeAppStores(ctx, acct, "titogo", "paul@keymail.dev"); msg != "" {
		t.Fatalf("purge with no store left: %q", msg)
	}
	if r := f.mediaRowOf(sub.job.ID); r.retiredAt == 0 || r.state != "failed" || r.code != media.CodeRetired {
		t.Fatalf("the purge left the job of an app with no store: %+v", r)
	}
}

// TestSeedFinishRetires: a seed finish tearing down the app's own store
// (env "") refuses with the deck's sentence while a job's task runs, and
// stops it; once the stop is confirmed the finish tears the store down. A
// config environment's store carries no media jobs, so its finish goes
// ahead and retires nothing.
func TestSeedFinishRetires(t *testing.T) {
	f := newMediaDoor(t, "code-media-seed")
	ctx := context.Background()
	const seed, host = "s0123456789", "titogo-canary.example.com"
	mark := func(env string) {
		t.Helper()
		rec, etag, err := objstore.GetIn(ctx, f.rel, f.sqid, "titogo", env)
		if err != nil || rec == nil || rec.Declared == nil {
			t.Fatalf("store %q: %+v %v", env, rec, err)
		}
		rec.Declared.Seed = seed
		if _, err := objstore.PutIn(ctx, f.rel, f.sqid, "titogo", env, rec, etag); err != nil {
			t.Fatal(err)
		}
	}
	id, arn := f.running(mediaTestKey)

	grantStoreIn(t, f.consoleFixture, f.member, "canary")
	mark("canary")
	if err := f.srv.finishSeedStore(ctx, f.sqid, "titogo", host, seed, "canary"); err != nil {
		t.Fatalf("finish of a config environment's store: %v", err)
	}
	if rec, _, err := objstore.GetIn(ctx, f.rel, f.sqid, "titogo", "canary"); err != nil || rec != nil {
		t.Fatalf("the canary store after its finish: %+v %v", rec, err)
	}
	if r := f.mediaRowOf(id); r.retiredAt != 0 || f.taskStopped(arn) {
		t.Fatalf("a config environment's finish retired the app's job: %+v", r)
	}

	mark("")
	err := f.srv.finishSeedStore(ctx, f.sqid, "titogo", host, seed, "")
	if err == nil || err.Error() != mediaText("media.retire_pending", "titogo") {
		t.Fatalf("finish with a running task = %v, want the deck's refusal", err)
	}
	f.storeStanding("a seed finish refused while a task runs")
	if !f.taskStopped(arn) || f.mediaRowOf(id).retiredAt == 0 {
		t.Fatal("the finish did not retire the job and stop its task")
	}
	f.clock = f.clock.Add(time.Minute)
	f.track()
	if err := f.srv.finishSeedStore(ctx, f.sqid, "titogo", host, seed, ""); err != nil {
		t.Fatalf("finish after the stop was confirmed: %v", err)
	}
	if rec := storedRecord(t, f.consoleFixture, "titogo"); rec != nil {
		t.Fatalf("the store survived the finish: %+v", rec)
	}
}

// TestAccountDeletionRetires (pre-flight F2, F23): deleting an account
// retires every media job of it, whatever its app. A queued row fails
// retired at once; while a task still runs the deletion is refused with
// the deck's account sentence and nothing is deleted. Once the stop is
// confirmed the account goes. Another account's job is untouched.
func TestAccountDeletionRetires(t *testing.T) {
	fx, c, csrf, sqid := deletableFixture(t)
	m := armMedia(fx)
	ctx := context.Background()
	engine, arn, exec := m.engine, m.task(t, "e"), strings.Repeat("e", 32)
	insert := func(account, app, id, state, execution, taskARN string, stopped int) {
		t.Helper()
		m.insert(t, account, app, id, state, execution, taskARN, stopped)
	}
	insert(sqid, "shop", "q1", "queued", "", "", 1)
	insert(sqid, "blog", "r1", "running", exec, arn, 0)
	insert("bab", "shop", "q2", "queued", "", "", 1)

	del := func() string {
		t.Helper()
		status, loc, body := postGated(t, fx, c, fx.ts.URL+"/a/"+sqid+"/delete",
			url.Values{"csrf": {csrf}, "confirm": {"Testco"}})
		if status != http.StatusSeeOther {
			t.Fatalf("delete = %d:\n%s", status, body)
		}
		return flashAfter(t, fx, c, status, loc, body)
	}
	page := del()
	if want := mediaText("media.retire_pending_account"); !strings.Contains(page, html.EscapeString(want)) {
		t.Fatalf("the refusal is not the deck's %q:\n%s", want, page)
	}
	if a, _ := fx.st.AccountBySqid(sqid); a == nil {
		t.Fatal("the account was deleted while a task ran")
	}
	if q := readMediaRows(t, fx, sqid, "shop", "q1"); len(q) != 1 || q[0].state != "failed" || q[0].code != media.CodeRetired || q[0].chargedMS != 0 {
		t.Fatalf("the queued row: %+v", q)
	}
	if r := readMediaRows(t, fx, sqid, "blog", "r1"); len(r) != 1 || r[0].retiredAt == 0 {
		t.Fatalf("the running row: %+v", r)
	}
	for _, task := range engine.Tasks() {
		if task.ARN == arn && !task.Stopped {
			t.Fatal("the deletion did not stop the running task")
		}
	}

	clock := m.advance(time.Minute)
	if err := fx.srv.media.Track(ctx, clock); err != nil {
		t.Fatal(err)
	}
	del()
	if a, _ := fx.st.AccountBySqid(sqid); a != nil {
		t.Fatal("the account was not deleted once the stop was confirmed")
	}
	if r := readMediaRows(t, fx, sqid, "blog", "r1"); len(r) != 1 || r[0].state != "failed" || r[0].code != media.CodeRetired || !r[0].settled {
		t.Fatalf("the running row after Track: %+v", r)
	}
	if o := readMediaRows(t, fx, "bab", "shop", "q2"); len(o) != 1 || o[0].state != "queued" || o[0].retiredAt != 0 {
		t.Fatalf("another account's row: %+v", o)
	}
}

// done drives key to a done job through the real pass, and answers its id.
func (f *mediaDoorFixture) done(key string) string {
	f.t.Helper()
	ctx := context.Background()
	sub := f.submit(key)
	if sub.status != http.StatusAccepted {
		f.t.Fatalf("submit %s: %d %s", key, sub.status, sub.raw)
	}
	before := len(f.engine.Executions())
	if err := f.srv.media.Pass(ctx, f.clock); err != nil {
		f.t.Fatal(err)
	}
	execs, tasks := f.engine.Executions(), f.engine.Tasks()
	if len(execs) != before+1 {
		f.t.Fatalf("pass started %d executions, want 1", len(execs)-before)
	}
	x, arn := execs[len(execs)-1], tasks[len(tasks)-1].ARN
	head := f.grants.Objects[f.bucket+"/"+key]
	prefix := media.OutputPrefix(key, head.ETag, media.PresetVideo720p, x)
	var outs []media.OutputFact
	for i, n := range media.OutputNames(media.PresetVideo720p) {
		o := media.OutputFact{Name: n, Bytes: int64(100 + i), ETag: strings.Repeat("0", 31) + string(rune('1'+i)), ContentType: media.ContentType(n)}
		f.grants.Objects[f.bucket+"/"+prefix+n] = mediatest.Object{Size: o.Bytes, ETag: o.ETag}
		outs = append(outs, o)
	}
	res, _ := json.Marshal(media.Result{V: media.ResultVersion, Execution: x, FFmpeg: "7.1.1",
		Source: &media.SourceFacts{DurationMS: 10_000}, Outputs: outs})
	f.grants.Results[x] = res
	if err := f.engine.Start(arn, f.clock); err != nil {
		f.t.Fatal(err)
	}
	if err := f.engine.Finish(arn, f.clock.Add(20*time.Second), media.ExitDone); err != nil {
		f.t.Fatal(err)
	}
	f.clock = f.clock.Add(time.Minute)
	if err := f.srv.media.Pass(ctx, f.clock); err != nil {
		f.t.Fatal(err)
	}
	if r := f.get(sub.job.ID); r.status != http.StatusOK || r.job.State != "done" {
		f.t.Fatalf("job %s: %d %s, want done", sub.job.ID, r.status, r.raw)
	}
	return sub.job.ID
}

// TestRefusedDestroyKeepsDoneJobsVisible (fix round 1, two-phase Retire):
// a destroy refused while a task stops leaves the store's done job as it
// was, GET answering it; the retry that goes through retires it with the
// rest.
func TestRefusedDestroyKeepsDoneJobsVisible(t *testing.T) {
	f := newMediaDoor(t, "code-media-destroy-done")
	f.put("uploads/run.mov", 5<<20, "rrrr")
	doneID := f.done(mediaTestKey)
	runID, _ := f.running("uploads/run.mov")
	c, csrf := f.owner()

	page := f.destroyPage(c, csrf, f.bucket)
	if want := mediaText("media.retire_pending", "titogo"); !strings.Contains(page, html.EscapeString(want)) {
		t.Fatalf("the destroy was not refused:\n%s", page)
	}
	if r := f.get(doneID); r.status != http.StatusOK || r.job.State != "done" {
		t.Fatalf("the done job after the refused destroy: %d %s", r.status, r.raw)
	}
	if r := f.mediaRowOf(doneID); r.retiredAt != 0 {
		t.Fatalf("the done row was retired by a refused destroy: %+v", r)
	}
	if r := f.mediaRowOf(runID); r.retiredAt == 0 {
		t.Fatalf("the running row was not retired: %+v", r)
	}

	f.clock = f.clock.Add(time.Minute)
	f.track()
	page = f.destroyPage(c, csrf, f.bucket)
	if !strings.Contains(page, html.EscapeString("Destroyed “titogo”'s object store")) {
		t.Fatalf("the retry did not destroy the store:\n%s", page)
	}
	for _, id := range []string{doneID, runID} {
		if r := f.mediaRowOf(id); r.retiredAt == 0 {
			t.Fatalf("row %s not retired by the destroy that went through: %+v", id, r)
		}
	}
}

// TestExpiryPurgeRetiresWithNoStoreRecord (fix round 1, Astra P2): the
// expiry pass's early purge of an app whose jobs outlive its store record.
// It retires them, leaves the app in the trash while the task stops, and
// purges it on a later pass.
func TestExpiryPurgeRetiresWithNoStoreRecord(t *testing.T) {
	fx := newConsoleFixture(t)
	m := armMedia(fx)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second).Add(time.Hour)
	tempApp(t, fx, "tmp-a", now.Add(-time.Minute))
	fx.srv.expiryPass(ctx, now)
	if markerOf(t, fx, "tmp-a") == nil {
		t.Fatal("the pass did not trash the app")
	}
	if rec, err := hasStoreRecord(fx, "tmp-a"); err != nil || rec {
		t.Fatalf("fixture: a store record for tmp-a (%v)", err)
	}
	arn := m.seedQueuedAndRunning(t, fx.sqid, "tmp-a")

	fx.srv.expiryPass(ctx, now.Add(72*time.Hour))
	if markerOf(t, fx, "tmp-a") == nil || lifeOf(t, fx, "tmp-a") == nil {
		t.Fatal("the early purge went ahead while a task was stopping")
	}
	m.wantRetiredPair(t, fx.sqid, "tmp-a", arn)

	if err := fx.srv.media.Track(ctx, m.advance(time.Minute)); err != nil {
		t.Fatal(err)
	}
	fx.srv.expiryPass(ctx, now.Add(72*time.Hour+time.Minute))
	if l := lifeOf(t, fx, "tmp-a"); l != nil {
		t.Fatalf("not purged once the stop was confirmed: %+v", l)
	}
}

// TestTrashSweepRetiresWithNoStoreRecord: the hourly trash sweep, the same
// way, on a headless trashed app with no store record.
func TestTrashSweepRetiresWithNoStoreRecord(t *testing.T) {
	fx := newConsoleFixture(t)
	m := armMedia(fx)
	ctx := context.Background()
	now := time.Now()
	if _, err := fx.rel.Put(ctx, "apps/"+fx.sqid+"/kass/channels/edge.json", []byte(`{}`), ""); err != nil {
		t.Fatal(err)
	}
	if err := release.TrashApp(ctx, fx.rel, fx.sqid, "kass", "test", now.Add(-release.TrashCooloff-time.Hour)); err != nil {
		t.Fatal(err)
	}
	arn := m.seedQueuedAndRunning(t, fx.sqid, "kass")

	fx.srv.trashSweep(ctx, now)
	if tomb, err := release.ReadAppTombstone(ctx, fx.rel, fx.sqid, "kass"); err != nil || tomb == nil {
		t.Fatalf("the sweep purged the app while a task was stopping (%v)", err)
	}
	m.wantRetiredPair(t, fx.sqid, "kass", arn)

	if err := fx.srv.media.Track(ctx, m.advance(time.Minute)); err != nil {
		t.Fatal(err)
	}
	fx.srv.trashSweep(ctx, now.Add(time.Hour))
	if keys, _ := fx.rel.List(ctx, "apps/"+fx.sqid+"/kass/"); len(keys) != 0 {
		t.Fatalf("not purged once the stop was confirmed: %v", keys)
	}
}

func hasStoreRecord(fx *consoleFixture, app string) (bool, error) {
	rec, _, err := objstore.GetIn(context.Background(), fx.rel, fx.sqid, app, "")
	return rec != nil, err
}

// TestReapedAccountRetiresItsJobs (fix round 1, Fable Important 1): an
// account tombstoned elsewhere is reaped at materialization; its queued
// and running jobs are retired after the reap, the running task stopped,
// and neither ever dispatches. Offline (the member verb, no engine) the
// rows are retired and the running console's Track stops the task.
func TestReapedAccountRetiresItsJobs(t *testing.T) {
	for _, offline := range []bool{false, true} {
		t.Run(map[bool]string{false: "console", true: "offline"}[offline], func(t *testing.T) {
			fx, _, _, sqid := deletableFixture(t)
			m := armMedia(fx)
			ctx := context.Background()
			acct, err := fx.st.AccountBySqid(sqid)
			if err != nil || acct == nil {
				t.Fatal(acct, err)
			}
			arn := m.seedQueuedAndRunning(t, sqid, "shop")
			if err := fx.srv.tombstoneAccount(ctx, acct); err != nil {
				t.Fatal(err)
			}
			jobs := fx.srv.media
			if offline {
				jobs = nil
			}
			if _, err := materializeAccounts(ctx, fx.rel, fx.st, nil, jobs); err != nil {
				t.Fatal(err)
			}
			if a, _ := fx.st.AccountBySqid(sqid); a != nil {
				t.Fatal("the account was not reaped")
			}
			if offline {
				if m.stopped(arn) {
					t.Fatal("an offline reap reached the engine")
				}
				if err := fx.srv.media.Track(ctx, m.clock); err != nil {
					t.Fatal(err)
				}
			}
			m.wantRetiredPair(t, sqid, "shop", arn)
			execs := len(m.engine.Executions())
			for i := 0; i < 2; i++ {
				if err := fx.srv.media.Pass(ctx, m.advance(time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			if n := len(m.engine.Executions()); n != execs {
				t.Fatalf("%d executions started for a reaped account", n-execs)
			}
			if r := readMediaRows(t, fx, sqid, "shop", "r1"); len(r) != 1 || r[0].state != "failed" || r[0].code != media.CodeRetired {
				t.Fatalf("the running row after the passes: %+v", r)
			}
		})
	}
}

// TestRefusedAutomaticPurgeRetiresNothing (fix round 2, Astra P2): an
// automatic purge its own guards refuse (here the app's provisioned store)
// retires no media job. The done job stays unretired through the expiry
// pass's early purge and the trash sweep, and once the app leaves the
// trash GET answers it as before.
func TestRefusedAutomaticPurgeRetiresNothing(t *testing.T) {
	t.Run("expiry pass", func(t *testing.T) {
		f := newMediaDoor(t, "code-media-guard-expiry")
		doneID := f.done(mediaTestKey)
		now := f.clock.Truncate(time.Second).Add(time.Hour)
		if _, err := f.st.db.Exec(`UPDATE apps SET expires_at = ? WHERE account_id = ? AND app = 'titogo'`, now.Add(-time.Minute).Unix(), OpsAccountID); err != nil {
			t.Fatal(err)
		}
		f.srv.expiryPass(context.Background(), now)
		if markerOf(t, f.consoleFixture, "titogo") == nil {
			t.Fatal("fixture: the pass did not trash titogo")
		}
		f.srv.expiryPass(context.Background(), now.Add(72*time.Hour))
		f.storeStanding("an early purge refused by its guards")
		if r := f.mediaRowOf(doneID); r.retiredAt != 0 {
			t.Fatalf("a purge its guards refused retired the done job: %+v", r)
		}
	})
	t.Run("trash sweep", func(t *testing.T) {
		f := newMediaDoor(t, "code-media-guard-sweep")
		ctx := context.Background()
		doneID := f.done(mediaTestKey)
		now := time.Now()
		if err := release.TrashApp(ctx, f.rel, f.sqid, "titogo", "test", now.Add(-release.TrashCooloff-time.Hour)); err != nil {
			t.Fatal(err)
		}
		f.srv.trashSweep(ctx, now)
		f.storeStanding("a sweep refused by its guards")
		if tomb, err := release.ReadAppTombstone(ctx, f.rel, f.sqid, "titogo"); err != nil || tomb == nil {
			t.Fatalf("fixture: the marker went (%v)", err)
		}
		if r := f.mediaRowOf(doneID); r.retiredAt != 0 {
			t.Fatalf("a sweep its guards refused retired the done job: %+v", r)
		}
		// The app leaves the trash: its done job answers as before.
		if err := f.rel.Delete(ctx, release.AppTombstoneKey(f.sqid, "titogo")); err != nil {
			t.Fatal(err)
		}
		if r := f.get(doneID); r.status != http.StatusOK || r.job.State != "done" {
			t.Fatalf("GET after the refused sweep: %d %s", r.status, r.raw)
		}
	})
}

// TestPassFinishesAReapedAccount (fix round 2): an account reaped while a
// task was still stopping keeps its done row unretired after the reap's
// retire. Once the task settles, the media pass retires the rest, and both
// rows prune at their prune time.
func TestPassFinishesAReapedAccount(t *testing.T) {
	fx, _, _, sqid := deletableFixture(t)
	m := armMedia(fx)
	ctx := context.Background()
	acct, err := fx.st.AccountBySqid(sqid)
	if err != nil || acct == nil {
		t.Fatal(acct, err)
	}
	arn := m.task(t, "r")
	m.insert(t, sqid, "shop", "r1", "running", strings.Repeat("r", 32), arn, 0)
	if _, err := fx.st.db.Exec(`INSERT INTO media_jobs
		(account, app, incarnation, job_id, key, etag, bytes, preset, class, bucket, state, submitted_at,
		 execution_id, task_arn, dispatched_at, granted_s, deadline_s, task_stopped, settled, charged_ms, source_ms, ended_at)
		VALUES (?, 'shop', 'inc', 'd1', 'uploads/d.mov', 'e', 1, 'video-720p', 'short', 'b', 'done', ?, ?, '', ?, 600, 600, 1, 1, 1000, 1000, ?)`,
		sqid, m.clock.UnixMilli(), strings.Repeat("d", 32), m.clock.UnixMilli(), m.clock.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.tombstoneAccount(ctx, acct); err != nil {
		t.Fatal(err)
	}
	if _, err := materializeAccounts(ctx, fx.rel, fx.st, nil, fx.srv.media); err != nil {
		t.Fatal(err)
	}
	if d := readMediaRows(t, fx, sqid, "shop", "d1"); len(d) != 1 || d[0].retiredAt != 0 {
		t.Fatalf("fixture: the done row after the reap: %+v", d)
	}

	if err := fx.srv.media.Pass(ctx, m.advance(time.Minute)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"d1", "r1"} {
		if r := readMediaRows(t, fx, sqid, "shop", id); len(r) != 1 || r[0].retiredAt == 0 || !r[0].settled || !r[0].taskStopped {
			t.Fatalf("row %s after the pass: %+v", id, r)
		}
	}

	if err := fx.srv.media.Pass(ctx, m.advance(media.FailedRetention+time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"d1", "r1"} {
		if r := readMediaRows(t, fx, sqid, "shop", id); len(r) != 0 {
			t.Fatalf("row %s not pruned at its prune time: %+v", id, r)
		}
	}
}

// TestMediaAccountGone: the pass's AccountGone is false for a live account
// and true once it is deleted, or for one never seen.
func TestMediaAccountGone(t *testing.T) {
	fx, c, csrf, sqid := deletableFixture(t)
	ctx := context.Background()
	if gone, err := fx.srv.mediaAccountGone(ctx, sqid); err != nil || gone {
		t.Fatalf("a live account: gone %v, %v", gone, err)
	}
	if status, _, body := postGated(t, fx, c, fx.ts.URL+"/a/"+sqid+"/delete", url.Values{"csrf": {csrf}, "confirm": {"Testco"}}); status != http.StatusSeeOther {
		t.Fatalf("delete = %d:\n%s", status, body)
	}
	for _, a := range []string{sqid, "zzzz"} {
		if gone, err := fx.srv.mediaAccountGone(ctx, a); err != nil || !gone {
			t.Fatalf("account %s: gone %v, %v", a, gone, err)
		}
	}
}
