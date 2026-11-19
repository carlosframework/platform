package mediatest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

var bg = context.Background()

func TestFakeEngineOutcomes(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	f := NewFakeEngine(func() time.Time { return now })
	k := media.ClassKey{Preset: media.PresetVideo720p, Class: media.ClassShort}
	req := func(x string) media.RunRequest {
		return media.RunRequest{Execution: x, Class: k, DeadlineS: 900, GrantExpiry: now.Add(time.Hour)}
	}
	f.Script(RunRejectedRetryable, RunRejectedFinal, RunAmbiguousCreated, RunAmbiguousNotCreated)
	var rej *media.Rejected
	if _, err := f.Run(bg, req("a")); !errors.As(err, &rej) || !rej.Retryable {
		t.Fatalf("retryable: %v", err)
	}
	if _, err := f.Run(bg, req("b")); !errors.As(err, &rej) || rej.Retryable {
		t.Fatalf("final: %v", err)
	}
	if arn, err := f.Run(bg, req("c")); arn != "" || !errors.Is(err, ErrTransport) {
		t.Fatalf("ambiguous created: %q %v", arn, err)
	}
	if task, ok, _ := f.ListByStartedBy(bg, "c"); !ok || task.Stopped || !task.StartedAt.IsZero() {
		t.Fatalf("the ambiguous-created task: %+v %v", task, ok)
	}
	if _, err := f.Run(bg, req("d")); !errors.Is(err, ErrTransport) {
		t.Fatalf("ambiguous not created: %v", err)
	}
	if _, ok, _ := f.ListByStartedBy(bg, "d"); ok {
		t.Fatal("ambiguous-not-created made a task")
	}
	arn, err := f.Run(bg, req("e"))
	if err != nil || arn == "" {
		t.Fatalf("ok: %q %v", arn, err)
	}
	if got := f.Executions(); strings.Join(got, ",") != "a,b,c,d,e" {
		t.Fatalf("executions %v", got)
	}
	if len(f.Requests("e")) != 1 {
		t.Fatal("requests")
	}

	// Misconfigure and repair.
	if f.CheckRevision(bg, k) != nil {
		t.Fatal("a sound class refused")
	}
	f.Misconfigure(k, "depends_on")
	var mis *media.Misconfigured
	if err := f.CheckRevision(bg, k); !errors.As(err, &mis) || mis.Check != "depends_on" {
		t.Fatalf("misconfigured: %v", err)
	}
	f.Misconfigure(k, "")
	if f.CheckRevision(bg, k) != nil {
		t.Fatal("a repaired class refused")
	}

	// Stop of a PENDING task: stopped, no start.
	if err := f.Stop(bg, arn, "test"); err != nil {
		t.Fatal(err)
	}
	found, missing, _ := f.Describe(bg, []string{arn, "arn:none"})
	if len(found) != 1 || !found[0].Stopped || !found[0].StartedAt.IsZero() || len(missing) != 1 {
		t.Fatalf("describe after stop: %+v %v", found, missing)
	}
	if err := f.Expire(arn); err != nil {
		t.Fatal(err)
	}
	if _, missing, _ := f.Describe(bg, []string{arn}); len(missing) != 1 {
		t.Fatal("an expired record is still described")
	}
}

