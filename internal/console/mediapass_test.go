package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/media/mediatest"
)

// mediaPassWorker is StartMediaPass running on f's console through
// RunClaimWorker, its passes driven by tick; done receives once each pass
// has finished (Server.mediaPassDone).
type mediaPassWorker struct {
	f     *mediaDoorFixture
	ticks chan time.Time
	done  chan struct{}
}

// startMediaPass starts the worker; it runs its first pass at once. The
// test's cleanup stops it and waits for it to return.
func startMediaPass(f *mediaDoorFixture) *mediaPassWorker {
	f.t.Helper()
	w := &mediaPassWorker{f: f, ticks: make(chan time.Time), done: make(chan struct{})}
	f.srv.mediaPassTicks, f.srv.mediaPassDone = w.ticks, w.done
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.srv.RunClaimWorker(ctx, "StartMediaPass")
	}()
	f.t.Cleanup(func() { cancel(); <-done })
	w.wait(1)
	return w
}

// tick advances the clock by d and runs pass n (the first is 1).
func (w *mediaPassWorker) tick(n int64, d time.Duration) {
	w.f.t.Helper()
	w.f.clock = w.f.clock.Add(d)
	w.ticks <- w.f.clock
	w.wait(n)
}

// wait blocks until the worker signals that pass n has finished, and
// fails if it failed.
func (w *mediaPassWorker) wait(n int64) {
	w.f.t.Helper()
	select {
	case <-w.done:
	case <-time.After(10 * time.Second):
		w.f.t.Fatalf("the worker did not finish pass %d", n)
	}
	for _, st := range w.f.srv.jobs.Snapshot() {
		if st.Name != "StartMediaPass" {
			continue
		}
		if st.Runs != n {
			w.f.t.Fatalf("pass %d finished as run %d", n, st.Runs)
		}
		if st.State != JobOK {
			w.f.t.Fatalf("pass %d: %s", n, st.Err)
		}
		return
	}
	w.f.t.Fatalf("no StartMediaPass job after pass %d", n)
}

// mediaPassRow is the one job row's facts the codec needs.
type mediaPassRow struct {
	id, key, etag, preset, bucket, execution, arn string
}

func (f *mediaDoorFixture) onlyRow() mediaPassRow {
	f.t.Helper()
	var r mediaPassRow
	if err := f.st.db.QueryRow(`SELECT job_id, key, etag, preset, bucket, execution_id, task_arn FROM media_jobs`).
		Scan(&r.id, &r.key, &r.etag, &r.preset, &r.bucket, &r.execution, &r.arn); err != nil {
		f.t.Fatal(err)
	}
	return r
}

// outputKeys are the row's three output keys in the app's bucket.
func (r mediaPassRow) outputKeys() []string {
	prefix := media.OutputPrefix(r.key, r.etag, r.preset, r.execution)
	var keys []string
	for _, n := range media.OutputNames(r.preset) {
		keys = append(keys, prefix+n)
	}
	return keys
}

// codecWrites puts the three outputs in the bucket, as the codec uploads
// them, and the result object: a success naming them, or the handler code
// failed.
func (f *mediaDoorFixture) codecWrites(r mediaPassRow, failed string) {
	f.t.Helper()
	res := media.Result{V: media.ResultVersion, Execution: r.execution, Error: failed}
	if failed == "" {
		res.Source, res.FFmpeg = &media.SourceFacts{DurationMS: 42_000, Width: 1280, Height: 720}, "7.1.2"
	}
	for i, key := range r.outputKeys() {
		size, etag := int64(1000+i), fmt.Sprintf("%032x", i+1)
		f.grants.Objects[r.bucket+"/"+key] = mediatest.Object{Size: size, ETag: etag}
		if failed == "" {
			name := media.OutputNames(r.preset)[i]
			res.Outputs = append(res.Outputs, media.OutputFact{Name: name, Bytes: size, ETag: etag, ContentType: media.ContentType(name)})
		}
	}
	b, err := json.Marshal(res)
	if err != nil {
		f.t.Fatal(err)
	}
	f.grants.Results[r.execution] = b
}

