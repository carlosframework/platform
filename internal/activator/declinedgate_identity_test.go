package activator

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// Merge of zdd-flag-readiness (main's Task 9): on a box that declined
// CARLOS_SWAP=overlap and honours failure records or hold-ran markers, the
// live exec gate is asked about the build a live-link start is about to
// run. On this branch a cold wake does not exec the live link: step 2b
// captures the link once, records that build and runs the captured file by
// path (StartGenExe, SeedExe, a worker's onto), and a sidecar on an
// unstaged generation does the same. Main's backend checks sit on the
// live-link arms only (exe == "", onto == nil), so the capture itself must
// ask the gate, and before the record: a build the box will not start is
// never named as the one about to run (settings spec §4.2), so a refusal
// completes no request.

// A cold instance wake whose live link names a held build runs nothing and
// records nothing; one whose link names a build the gate passes is asked
// about exactly that build and runs it.
func TestTheDeclinedGateIsAskedAboutTheCapturedWakeBeforeItsRecord(t *testing.T) {
	a, b := identityActivator(t, "v2")
	b.restoreFresh = true
	l := &execLog{}
	a.BeforeExec = recordInto(b, l)
	g := &liveGate{refuse: map[string]bool{"v2": true}}
	a.SetLiveExecGate(g.gate)
	_, err := a.beginRequest(context.Background(), seeded(identityRoute(t, "one.example.com")))
	if !errors.Is(err, errLiveHeld) {
		t.Fatalf("err = %v, want the gate's refusal", err)
	}
	if calls, _, _ := l.seen(); len(calls) != 0 {
		t.Fatalf("records %v: a build the box will not start was recorded", calls)
	}
	if b.startCount() != 0 || b.seedCount() != 0 {
		t.Fatalf("started %d, seeded %d: held v2 ran", b.startCount(), b.seedCount())
	}
	if got := g.builds(); !slices.Equal(got, []string{"v2"}) {
		t.Fatalf("gate asked %v, want [v2]", got)
	}
	waitFor(t, "the lease to go back", func() bool { return b.releaseCount() == 1 })

	b.setLive("v1")
	done, err := a.beginRequest(context.Background(), identityRoute(t, "one.example.com"))
	if err != nil {
		t.Fatalf("wake onto v1 = %v", err)
	}
	done()
	if got := g.builds(); !slices.Equal(got, []string{"v2", "v1"}) {
		t.Fatalf("gate asked %v, want [v2 v1]", got)
	}
	if got := identityEvents(b); !slices.Equal(got, []string{"record v1", "start v1"}) {
		t.Fatalf("events %v, want v1 recorded and started", got)
	}
}

// A worker wake execs its captured identity (onto), which the backend's
// gate never asks about: step 2b asks it, before the record.
func TestTheDeclinedGateIsAskedAboutTheCapturedWorkerWake(t *testing.T) {
	a, b, _, _, _ := stagedActivator(t)
	b.fakeBackend.setIdentity("v2")
	l := &execLog{}
	a.BeforeExec = l.hook
	g := &liveGate{refuse: map[string]bool{"v2": true}}
	a.SetLiveExecGate(g.gate)
	host := "bot.x.internal"
	if err := a.WakeWorker(alwaysOnWorkerRoute(host)); !errors.Is(err, errLiveHeld) {
		t.Fatalf("WakeWorker = %v, want the gate's refusal", err)
	}
	if got := b.calls(); len(got) != 0 {
		t.Fatalf("staged spawns %v: held v2 ran", got)
	}
	if calls, _, _ := l.seen(); len(calls) != 0 {
		t.Fatalf("records %v: a build the box will not start was recorded", calls)
	}
	if got := g.builds(); !slices.Equal(got, []string{"v2"}) {
		t.Fatalf("gate asked %v, want [v2]", got)
	}
}

// A sidecar whose generation names no staged file resolves the live link
// and runs that file by path: the gate is asked about it first, and a
// refusal records and starts nothing (the instance keeps serving).
func TestTheDeclinedGateIsAskedAboutAnUnstagedSidecarsCapture(t *testing.T) {
	a, b := sidecarActivator(t, "")
	host := "one.example.com"
	done, err := a.beginRequest(context.Background(), identityRoute(t, host))
	if err != nil {
		t.Fatal(err)
	}
	done()
	if gen, _ := a.entryGen(host); gen.StagedPath != "" || b.sidecarStartCount() != 1 {
		t.Fatalf("setup: generation %+v, %d live-link sidecars", gen, b.sidecarStartCount())
	}
	b.fakeBackend.setIdentity("v2")
	l := &execLog{}
	a.BeforeExec = l.hook
	g := &liveGate{refuse: map[string]bool{"v2": true}}
	a.SetLiveExecGate(g.gate)
	b.lastSidecar().kill()
	a.sweepOnce()
	waitFor(t, "the refused restart", func() bool { return len(g.builds()) > 0 && a.sidecarSettled(host) })
	if sc := b.sidecarsOn(); len(sc) != 0 || b.sidecarStartCount() != 1 {
		t.Fatalf("sidecars %+v, %d live-link: held v2 ran beside the instance", sc, b.sidecarStartCount())
	}
	if calls, _, _ := l.seen(); len(calls) != 0 {
		t.Fatalf("records %v: a build the box will not start was recorded", calls)
	}
	if _, ok := a.entryGen(host); !ok {
		t.Fatal("the instance stopped serving over its sidecar's refusal")
	}
}