// TestFakeEngineDeadlineBound (pre-flight F18): a running task the clock
// carries past start + deadline + grace is stopped at that bound by its
// deadline container, and a later Finish changes nothing.
func TestFakeEngineDeadlineBound(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	f := NewFakeEngine(func() time.Time { return now })
	k := media.ClassKey{Preset: media.PresetVideo720p, Class: media.ClassShort}
	arn, _ := f.Run(bg, media.RunRequest{Execution: "x", Class: k, DeadlineS: 900, GrantExpiry: now.Add(time.Hour)})
	start := now.Add(10 * time.Second)
	if err := f.Start(arn, start); err != nil {
		t.Fatal(err)
	}
	now = start.Add(2 * time.Hour)
	if err := f.Finish(arn, now, media.ExitDone); err != nil {
		t.Fatal(err)
	}
	task, _, _ := f.ListByStartedBy(bg, "x")
	if !task.Stopped || !task.StoppedAt.Equal(start.Add(900*time.Second+media.StopGrace)) || *task.DeadlineExit != media.DeadlineExitReached || *task.CodecExit != 137 {
		t.Fatalf("after the clock passed the bound: %+v", task)
	}

	// A task that sat PENDING past its grant: the timer exits at once, so
	// the bound is its start plus the grace.
	arn2, _ := f.Run(bg, media.RunRequest{Execution: "y", Class: k, DeadlineS: 900, GrantExpiry: now.Add(time.Hour)})
	late := now.Add(2 * time.Hour)
	now = late
	if err := f.Start(arn2, late); err != nil {
		t.Fatal(err)
	}
	now = late.Add(time.Minute)
	task, _, _ = f.ListByStartedBy(bg, "y")
	if !task.Stopped || !task.StoppedAt.Equal(late.Add(media.StopGrace)) {
		t.Fatalf("a task started past its grant: %+v", task)
	}

	// Finish and DeadlineFires inside the bound stop where they say.
	arn3, _ := f.Run(bg, media.RunRequest{Execution: "z", Class: k, DeadlineS: 900, GrantExpiry: now.Add(time.Hour)})
	s3 := now
	_ = f.Start(arn3, s3)
	if err := f.DeadlineFires(arn3, s3.Add(900*time.Second+17*time.Second)); err != nil {
		t.Fatal(err)
	}
	task, _, _ = f.ListByStartedBy(bg, "z")
	if !task.StoppedAt.Equal(s3.Add(917*time.Second)) || *task.DeadlineExit != 0 {
		t.Fatalf("deadline inside the grace: %+v", task)
	}
}