// runToStopped submits the test key, and runs the worker through dispatch
// (pass 1), the task's start (pass 2) and the codec writing what it does
// and exiting with exit (pass 3), which settles the row. Its cleanup waits
// for the grant (spec §11 A8): cleanAtGrantBound runs it.
func runToStopped(t *testing.T, f *mediaDoorFixture, failed string, exit int) (mediaPassRow, *mediaPassWorker) {
	t.Helper()
	sub := f.submit(mediaTestKey)
	if sub.status != http.StatusAccepted || sub.job.State != "queued" {
		t.Fatalf("submit = %d %s, want 202 queued", sub.status, sub.raw)
	}
	w := startMediaPass(f)
	r := f.onlyRow()
	if r.arn == "" || r.execution == "" {
		t.Fatalf("after pass 1 the row has task %q, execution %q: want it dispatched and launched", r.arn, r.execution)
	}
	if err := f.engine.Start(r.arn, f.clock.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	w.tick(2, 2*time.Second)
	if got := f.get(sub.job.ID); got.job.State != "running" {
		t.Fatalf("after the task started, GET = %d %s, want running", got.status, got.raw)
	}
	f.codecWrites(r, failed)
	if err := f.engine.Finish(r.arn, f.clock.Add(40*time.Second), exit); err != nil {
		t.Fatal(err)
	}
	w.tick(3, time.Minute)
	return r, w
}

// cleanAtGrantBound checks that pass 3 settled the row and deleted
// nothing, then runs pass 4 at the row's grant bound, dispatched_at +
// GrantLifetime + GrantMintSlack, when every transfer of its execution has
// expired.
func cleanAtGrantBound(t *testing.T, f *mediaDoorFixture, w *mediaPassWorker, r mediaPassRow) {
	t.Helper()
	var dispatched, cleanup int64
	if err := f.st.db.QueryRow(`SELECT dispatched_at, cleanup_due FROM media_jobs`).Scan(&dispatched, &cleanup); err != nil {
		t.Fatal(err)
	}
	bound := time.UnixMilli(dispatched).Add(media.GrantLifetime + media.GrantMintSlack)
	if cleanup != bound.UnixMilli() {
		t.Fatalf("cleanup_due %d, want the grant bound %d", cleanup, bound.UnixMilli())
	}
	if len(f.grants.Deleted) != 0 {
		t.Fatalf("deleted %q before the grant bound", f.grants.Deleted)
	}
	if _, ok := f.grants.Results[r.execution]; !ok {
		t.Fatal("the result object was deleted before the grant bound")
	}
	w.tick(4, bound.Sub(f.clock))
}

// TestMediaPassAnswersBeforeTheTaskStops: once the codec has written its
// result, the next pass answers the job done with its outputs, while ECS
// still shows the task running (spec §11 A11), and a bad exit seen later
// does not take the answer back.
func TestMediaPassAnswersBeforeTheTaskStops(t *testing.T) {
	f := newMediaDoor(t, "code-media-pass-early")
	sub := f.submit(mediaTestKey)
	w := startMediaPass(f)
	r := f.onlyRow()
	if err := f.engine.Start(r.arn, f.clock.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	f.codecWrites(r, "")
	w.tick(2, 5*time.Second)
	settled := func() (n int) {
		t.Helper()
		if err := f.st.db.QueryRow(`SELECT settled + task_stopped FROM media_jobs`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	early := f.get(sub.job.ID)
	if early.status != http.StatusOK || early.job.State != "done" || len(early.job.Outputs) != 3 || settled() != 0 {
		t.Fatalf("GET = %d %s, settled + task_stopped %d: want done with three outputs, and unsettled", early.status, early.raw, settled())
	}
	if err := f.engine.Finish(r.arn, f.clock.Add(20*time.Second), media.ExitFailed); err != nil {
		t.Fatal(err)
	}
	w.tick(3, 25*time.Second)
	if got := f.get(sub.job.ID); got.status != http.StatusOK || got.raw != early.raw || settled() != 2 {
		t.Fatalf("GET = %d %s, settled + task_stopped %d: want the same answer, and settled", got.status, got.raw, settled())
	}
}

// TestMediaPassRunsTheLifecycle: the worker takes a job the door admitted
// from queued to done over three passes, keeps the three outputs, and
// deletes the result object in the first pass at the grant bound.
func TestMediaPassRunsTheLifecycle(t *testing.T) {
	f := newMediaDoor(t, "code-media-pass-done")
	r, w := runToStopped(t, f, "", media.ExitDone)
	cleanAtGrantBound(t, f, w, r)

	got := f.get(r.id)
	if got.status != http.StatusOK || got.job.State != "done" || len(got.job.Outputs) != 3 {
		t.Fatalf("GET = %d %s, want done with three outputs", got.status, got.raw)
	}
	for i, key := range r.outputKeys() {
		if got.job.Outputs[i].Key != key {
			t.Errorf("output %d = %q, want %q", i, got.job.Outputs[i].Key, key)
		}
		if _, ok := f.grants.Objects[r.bucket+"/"+key]; !ok {
			t.Errorf("output %s was deleted from a done job", key)
		}
	}
	if _, ok := f.grants.Results[r.execution]; ok {
		t.Error("the result object outlived the cleanup")
	}
	resultKey := "carlos-deployment/" + media.ResultKey(r.execution)
	if !slices.Equal(f.grants.Deleted, []string{resultKey}) {
		t.Errorf("deleted %q, want only the result object %q", f.grants.Deleted, resultKey)
	}
	var settled, stopped int
	var cleanup, charged int64
	if err := f.st.db.QueryRow(`SELECT settled, task_stopped, cleanup_due, charged_ms FROM media_jobs`).
		Scan(&settled, &stopped, &cleanup, &charged); err != nil {
		t.Fatal(err)
	}
	// The task started a second after pass 1 and stopped 40 s after pass 2,
	// itself 2 s after pass 1: ECS's 41 s.
	if settled != 1 || stopped != 1 || cleanup != 0 || charged != 41_000 {
		t.Errorf("row settled %d, stopped %d, cleanup_due %d, charged %d ms: want settled, stopped, cleaned, 41000", settled, stopped, cleanup, charged)
	}
}

// TestMediaPassFailedCleansOutputs: a job whose codec fails ends failed
// with its code, and the cleanup at the grant bound deletes whatever
// outputs it uploaded as well as the result object.
func TestMediaPassFailedCleansOutputs(t *testing.T) {
	f := newMediaDoor(t, "code-media-pass-failed")
	r, w := runToStopped(t, f, media.CodeNoVideo, media.ExitFailed)
	cleanAtGrantBound(t, f, w, r)

	got := f.get(r.id)
	if got.status != http.StatusOK || got.job.State != "failed" || got.job.Error == nil ||
		got.job.Error.Code != media.CodeNoVideo || got.job.Error.Message != mediaText("media.job.no_video") {
		t.Fatalf("GET = %d %s, want failed no_video with the deck's message", got.status, got.raw)
	}
	want := []string{"carlos-deployment/" + media.ResultKey(r.execution)}
	for _, key := range r.outputKeys() {
		want = append(want, r.bucket+"/"+key)
		if _, ok := f.grants.Objects[r.bucket+"/"+key]; ok {
			t.Errorf("output %s of a failed job is still in the bucket", key)
		}
	}
	if !slices.Equal(f.grants.Deleted, want) {
		t.Errorf("deleted %q, want %q", f.grants.Deleted, want)
	}
	if _, ok := f.grants.Objects[r.bucket+"/"+mediaTestKey]; !ok {
		t.Error("the cleanup deleted the source")
	}
}

// TestMediaPassReturnsAtOnce: with no engine the worker returns without a
// pass; on a host-claim console it says why and returns.
func TestMediaPassReturnsAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*Server)
		log   string
	}{
		{"no engine", func(s *Server) {}, ""},
		{"host claim", func(s *Server) {
			s.cfg.MediaEngine = mediatest.NewFakeEngine(time.Now)
			s.cfg.HostClaim = true
		}, "console: media pass: off on a host-claim console"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newConsoleFixture(t)
			tc.setup(fx.srv)
			var logs strings.Builder
			restore := captureLogTo(&logs)
			done := make(chan struct{})
			go func() { fx.srv.StartMediaPass(context.Background()); close(done) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("StartMediaPass did not return")
			}
			restore()
			for _, st := range fx.srv.jobs.Snapshot() {
				if st.Name == "StartMediaPass" && st.Runs > 0 {
					t.Errorf("the worker ran a pass: %+v", st)
				}
			}
			if !strings.Contains(logs.String(), tc.log) || tc.log == "" && strings.Contains(logs.String(), "media pass") {
				t.Errorf("log = %q, want %q", logs.String(), tc.log)
			}
		})
	}
}

