package mediajobs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// A conversion is answered done once its result is there, before ECS says
// its task stopped (spec §11 A11).

// finishEarly runs a video whose codec has written its result while its
// task still runs, and tracks it.
func finishEarly(t *testing.T, h *harness, durationMS int64) (Job, media.Task) {
	t.Helper()
	a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
	r, task := h.run(a)
	h.now = h.now.Add(time.Minute)
	h.track()
	if got := h.row(a); got.State != stateRunning {
		t.Fatalf("with no result yet the row is %s", got.State)
	}
	h.codecSucceeds(r, durationMS)
	h.track()
	return h.row(a), task
}

func TestDoneBeforeItsTaskStops(t *testing.T) {
	for _, c := range []struct {
		name string
		end  func(h *harness, r Job, task media.Task) (charged time.Duration, ended time.Time)
	}{
		{"exit 0", func(h *harness, r Job, task media.Task) (time.Duration, time.Time) {
			h.finish(task, media.ExitDone)
			return time.Minute + 20*time.Second, h.now
		}},
		{"a bad exit", func(h *harness, r Job, task media.Task) (time.Duration, time.Time) {
			h.finish(task, media.ExitFailed)
			return time.Minute + 20*time.Second, h.now
		}},
		{"the deadline", func(h *harness, r Job, task media.Task) (time.Duration, time.Time) {
			if err := h.eng.DeadlineFires(task.ARN, h.now); err != nil {
				h.t.Fatal(err)
			}
			return time.Minute + 20*time.Second, h.now
		}},
		{"a record ECS forgot", func(h *harness, r Job, task media.Task) (time.Duration, time.Time) {
			h.finish(task, media.ExitDone)
			h.now = r.DispatchedAt.Add(time.Duration(r.DeadlineS)*time.Second + media.StopGrace + media.EngineRecordRetention + time.Second)
			if err := h.eng.Expire(task.ARN); err != nil {
				h.t.Fatal(err)
			}
			return time.Duration(r.DeadlineS)*time.Second + media.StopGrace, h.now
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, "", nil)
			r, task := finishEarly(t, h, 42000)

			// Answered, and nothing else: the place, the reservation, the
			// charge and the cleanup wait for the stop.
			if r.State != stateDone || r.SourceMS != 42000 || r.Result == nil || len(r.Result.Outputs) != 3 || r.WeightTenths != 10 {
				t.Fatalf("row %+v, want done with its result", r)
			}
			if r.Settled || r.TaskStopped || r.ChargedMS != 0 || !r.EndedAt.IsZero() || !r.CleanupDue.IsZero() {
				t.Fatalf("row %+v settled before its task stopped", r)
			}
			if n := h.live(media.ClassShort); n != 1 {
				t.Fatalf("%d places held, want 1", n)
			}
			want := Usage{Reserved: 10 * max(r.GrantedS, r.DeadlineS+stopGraceS) * 1000}
			if u := h.usage("acct1", h.now); u != want {
				t.Fatalf("usage %+v, want %+v", u, want)
			}
			if s, err := h.jobs.Summary(tctx, h.now); err != nil || s.Running[media.ClassShort] != 1 || s.Done24h != 0 {
				t.Fatalf("summary %+v, %v", s, err)
			}
			if job, created, err := h.jobs.Submit(tctx, h.submitReqOf(r)); err != nil || created || job.State != stateDone {
				t.Fatalf("a repeat answered %s, created %v, %v", job.State, created, err)
			}
			if err := errors.Join(h.jobs.Cleanup(tctx, h.now.Add(1000*time.Hour)), h.jobs.Prune(tctx, h.now.Add(media.FailedRetention+1000*time.Hour))); err != nil {
				t.Fatal(err)
			}
			if len(h.gr.Deleted) != 0 {
				t.Fatalf("deleted %q while the task may still run", h.gr.Deleted)
			}

			h.now = h.now.Add(20 * time.Second)
			charged, ended := c.end(h, r, task)
			h.track()
			got := h.row(r)
			wantState(t, got, stateDone, "", charged.Milliseconds())
			if !got.EndedAt.Equal(ended.Truncate(time.Millisecond)) || got.CleanupDue.Before(grantBound(r.DispatchedAt)) || got.SourceMS != 42000 || got.Result == nil {
				t.Fatalf("settled row %+v", got)
			}
			if u := h.usage("acct1", h.now); u != (Usage{Charged: 10 * 42000}) {
				t.Fatalf("usage %+v, want the source's 42 s", u)
			}
			if n := h.live(media.ClassShort); n != 0 {
				t.Fatalf("%d places held after the stop", n)
			}
			h.track() // nothing left to do, and nothing changes
			if again := h.row(r); again.ChargedMS != got.ChargedMS || !again.EndedAt.Equal(got.EndedAt) {
				t.Fatalf("settled twice: %+v then %+v", got, again)
			}
			h.now = got.CleanupDue
			h.cleanup()
			if _, ok := h.gr.Results[r.Execution]; ok {
				t.Fatal("result kept after the cleanup")
			}
			for _, n := range media.OutputNames(video) {
				if _, ok := h.gr.Objects[r.Bucket+"/"+media.OutputPrefix(r.Key, r.ETag, r.Preset, r.Execution)+n]; !ok {
					t.Fatalf("output %s of a done job deleted", n)
				}
			}
		})
	}
}