// TestFakeEngineEventualConsistency (whole-branch review round 2, A5): an
// ambiguous Run's task can be created after the call returns, and a task
// can be absent from ListByStartedBy for a while after it exists, while
// Tasks, the oracle, shows every task created.
func TestFakeEngineEventualConsistency(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	f := NewFakeEngine(func() time.Time { return now })
	k := media.ClassKey{Preset: media.PresetVideo720p, Class: media.ClassShort}
	req := func(x string) media.RunRequest {
		return media.RunRequest{Execution: x, Class: k, DeadlineS: 900, GrantExpiry: now.Add(time.Hour)}
	}
	listed := func(x string) bool {
		_, ok, err := f.ListByStartedBy(bg, x)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}

	// Created late, then hidden: nothing at all until Create, then a task
	// the lists do not show until Create + Hidden.
	f.SetLag(Lag{Create: 3 * time.Minute, Hidden: 2 * time.Minute})
	f.Script(RunAmbiguousCreatedLate)
	if arn, err := f.Run(bg, req("late")); arn != "" || !errors.Is(err, ErrTransport) {
		t.Fatalf("ambiguous created late: %q %v", arn, err)
	}
	if n := len(f.Tasks()); n != 0 || listed("late") || !f.Hidden("late") {
		t.Fatalf("at the call: %d tasks, listed %v, hidden %v", n, listed("late"), f.Hidden("late"))
	}
	now = now.Add(3*time.Minute - time.Second)
	if n := len(f.Tasks()); n != 0 {
		t.Fatalf("%d tasks before Create", n)
	}
	now = now.Add(time.Second)
	if n := len(f.Tasks()); n != 1 || listed("late") || !f.Hidden("late") {
		t.Fatalf("at Create: %d tasks, listed %v", n, listed("late"))
	}
	now = now.Add(2 * time.Minute)
	if !listed("late") || f.Hidden("late") {
		t.Fatal("not listed once Hidden passed")
	}

	// An ordinary Run's task is hidden from the lists for Hidden, but
	// Describe by its ARN answers at once.
	arn, err := f.Run(bg, req("ok"))
	if err != nil {
		t.Fatal(err)
	}
	if listed("ok") {
		t.Fatal("listed inside Hidden")
	}
	if found, _, _ := f.Describe(bg, []string{arn}); len(found) != 1 {
		t.Fatal("Describe by ARN waited for the lists")
	}

	// Hide holds a listed task back again, and never shortens a lag.
	f.SetLag(Lag{})
	now = now.Add(2 * time.Minute)
	if !listed("ok") {
		t.Fatal("not listed after its lag")
	}
	if err := f.Hide(arn, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if listed("ok") {
		t.Fatal("listed while hidden")
	}
	if err := f.Hide(arn, now); err != nil {
		t.Fatal(err)
	}
	if listed("ok") {
		t.Fatal("a shorter Hide shortened the lag")
	}
	now = now.Add(time.Minute)
	if !listed("ok") {
		t.Fatal("not listed after Hide's instant")
	}
}

func TestFakeGrantsObjects(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	g := NewFakeGrants(func() time.Time { return now })
	g.Objects["b/k"] = Object{Size: 5, ETag: "e"}
	g.Objects["b/bad"] = Object{Size: 5, ETag: "e", Infected: true}
	if h, err := g.Head(bg, "b", "k"); err != nil || h.Size != 5 || h.ETag != "e" {
		t.Fatalf("head %+v %v", h, err)
	}
	if _, err := g.Head(bg, "b", "bad"); !errors.Is(err, media.ErrDenied) {
		t.Fatalf("infected: %v", err)
	}
	if _, err := g.Head(bg, "b", "none"); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("absent: %v", err)
	}
	g.Results["x"] = []byte("{}")
	g.Results["big"] = make([]byte, media.MaxResultBytes+1)
	g.ResultTooLarge["flagged"] = true
	g.Results["flagged"] = []byte("{}")
	if b, err := g.ReadResult(bg, "x"); err != nil || string(b) != "{}" {
		t.Fatalf("read %q %v", b, err)
	}
	for _, x := range []string{"big", "flagged"} {
		if _, err := g.ReadResult(bg, x); !errors.Is(err, media.ErrResultTooLarge) {
			t.Fatalf("%s: %v", x, err)
		}
	}
	if _, err := g.ReadResult(bg, "none"); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("absent result: %v", err)
	}
	_ = g.DeleteResult(bg, "x")
	_ = g.DeleteOutputs(bg, "b", []string{"k", "gone"})
	if _, ok := g.Results["x"]; ok {
		t.Fatal("result not deleted")
	}
	if _, ok := g.Objects["b/k"]; ok {
		t.Fatal("output not deleted")
	}
	if strings.Join(g.Deleted, ",") != "carlos-deployment/media-results/x.json,b/k,b/gone" {
		t.Fatalf("deleted %v", g.Deleted)
	}

	// A grant expires with its hour.
	tr, _, err := g.Grant(bg, media.GrantRequest{Bucket: "b", SourceKey: "k2", SourceETag: "e2", OutputPrefix: "derived/k2/e2/video-720p/x/", Execution: "x",
		Outputs: []media.OutputFile{{Name: "video.mp4", ContentType: "video/mp4"}}})
	if err != nil {
		t.Fatal(err)
	}
	g.Objects["b/k2"] = Object{Size: 9, ETag: "e2"}
	if _, err := g.Fetch(tr.URL(tr.Source)); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	g.Objects["b/k2"] = Object{Size: 9, ETag: "changed"}
	if _, err := g.Fetch(tr.URL(tr.Source)); err == nil {
		t.Fatal("a GET after the object changed passed its If-Match")
	}
	now = now.Add(media.GrantLifetime + time.Second)
	if _, err := g.Fetch(tr.URL(tr.Source)); !errors.Is(err, media.ErrDenied) {
		t.Fatalf("an expired grant: %v", err)
	}
	if got := g.Granted["b/derived/k2/e2/video-720p/x/video.mp4"]; len(got) != 1 || got[0] != "x" {
		t.Fatalf("granted %v", got)
	}
}