// mediaCheckEngine is an engine whose CheckRevision answers errs[class]
// first, or blocks until its context ends when block is set.
type mediaCheckEngine struct {
	media.Engine
	errs  map[media.ClassKey]error
	block bool
}

func (e *mediaCheckEngine) CheckRevision(ctx context.Context, class media.ClassKey) error {
	if e.block {
		<-ctx.Done()
		return ctx.Err()
	}
	if err := e.errs[class]; err != nil {
		return err
	}
	return e.Engine.CheckRevision(ctx, class)
}

// insertMediaRow writes one row for the summary.
func (f *mediaDoorFixture) insertMediaRow(id, state, class, code string, stopped bool, ended time.Time) {
	f.t.Helper()
	settled, endedMS, taskStopped := 0, int64(0), 1
	if state == "done" || state == "failed" {
		settled, endedMS = 1, ended.UnixMilli()
	}
	if !stopped {
		taskStopped = 0
	}
	if _, err := f.st.db.Exec(`INSERT INTO media_jobs
		(account, app, incarnation, job_id, key, etag, bytes, preset, class, bucket, state, submitted_at, task_stopped, settled, error, ended_at)
		VALUES ('bab', 'titogo', 'seeded', ?, 'uploads/seed.mov', 'e', 1, 'video-720p', ?, 'b', ?, ?, ?, ?, ?, ?)`,
		id, class, state, f.clock.UnixMilli(), taskStopped, settled, code, endedMS); err != nil {
		f.t.Fatal(err)
	}
}