// TestOnlyAWholeSuccessFinishesEarly: every other result leaves the row
// running until its task stops, which settles it as before.
func TestOnlyAWholeSuccessFinishesEarly(t *testing.T) {
	for _, c := range []struct {
		name string
		play func(h *harness, r Job)
		code string
	}{
		{"an error", func(h *harness, r Job) {
			h.gr.Results[r.Execution] = []byte(`{"v":1,"execution":"` + r.Execution + `","error":"` + media.CodeUnsupportedVideoCodec + `"}`)
		}, media.CodeUnsupportedVideoCodec},
		{"not a result", func(h *harness, r Job) { h.gr.Results[r.Execution] = []byte("{") }, media.CodeEngineFailed},
		{"too large", func(h *harness, r Job) {
			h.codecSucceeds(r, 1000)
			h.gr.ResultTooLarge = map[string]bool{r.Execution: true}
		}, media.CodeEngineFailed},
		{"longer than its grant", func(h *harness, r Job) { h.codecSucceeds(r, r.GrantedS*1000+1) }, media.CodeEngineFailed},
		{"an output swapped", func(h *harness, r Job) {
			h.codecSucceeds(r, 1000)
			k := r.Bucket + "/" + media.OutputPrefix(r.Key, r.ETag, r.Preset, r.Execution) + "video.mp4"
			o := h.gr.Objects[k]
			o.ETag = strings.Repeat("f", 32)
			h.gr.Objects[k] = o
		}, media.CodeEngineFailed},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, "", nil)
			a := h.submit("acct1", "shop", "uploads/a.mov", video, "", 10<<20)
			r, task := h.run(a)
			h.now = h.now.Add(time.Minute)
			c.play(h, r)
			h.track()
			if got := h.row(a); got.State != stateRunning || got.Settled || got.Result != nil || got.SourceMS != 0 {
				t.Fatalf("row %+v, want it running as it was", got)
			}
			h.finish(task, media.ExitDone)
			h.track()
			if got := h.row(a); got.State != stateFailed || !got.Settled {
				t.Fatalf("row %+v, want failed once stopped", got)
			} else if got.ErrorCode != c.code {
				t.Fatalf("failed %q, want %q", got.ErrorCode, c.code)
			}
		})
	}
}

// TestRetireAroundAnEarlyFinish: a row retired before the commit never
// becomes done; one retired after it stays done, holds the teardown up
// until its task stops, and keeps its outputs.
func TestRetireAroundAnEarlyFinish(t *testing.T) {
	t.Run("before", func(t *testing.T) {
		h := newHarness(t, "", nil)
		beforeSuccessCommit = func() {
			if _, err := h.jobs.Retire(tctx, Scope{"acct1", "shop"}, h.now); err != nil {
				t.Error(err)
			}
		}
		t.Cleanup(func() { beforeSuccessCommit = nil })
		r, _ := finishEarly(t, h, 42000)
		if r.State != stateRunning || r.RetiredAt.IsZero() || r.Result != nil {
			t.Fatalf("row %+v, want running and retired", r)
		}
		h.track()
		wantState(t, h.row(r), stateFailed, media.CodeRetired, time.Minute.Milliseconds())
	})
	t.Run("after", func(t *testing.T) {
		h := newHarness(t, "", nil)
		r, task := finishEarly(t, h, 42000)
		if n, err := h.jobs.Retire(tctx, Scope{"acct1", "shop"}, h.now); err != nil || n != 1 {
			t.Fatalf("retire while the task may run: %d pending, %v, want 1", n, err)
		}
		if got := h.task(r); got.ARN != task.ARN || !got.Stopped {
			t.Fatalf("task %+v, want it stopped", got)
		}
		h.track()
		wantState(t, h.row(r), stateDone, "", time.Minute.Milliseconds())
		if n, err := h.jobs.Retire(tctx, Scope{"acct1", "shop"}, h.now); err != nil || n != 0 {
			t.Fatalf("retire after the stop: %d pending, %v, want 0", n, err)
		}
	})
	// A reaped account is retired once, best effort. When its only live row
	// had finished early, the pass must still find the account again and
	// retire what is left, or its done rows are kept for ever.
	t.Run("a gone account", func(t *testing.T) {
		h := newHarness(t, "", nil)
		h.jobs.d.AccountGone = func(_ context.Context, a string) (bool, error) { return a == "acct1", nil }
		old := h.history("acct1", "h1", video, media.ClassShort, 1000)
		r, _ := finishEarly(t, h, 42000)
		if n, err := h.jobs.Retire(tctx, Scope{Account: "acct1"}, h.now); err != nil || n != 1 {
			t.Fatalf("retire %d %v", n, err)
		}
		if err := h.jobs.Pass(tctx, h.now); err != nil {
			t.Fatal(err)
		}
		for _, j := range []Job{old, r} {
			if got := h.row(j); got.RetiredAt.IsZero() || !got.Settled {
				t.Fatalf("row %+v, want retired and settled", got)
			}
		}
	})
}

// failingReads is a results bucket that does not answer.
type failingReads struct {
	media.Grants
	reads *int
}

func (g failingReads) ReadResult(context.Context, string) ([]byte, error) {
	*g.reads++
	return nil, errors.New("s3 GetObject: SlowDown")
}

// TestAResultsOutageCostsOneRead: with two tasks running and a results
// bucket that fails, a pass tries one of them, changes neither and is not
// itself an error; the next pass answers both.
func TestAResultsOutageCostsOneRead(t *testing.T) {
	h := newHarness(t, "", nil)
	var rows []Job
	for _, a := range []string{"acct1", "acct2"} {
		r, _ := h.run(h.submit(a, "shop", "uploads/a.mov", video, "", 10<<20))
		h.codecSucceeds(r, 1000)
		rows = append(rows, r)
	}
	h.now = h.now.Add(time.Minute)
	good, reads := h.jobs.d.Grants, 0
	h.jobs.d.Grants = failingReads{good, &reads}
	h.track()
	if reads != 1 {
		t.Fatalf("%d reads of a bucket that does not answer, want 1", reads)
	}
	for _, r := range rows {
		if got := h.row(r); got.State != stateRunning {
			t.Fatalf("row %+v changed on a failed read", got)
		}
	}
	h.jobs.d.Grants = good
	h.track()
	for _, r := range rows {
		if got := h.row(r); got.State != stateDone || got.Settled {
			t.Fatalf("row %+v, want done and unsettled", got)
		}
	}
}

// submitReqOf is the request that made r.
func (h *harness) submitReqOf(r Job) SubmitRequest {
	return SubmitRequest{Account: r.Account, App: r.App, Incarnation: r.Incarnation, Bucket: r.Bucket,
		Key: r.Key, ETag: r.ETag, Preset: r.Preset, Class: r.Class, Bytes: r.Bytes, Now: h.now}
}