// TestSystemMediaStatus: GET /api/cli/system/media for an operator, a
// person on neither list, a Service credential, and a console with no
// engine.
func TestSystemMediaStatus(t *testing.T) {
	const path = "/api/cli/system/media"
	t.Run("operator: shape and counts", func(t *testing.T) {
		f := newMediaDoor(t, "code-media-status")
		f.srv.cfg.MediaImage = media.ImageInfo{Digest: "sha256:9f2c4e1a7b3d" + strings.Repeat("0", 52),
			BuiltAt: f.clock.Add(-47*24*time.Hour - time.Hour).Format(time.RFC3339), FFmpeg: "7.1.2"}
		f.engine.Misconfigure(media.ClassKey{Preset: media.PresetAudioAAC, Class: media.ClassLong}, "read_only")
		f.srv.cfg.MediaEngine = &mediaCheckEngine{Engine: f.engine, errs: map[media.ClassKey]error{
			{Preset: media.PresetVideo720p, Class: media.ClassLong}: errors.New("dial tcp: i/o timeout"),
		}}
		day := 24 * time.Hour
		f.insertMediaRow("q1", "queued", "short", "", true, time.Time{})
		f.insertMediaRow("q2", "queued", "short", "", true, time.Time{})
		f.insertMediaRow("q3", "queued", "long", "", true, time.Time{})
		f.insertMediaRow("r1", "running", "long", "", false, time.Time{})
		f.insertMediaRow("d1", "done", "short", "", true, f.clock.Add(-time.Hour))
		f.insertMediaRow("d2", "done", "short", "", true, f.clock.Add(-day+time.Minute))
		f.insertMediaRow("d3", "done", "short", "", true, f.clock.Add(-day-time.Minute))
		f.insertMediaRow("f1", "failed", "short", "no_video", true, f.clock.Add(-time.Hour))
		f.insertMediaRow("f2", "failed", "short", "no_video", true, f.clock.Add(-2*time.Hour))
		f.insertMediaRow("f3", "failed", "long", "engine_failed", true, f.clock.Add(-3*time.Hour))
		f.insertMediaRow("f4", "failed", "long", "engine_failed", true, f.clock.Add(-2*day))

		status, out := getJSON(t, f.ts.URL+path, f.member)
		want := map[string]any{
			"configured": true,
			"region":     "eu-west-1",
			"image": map[string]any{"digest": f.srv.cfg.MediaImage.Digest, "built_at": f.srv.cfg.MediaImage.BuiltAt,
				"ffmpeg": "7.1.2", "age_days": float64(47)},
			"checks": map[string]any{
				"video-720p/short": "ok",
				"video-720p/long":  "error: dial tcp: i/o timeout",
				"audio-aac/short":  "ok",
				"audio-aac/long":   "refused: read_only",
			},
			"queued":             map[string]any{"short": float64(2), "long": float64(1)},
			"running":            map[string]any{"short": float64(0), "long": float64(1)},
			"done_24h":           float64(2),
			"failed_24h":         float64(3),
			"failed_by_code_24h": map[string]any{"no_video": float64(2), "engine_failed": float64(1)},
		}
		if status != http.StatusOK || !reflect.DeepEqual(out, want) {
			t.Fatalf("status = %d, body = %#v\nwant 200, %#v", status, out, want)
		}
	})
	t.Run("a person on neither list", func(t *testing.T) {
		f := newMediaDoor(t, "code-media-status-member")
		f.srv.cfg.StoreOperators = []string{"someone-else@keymail.dev"}
		status, out := getJSON(t, f.ts.URL+path, f.member)
		if status != http.StatusForbidden || !reflect.DeepEqual(out, map[string]any{"error": mediaText("system_media.forbidden")}) {
			t.Fatalf("member = %d %v, want 403 with the deck's refusal", status, out)
		}
	})
	t.Run("a Service credential", func(t *testing.T) {
		// The route layer shuts the door on every service credential
		// (svcrole.Set{}, closedDoors) before the handler, whose own
		// non-person answer is 404 (TestSystemStatusDoorsAdmitEitherOperator).
		f := newMediaDoor(t, "code-media-status-svc")
		status, out := getJSON(t, f.ts.URL+path, f.svc)
		if status != http.StatusForbidden || !strings.Contains(fmt.Sprint(out["error"]), "closed to service credentials") {
			t.Fatalf("service = %d %v, want the closed-door 403", status, out)
		}
	})
	t.Run("unconfigured", func(t *testing.T) {
		fx, token := systemArmed(t, "code-media-status-off")
		status, out := getJSON(t, fx.ts.URL+path, token)
		want := map[string]any{
			"configured": false, "region": "",
			"image":    map[string]any{"digest": "", "built_at": "", "ffmpeg": "", "age_days": nil},
			"checks":   map[string]any{},
			"queued":   map[string]any{"short": float64(0), "long": float64(0)},
			"running":  map[string]any{"short": float64(0), "long": float64(0)},
			"done_24h": float64(0), "failed_24h": float64(0), "failed_by_code_24h": map[string]any{},
		}
		if status != http.StatusOK || !reflect.DeepEqual(out, want) {
			t.Fatalf("status = %d, body = %#v\nwant 200, %#v", status, out, want)
		}
	})
	// P2 (Task 8 fix round 1): with an engine configured, a missing or
	// malformed build date leaves the age unknown (null, never 0) and
	// fails the image check with the check_error line's reason.
	for name, built := range map[string]string{"missing build date": "", "malformed build date": "last tuesday"} {
		t.Run(name, func(t *testing.T) {
			f := newMediaDoor(t, "code-media-status-"+strings.ReplaceAll(name, " ", "-"))
			f.srv.cfg.MediaImage = media.ImageInfo{Digest: "sha256:9f2c", BuiltAt: built, FFmpeg: "7.1.2"}
			status, out := getJSON(t, f.ts.URL+path, f.member)
			if status != http.StatusOK {
				t.Fatalf("status = %d %v", status, out)
			}
			image, _ := out["image"].(map[string]any)
			if age, ok := image["age_days"]; !ok || age != nil {
				t.Errorf("age_days = %#v (present %v), want null", age, ok)
			}
			want := map[string]any{"image": "error: no build date",
				"video-720p/short": "ok", "video-720p/long": "ok", "audio-aac/short": "ok", "audio-aac/long": "ok"}
			if !reflect.DeepEqual(out["checks"], want) {
				t.Errorf("checks = %#v, want %#v", out["checks"], want)
			}
		})
	}
	t.Run("database error is generic", func(t *testing.T) {
		fx, token := systemArmed(t, "code-media-status-db")
		if _, err := fx.st.db.Exec(`DROP TABLE media_jobs`); err != nil {
			t.Fatal(err)
		}
		status, out := getJSON(t, fx.ts.URL+path, token)
		if status != http.StatusInternalServerError || !reflect.DeepEqual(out, map[string]any{"error": "internal error"}) {
			t.Fatalf("database error = %d %v, want 500 with the generic error", status, out)
		}
	})
	t.Run("each check times out at 5 s, together", func(t *testing.T) {
		f := newMediaDoor(t, "code-media-status-slow")
		f.srv.cfg.MediaEngine = &mediaCheckEngine{Engine: f.engine, block: true}
		f.srv.cfg.MediaImage = media.ImageInfo{Digest: "sha256:9f2c", BuiltAt: f.clock.Format(time.RFC3339), FFmpeg: "7.1.2"}
		start := time.Now()
		status, out := getJSON(t, f.ts.URL+path, f.member)
		if elapsed := time.Since(start); elapsed < 4*time.Second || elapsed > 8*time.Second {
			t.Errorf("four blocked checks took %s, want 5 s", elapsed)
		}
		checks, _ := out["checks"].(map[string]any)
		if status != http.StatusOK || len(checks) != 4 {
			t.Fatalf("status = %d, body = %v", status, out)
		}
		for k, v := range checks {
			if v != "error: "+context.DeadlineExceeded.Error() {
				t.Errorf("check %s = %v, want the timeout as an error", k, v)
			}
		}
	})
}

func TestMediaImageAgeDays(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	for built, want := range map[string]int{
		"2026-11-17T11:00:00Z": 0, "2026-11-16T12:00:00Z": 1, "2026-10-01T00:00:00Z": 47,
		"2026-11-18T00:00:00Z": 0, "": -1, "yesterday": -1,
	} {
		got, ok := mediaImageAgeDays(built, now)
		if !ok {
			got = -1 // unknown
		}
		if got != want {
			t.Errorf("mediaImageAgeDays(%q) = %d, %v; want %d (-1 is unknown)", built, got, ok, want)
		}
	}
}

// TestMediaJobsClaimSQLRefused: on a gated (host-claim) database every
// media_jobs write is denied, even under an app permit, so no claim
// operation can carry a conversion (spec §11 A1; claimWriterReasons).
func TestMediaJobsClaimSQLRefused(t *testing.T) {
	// One row written before the gate, so the UPDATE and DELETE have a row
	// to be refused on.
	path := filepath.Join(t.TempDir(), "console.db")
	plain, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.db.Exec(`INSERT INTO media_jobs (account, app, incarnation, job_id, key, etag, bytes, preset, class, bucket, state, submitted_at)
		VALUES ('acct7', 'blog', 'i', 'j0', 'k', 'e', 1, 'video-720p', 'short', 'b', 'queued', 1)`); err != nil {
		t.Fatal(err)
	}
	plain.Close()
	s, err := OpenGated(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	seedGateApp(t, s)
	if claimSQLTables["media_jobs"].Refuse == "" || claimWriterReasons["sql/media_jobs"] == "" {
		t.Fatal("media_jobs is not a refused table with a written reason")
	}
	err = s.withClaimSQL(gateCtx(t), []claimSQLScope{gateScope}, allowAllClaimSQL, func(v *Store) error {
		for _, q := range []string{
			`INSERT INTO media_jobs (account, app, incarnation, job_id, key, etag, bytes, preset, class, bucket, state, submitted_at)
				VALUES ('acct7', 'blog', 'i', 'j', 'k', 'e', 1, 'video-720p', 'short', 'b', 'queued', 1)`,
			`UPDATE media_jobs SET state = 'failed'`,
			`DELETE FROM media_jobs`,
		} {
			_, err := v.db.Exec(q)
			requireDenied(t, q, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// stallingEngine is the fake engine with one execution's ListByStartedBy
// waiting until its context ends, as a call to a stalled endpoint would.
type stallingEngine struct {
	media.Engine
	stall   string
	stalled atomic.Int64
}

func (e *stallingEngine) ListByStartedBy(ctx context.Context, execution string) (media.Task, bool, error) {
	if execution == e.stall {
		e.stalled.Add(1)
		<-ctx.Done()
		return media.Task{}, false, ctx.Err()
	}
	return e.Engine.ListByStartedBy(ctx, execution)
}

// TestMediaPassOutlivesAStalledCall (Task 8 fix round 1, P1): one
// account's engine call waits until its context is cancelled; the other
// account's row still progresses in the same pass, the pass ends, and the
// next tick runs.
func TestMediaPassOutlivesAStalledCall(t *testing.T) {
	f := newMediaDoor(t, "code-media-pass-stall")
	eng := &stallingEngine{Engine: f.engine, stall: "exec-a"}
	f.srv.cfg.MediaEngine = eng
	f.srv.mediaCallTimeout = 100 * time.Millisecond
	f.srv.media = f.srv.newMediaJobs()
	// Account b's task exists; neither row has its ARN yet (a crash
	// between RunTask and saving it), so the pass recovers both by
	// execution id, account a's first.
	arn, err := f.engine.Run(context.Background(), media.RunRequest{Execution: "exec-b", DeadlineS: 600, GrantExpiry: f.clock.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct{ account, exec string }{{"acct-a", "exec-a"}, {"acct-b", "exec-b"}} {
		if _, err := f.st.db.Exec(`INSERT INTO media_jobs
			(account, app, incarnation, job_id, key, etag, bytes, preset, class, bucket, state, submitted_at,
			 execution_id, dispatched_at, granted_s, deadline_s, task_stopped)
			VALUES (?, 'titogo', 'i', 'j', 'uploads/a.mov', 'e', 1, 'video-720p', 'short', 'b', 'running', ?, ?, ?, 600, 600, 0)`,
			r.account, f.clock.UnixMilli(), r.exec, f.clock.UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	taskARN := func(account string) (string, string) {
		var a, state string
		if err := f.st.db.QueryRow(`SELECT task_arn, state FROM media_jobs WHERE account = ?`, account).Scan(&a, &state); err != nil {
			t.Fatal(err)
		}
		return a, state
	}
	w := startMediaPass(f)
	if got, state := taskARN("acct-b"); got != arn || state != "running" {
		t.Fatalf("account b's row after pass 1: task %q, %s; want %q, running", got, state, arn)
	}
	if got, state := taskARN("acct-a"); got != "" || state != "running" {
		t.Fatalf("account a's row after its stalled call: task %q, %s; want it left as it was", got, state)
	}
	if n := eng.stalled.Load(); n != 1 {
		t.Fatalf("account a's call stalled %d times in pass 1, want 1", n)
	}
	w.tick(2, time.Second)
	if n := eng.stalled.Load(); n != 2 {
		t.Fatalf("account a's call stalled %d times after pass 2, want 2: the next tick ran", n)
	}
}

// TestMediaPassWiresMediaAfterACloudFailure (branch review round 1,
// P2-2): a console whose boot could not reach the cloud retries the
// wiring with capped backoff, installs it once the cloud answers, and only
// then runs the pass, in the same worker: a row already running before the
// restart is tracked, and every pass is that one worker's.
func TestMediaPassWiresMediaAfterACloudFailure(t *testing.T) {
	f := newMediaDoor(t, "code-media-pass-retry")
	wired := f.srv.cfg.MediaConfig
	var attempts atomic.Int64
	f.srv.cfg.MediaConfig = MediaConfig{MediaRetry: func(ctx context.Context) (MediaConfig, bool, error) {
		if attempts.Add(1) < 3 {
			return MediaConfig{}, true, errors.New("the cloud account could not be reached: sts GetCallerIdentity: timed out")
		}
		return wired, false, nil
	}}
	f.srv.media = f.srv.newMediaJobs()
	if f.srv.mediaConfigured() {
		t.Fatal("configured before the retry")
	}
	var delays []time.Duration
	f.srv.mediaRetryWait = func(_ context.Context, d time.Duration) error {
		delays = append(delays, d)
		return nil
	}
	// A row running when the console restarted, its task's ARN not yet
	// saved: only a running pass recovers it.
	arn, err := f.engine.Run(context.Background(), media.RunRequest{Execution: "exec-b", DeadlineS: 600, GrantExpiry: f.clock.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.db.Exec(`INSERT INTO media_jobs
		(account, app, incarnation, job_id, key, etag, bytes, preset, class, bucket, state, submitted_at,
		 execution_id, dispatched_at, granted_s, deadline_s, task_stopped)
		VALUES ('acct-b', 'titogo', 'i', 'j', 'uploads/a.mov', 'e', 1, 'video-720p', 'short', 'b', 'running', ?, 'exec-b', ?, 600, 600, 0)`,
		f.clock.UnixMilli(), f.clock.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	restore := captureLogTo(&logs)
	defer restore()
	w := startMediaPass(f) // waits for pass 1
	if n := attempts.Load(); n != 3 {
		t.Fatalf("%d attempts, want 3", n)
	}
	if want := []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second}; !slices.Equal(delays, want) {
		t.Fatalf("waits %v, want %v", delays, want)
	}
	if !f.srv.mediaConfigured() || f.srv.mediaCfg().MediaEngine != f.engine {
		t.Fatal("the answered wiring is not in force")
	}
	var got string
	if err := f.st.db.QueryRow(`SELECT task_arn FROM media_jobs WHERE account = 'acct-b'`).Scan(&got); err != nil || got != arn {
		t.Fatalf("the running row's task %q (%v), want %q recovered by the first pass", got, err, arn)
	}
	w.tick(2, time.Second) // runs counted 2: one worker, one pass a tick
	if n := strings.Count(logs.String(), mediaOnAfterRetry); n != 1 {
		t.Fatalf("logged %q %d times, want once:\n%s", mediaOnAfterRetry, n, logs.String())
	}
}

// TestMediaPassRunsOnce: while the worker's pass loop runs, a second
// StartMediaPass returns at once without a pass, and the worker's passes
// stay one a tick.
func TestMediaPassRunsOnce(t *testing.T) {
	f := newMediaDoor(t, "code-media-pass-once")
	w := startMediaPass(f)
	second := make(chan struct{})
	go func() { f.srv.StartMediaPass(context.Background()); close(second) }()
	select {
	case <-second:
	case <-time.After(10 * time.Second):
		t.Fatal("a second StartMediaPass is running a pass loop of its own")
	}
	w.tick(2, time.Second)
	w.tick(3, time.Second)
}

// TestMediaRetryStops: the retry gives up, with media left off and no
// pass, on a wrong setting (logged once) and when the console stops.
func TestMediaRetryStops(t *testing.T) {
	t.Run("a wrong setting", func(t *testing.T) {
		fx := newConsoleFixture(t)
		fx.srv.cfg.MediaRetry = func(context.Context) (MediaConfig, bool, error) {
			return MediaConfig{}, false, errors.New("CARLOS_MEDIA_ENGINE: the engine is in account 1 but this console's credentials are in account 2")
		}
		fx.srv.mediaRetryWait = func(context.Context, time.Duration) error { return nil }
		var logs strings.Builder
		restore := captureLogTo(&logs)
		fx.srv.StartMediaPass(context.Background())
		restore()
		if fx.srv.mediaConfigured() || fx.srv.mediaCfg().StoreConversion {
			t.Fatal("a refused wiring was installed")
		}
		if want := "console: media conversion stays off: CARLOS_MEDIA_ENGINE"; strings.Count(logs.String(), want) != 1 {
			t.Fatalf("log = %q, want %q once", logs.String(), want)
		}
	})
	t.Run("the console stops", func(t *testing.T) {
		fx := newConsoleFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		fx.srv.cfg.MediaRetry = func(context.Context) (MediaConfig, bool, error) {
			cancel()
			return MediaConfig{}, true, context.Canceled
		}
		fx.srv.mediaRetryWait = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
		fx.srv.StartMediaPass(ctx) // returns once ctx has ended
		if fx.srv.mediaConfigured() {
			t.Fatal("configured")
		}
	})
}

// The retry's waits double from 10 seconds to a 10-minute cap.
func TestMediaRetryDelay(t *testing.T) {
	want := []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second,
		320 * time.Second, 10 * time.Minute, 10 * time.Minute, 10 * time.Minute}
	for n, w := range want {
		if got := mediaRetryDelay(n); got != w {
			t.Errorf("wait %d = %s, want %s", n, got, w)
		}
	}
	if got := mediaRetryDelay(1000); got != mediaRetryMost {
		t.Errorf("wait 1000 = %s", got)
	}
}

// The retry's two log lines are the deck's rows.
func TestMediaRetryLinesAreTheDecksWording(t *testing.T) {
	deck, err := os.ReadFile("../../docs/superpowers/notes/media-conversion-copy-deck.md")
	if err != nil {
		t.Fatal(err)
	}
	for key, line := range map[string]string{"console.media.on_after_retry": mediaOnAfterRetry, "console.media.retry_refused": mediaRetryRefused} {
		if !strings.Contains(string(deck), "| `"+key+"` | `"+line+"`") {
			t.Errorf("the deck has no %s row reading %q", key, line)
		}
	}
}
