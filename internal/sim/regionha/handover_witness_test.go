package regionha

import "testing"

// Witnesses for the planned handover's rules (handover_test.go). Each is
// one hand-scheduled transaction on the witness world (A, B, C; host shop,
// plus blog where a scenario needs a second host). It draws nothing from
// any RNG.

func init() {
	witnesses = append(witnesses,
		witness{"take-authorizes-acquire", "take-authorizes-acquire", "I1",
			"a third box wins A's marker before the successor's take; a take that bypasses DecideAcquire runs the successor beside it", wHOTake},
		witness{"handover-authorizes-acquire", "handover-authorizes-acquire", "I1",
			"after C took and slept shop, C's stale hop reaches A; A's redirect names C; B acquires first; C treating the answer as authority runs beside B", wHOHandoverLocal},
		witness{"movestate-after-gate", "movestate-after-gate", "H1",
			"a direct request reaches A while shop moves; with the gate before MoveState, A and the holder both run the tenant pipeline", wHOGate},
		witness{"movestate-skips-marked", "movestate-skips-marked", "H1",
			"a marked stream request reaches A while shop moves; skipping MoveState lets it into A's app", wHOMarked},
		witness{"hold-after-loss", "hold-after-loss", "FA",
			"a request is held for shop when A loses the lease; checking the hold before the latch keeps it held", wHOLoss},
		witness{"replay-without-copy", "replay-without-copy", "I9",
			"C's hop with a large body reaches A while shop moves; marked replayable without a copy, it is held, redirected and sent again truncated", wHOCopy},
		witness{"replay-after-reset", "replay-after-reset", "I9",
			"C's hop to B resets after B's app ran it; sending it again reaches B's app twice", wHOReset},
		witness{"handover-on-second-attempt", "handover-on-second-attempt", "I4",
			"C's stale cache names B; B names A; C's second attempt reaches A while shop moves; a counter the retry paths do not share follows A's handover answer to a third attempt", wHOAttempt},
		witness{"desired-lowered-elsewhere", "desired-lowered-elsewhere", "I11",
			"replace: a terminate that also lowers desired makes the group terminate B, which holds shop", wHODesired},
		witness{"report-before-quiescence", "report-before-quiescence", "I11",
			"roll: A's acquire of blog is between GET and PUT as the drain starts; a report before it settles lets apply run with it in flight", wHOQuiesce},
		witness{"action-on-stale-report", "action-on-stale-report", "I11",
			"roll: A reboots after its report and keeps the fence; then an out-of-band drain --cancel lifts it and A acquires blog; acting on the old report applies while a lease names A", wHOStale},
		witness{"place-before-acks", "place-before-acks", "WD",
			"C's acknowledgement is slow; a drain that goes on without it closes A's gate while C still places blog on A (§6.3 rule 1)", wHOAcks},
		witness{"move-ignores-tickets", "move-ignores-tickets", "H1",
			"R3.2: a request gets its ticket just before shop's move and reaches A's app 3 s later; a move that waits only on the app stops first, and the ticketed request enters a stopped app", wHOTickets},
		witness{"fence-lift-on-unknown", "fence-lift-on-unknown", "I11",
			"replace: the stopped edge restarts while the terminate is delayed; lifting the fence on an unknown edge state lets it acquire blog before the terminate lands", wHOFence},
		witness{"fence-not-withdrawn", "fence-not-withdrawn", "WD",
			"roll: apply restarts A's agent behind the fence; blog's clean marker names A; a restarted agent that publishes itself placeable lets C place blog on A while A is fenced", wHOFencedRestart},
	)
}

// hoWitness is a scripted transaction of kind on the witness world, with
// the extra hosts added, prompt acknowledgements and takes, and no faults.
func hoWitness(w *world, kind string, extra ...string) *hoWorld {
	for _, h := range extra {
		w.hosts = append(w.hosts, h)
		w.s3[h] = &prefix{}
		w.owed[h] = map[string]bool{}
	}
	k := hoKnobs{
		Kind: kind, AckDelay: map[string]int{}, Ack2Delay: map[string]int{},
		Release: map[string]sleepOpts{}, ReleaseLat: map[string]int{}, TakeLat: map[string]int{},
		Race: map[string]bool{}, RestoreFails: map[string]bool{},
		PendingFor: 1, ReportDelay: 1, Reboot: -1, StrayCancel: -1, Restart: -1, Stop: "proven", Land: 3,
		EdgeRestart: -1, Poll: "running", Probe: "absent",
	}
	for _, h := range w.hosts {
		k.TakeLat[h] = 1
	}
	return newHO(w, nil, k)
}

// until runs seconds, with no background, until cond holds.
func (ho *hoWorld) until(t *testing.T, what string, cond func() bool) {
	for i := 0; i < 600; i++ {
		if cond() {
			return
		}
		ho.second(nil)
	}
	t.Errorf("witness: %s never happened", what)
}

func (ho *hoWorld) state(h string) string {
	if m := ho.moves[h]; m != nil {
		return m.State
	}
	return ""
}

func (ho *hoWorld) moving(h string) func() bool {
	return func() bool { s := ho.state(h); return s == "holding" || s == "releasing" }
}

// keepMoving puts a long request into A's app for h, so its move waits
// the whole in-flight drain.
func (ho *hoWorld) keepMoving(h string) {
	ho.arrive(ho.req("client", ho.nodeOf[ho.A], h, "none", 30))
}

func (ho *hoWorld) finishAll() {
	for i := 0; i < 600 && ho.phase != "done"; i++ {
		ho.second(nil)
	}
	ho.settle()
}

func wHOTake(t *testing.T, w *world) {
	A, _, _ := w.abc()
	ho := hoWitness(w, "roll")
	w.wake(A, sh, wakeOpts{}, nil)
	ho.k.Race[sh] = true
	ho.finishAll()
	n := 0
	for _, b := range w.boxes {
		if b.Entries[sh] != nil {
			n++
		}
	}
	expect(t, "take-authorizes-acquire", n == 1 && w.events["ho-take-lost-race"] == 1, "one box holds %s after a lost race (%d)", sh, n)
}

func wHOHandoverLocal(t *testing.T, w *world) {
	A, B, C := w.abc()
	ho := hoWitness(w, "roll", "blog")
	w.wake(A, sh, wakeOpts{}, nil)
	w.wake(B, "blog", wakeOpts{}, nil) // C is the roomiest successor
	ho.until(t, "the take", func() bool { return ho.state(sh) == "taken" })
	if C.Entries[sh] == nil {
		t.Errorf("setup: C did not take %s", sh)
		return
	}
	w.sleep(C, sh, sleepOpts{})
	ho.nodeOf[C].cache[sh] = A.Self.Ref
	ho.beforeLocal = func() { w.logf("B wakes %s first: %s", sh, w.wake(B, sh, wakeOpts{}, nil)) }
	r := ho.req("client", ho.nodeOf[C], sh, "none", 0)
	ho.arrive(r)
	expect(t, "handover-authorizes-acquire", r.Answer == "app" && r.Sends == 2 && w.events["ho-handover-local"] == 1, "the redirected request is served by B on its second attempt: %+v", r)
	ho.finishAll()
}

func wHOGate(t *testing.T, w *world) {
	A, _, _ := w.abc()
	ho := hoWitness(w, "roll")
	w.wake(A, sh, wakeOpts{}, nil)
	ho.until(t, "the move", ho.moving(sh))
	r := ho.req("client", ho.nodeOf[A], sh, "none", 0)
	ho.arrive(r)
	ho.finishAll()
	expect(t, "movestate-after-gate", r.Answer == "app" && r.HeldAt >= 0 && r.Pipeline == 1, "the held request is served once: %+v", r)
}

func wHOMarked(t *testing.T, w *world) {
	A, _, _ := w.abc()
	ho := hoWitness(w, "roll")
	w.wake(A, sh, wakeOpts{}, nil)
	ho.until(t, "the move", ho.moving(sh))
	r := ho.req("marked", ho.nodeOf[A], sh, "none", 0)
	ho.arrive(r)
	ho.finishAll()
	expect(t, "movestate-skips-marked", r.Answer == "app" && r.HeldAt >= 0, "the marked request is held, then served: %+v", r)
}

func wHOLoss(t *testing.T, w *world) {
	A, _, _ := w.abc()
	ho := hoWitness(w, "roll")
	w.wake(A, sh, wakeOpts{}, nil)
	ho.until(t, "the drain", func() bool { return ho.phase == "move" || ho.phase == "quiesce" })
	ho.keepMoving(sh)
	ho.until(t, "the move", ho.moving(sh))
	r := ho.req("client", ho.nodeOf[A], sh, "none", 0)
	ho.arrive(r)
	ho.loseLease(sh)
	ho.second(nil)
	expect(t, "hold-after-loss", r.Answer == "fa" && r.At == r.HeldAt, "the held request gets F-A's answer at once: %+v", r)
	ho.finishAll()
}

func wHOCopy(t *testing.T, w *world) {
	A, _, C := w.abc()
	ho := hoWitness(w, "roll")
	w.wake(A, sh, wakeOpts{}, nil)
	ho.until(t, "the drain", func() bool { return ho.phase == "move" || ho.phase == "quiesce" })
	ho.keepMoving(sh)
	ho.until(t, "the move", ho.moving(sh))
	ho.nodeOf[C].cache[sh] = A.Self.Ref
	r := ho.req("client", ho.nodeOf[C], sh, "large", 0)
	ho.arrive(r)
	expect(t, "replay-without-copy", r.Answer == "today" && r.Sends == 1 && len(r.Delivered) == 0, "a large body is refused at once, never held or sent again: %+v", r)
	ho.finishAll()
}

func wHOReset(t *testing.T, w *world) {
	_, B, C := w.abc()
	ho := hoWitness(w, "roll")
	w.wake(B, sh, wakeOpts{}, nil)
	ho.nodeOf[C].reset = true
	r := ho.req("client", ho.nodeOf[C], sh, "small", 0)
	ho.arrive(r)
	expect(t, "replay-after-reset", r.Answer == "reset" && len(r.Delivered) == 1, "a reset after the send is not sent again: %+v", r)
	ho.finishAll()
}

func wHOAttempt(t *testing.T, w *world) {
	A, B, C := w.abc()
	ho := hoWitness(w, "roll")
	w.wake(A, sh, wakeOpts{}, nil)
	ho.until(t, "the drain", func() bool { return ho.phase == "move" || ho.phase == "quiesce" })
	ho.keepMoving(sh)
	ho.until(t, "the move", ho.moving(sh))
	ho.nodeOf[C].cache[sh] = B.Self.Ref
	r := ho.req("client", ho.nodeOf[C], sh, "none", 0)
	ho.arrive(r)
	expect(t, "handover-on-second-attempt", r.Answer == "today" && r.Sends == 2 && r.HeldAt < 0, "a second attempt reaching A is answered at once: %+v", r)
	ho.finishAll()
}

func wHODesired(t *testing.T, w *world) {
	A, B, _ := w.abc()
	ho := hoWitness(w, "replace")
	w.wake(A, sh, wakeOpts{}, nil)
	ho.finishAll()
	expect(t, "desired-lowered-elsewhere", w.isTerminated(A) && !w.isTerminated(B) && ho.desired == 3, "only A is terminated and desired is restored (desired %d)", ho.desired)
}

func wHOQuiesce(t *testing.T, w *world) {
	A, _, _ := w.abc()
	ho := hoWitness(w, "roll", "blog")
	w.wake(A, sh, wakeOpts{}, nil)
	if !ho.beginPending() || A.Pending["blog"] == nil {
		t.Errorf("setup: no pending acquire of blog on A")
	}
	ho.finishAll()
	expect(t, "report-before-quiescence", w.events["ho-pending-settled"] == 1 && w.events["ho-moved"] == 2, "the pending acquire settles and both hosts move")
}

func wHOStale(t *testing.T, w *world) {
	A, _, C := w.abc()
	ho := hoWitness(w, "roll", "blog")
	ho.k.ReportDelay = 8
	w.wake(A, sh, wakeOpts{}, nil)
	ho.until(t, "the report", func() bool { return ho.phase == "report" })
	// A reboot keeps the persistent fence: the new incarnation is fenced,
	// publishes itself withdrawn, and no box places blog on it.
	ho.agentDown(true)
	ho.agentUp()
	expect(t, "action-on-stale-report", ho.fence == ho.txn, "the reboot keeps the fence")
	ho.second(nil)
	expect(t, "action-on-stale-report", ho.denied(ho.nodeOf[C], A) && ho.denied(ho.nodeOf[A], A), "the fenced agent is withdrawn")
	// An out-of-band cancel lifts the fence; blog is then placed on A.
	ho.k.StrayCancel = ho.sec + 1 - ho.phaseAt
	ho.second(nil)
	// The cancel publishes A placeable again (the fence no longer
	// withdraws it); C folds that before it places blog.
	ho.until(t, "C's fold of the cancel", func() bool { return ho.nodeOf[C].seen == len(ho.pubs)-1 })
	r := ho.req("client", ho.nodeOf[C], "blog", "none", 0)
	ho.arrive(r)
	ho.finishAll()
	expect(t, "action-on-stale-report", w.events["ho-stray-cancel"] == 1 && w.events["ho-precheck-refused"] == 1 && w.events["ho-roll-applied"] == 0, "the pre-action check refuses after the cancel")
}

func wHOAcks(t *testing.T, w *world) {
	A, _, C := w.abc()
	ho := hoWitness(w, "roll", "blog")
	ho.k.AckDelay[C.Self.Ref] = 30
	w.wake(A, sh, wakeOpts{}, nil)
	w.wake(A, "blog", wakeOpts{}, nil)
	w.sleep(A, "blog", sleepOpts{})
	ho.until(t, "the withdrawal", func() bool { return ho.phase == "withdraw" })
	for i := 0; i < 4; i++ {
		ho.second(nil)
	}
	r := ho.req("client", ho.nodeOf[C], "blog", "none", 0)
	ho.arrive(r)
	ho.finishAll()
	expect(t, "place-before-acks", r.Answer == "app" && w.events["ho-moved"] == 2, "A acquires blog before its gate closes and moves it: %+v", r)
}

func wHOFence(t *testing.T, w *world) {
	A, _, C := w.abc()
	ho := hoWitness(w, "replace", "blog")
	ho.k.Land, ho.k.EdgeRestart, ho.k.Poll = 10, 2, "unknown"
	w.wake(A, sh, wakeOpts{}, nil)
	ho.until(t, "the restart", func() bool { return ho.phase == "watch" && ho.sec-ho.phaseAt >= 4 })
	r := ho.req("client", ho.nodeOf[C], "blog", "none", 0)
	ho.arrive(r)
	ho.finishAll()
	// The restarted edge is fenced and publishes itself withdrawn: C
	// places blog on another box, and A starts nothing.
	expect(t, "fence-lift-on-unknown", r.Answer == "app" && A.Entries["blog"] == nil && w.events["ho-start-refused-fenced"] == 0, "the restarted edge is fenced and withdrawn: %+v", r)
}

func wHOFencedRestart(t *testing.T, w *world) {
	A, _, C := w.abc()
	ho := hoWitness(w, "roll", "blog")
	w.wake(A, sh, wakeOpts{}, nil)
	w.wake(A, "blog", wakeOpts{}, nil)
	w.sleep(A, "blog", sleepOpts{}) // a clean marker naming A (§6.3 rule 1)
	ho.until(t, "the roll's apply", func() bool { return ho.phase == "exit" })
	ho.until(t, "C's fold of the restarted agent's file", func() bool { return ho.nodeOf[C].seen == len(ho.pubs)-1 })
	if ho.fence == "" {
		t.Errorf("setup: the fence was cleared before the request (phase %s)", ho.phase)
	}
	r := ho.req("client", ho.nodeOf[C], "blog", "none", 0)
	ho.arrive(r)
	ho.finishAll()
	expect(t, "fence-not-withdrawn", r.Answer == "app" && A.Entries["blog"] == nil && w.events["ho-start-refused-fenced"] == 0, "the restarted agent is withdrawn while fenced: %+v", r)
}

func wHOTickets(t *testing.T, w *world) {
	A, _, _ := w.abc()
	ho := hoWitness(w, "roll")
	w.wake(A, sh, wakeOpts{}, nil)
	ho.until(t, "quiescence", func() bool { return ho.phase == "quiesce" })
	if ho.moves[sh] != nil {
		t.Errorf("setup: the move started before the ticket")
	}
	r := ho.req("client", ho.nodeOf[A], sh, "none", 1)
	r.Admit = 3
	ho.arrive(r)
	expect(t, "move-ignores-tickets", r.Ticket && r.HeldAt < 0 && len(ho.admitted) == 1, "the request is ticketed, not held: %+v", r)
	ho.finishAll()
	expect(t, "move-ignores-tickets", r.Answer == "app" && len(r.Delivered) == 1 && w.events["ho-moved"] == 1, "the move waits for the ticket; the request is served on A: %+v", r)
}

// TestHandoverEveryActionFires: over 200 seeds of the unmutated walk every
// handover action completes, and every path the handover rules guard is
// reached. ho-handover-not-followed is left out: A answers a second
// attempt at once (R3.3), so the first box's own H3 check is defence in
// depth that the unmutated walk cannot reach.
func TestHandoverEveryActionFires(t *testing.T) {
	saved := mutated
	mutated = ""
	defer func() { mutated = saved }()
	done, events := map[string]int{}, map[string]int{}
	for seed := int64(1); seed <= 200; seed++ {
		ho := newRandomHO(seed)
		ho.run()
		for k, v := range ho.done {
			done[k] += v
		}
		for k, v := range ho.w.events {
			events[k] += v
		}
		if len(ho.w.violations) > 0 {
			t.Errorf("seed %d: %v", seed, ho.w.violations)
		}
	}
	names := map[string]bool{}
	for _, a := range hoActions {
		if names[a.name] {
			t.Errorf("action %q registered twice", a.name)
		}
		names[a.name] = true
		if done[a.name] == 0 {
			t.Errorf("action %q never completed over 200 seeds", a.name)
		}
	}
	for _, e := range []string{
		"ho-standby", "ho-withdrawn", "ho-ack-slow", "ho-drain-failed-ack", "ho-pending-begun", "ho-pending-settled",
		"ho-move-start", "ho-held", "ho-hold-released", "ho-hold-bound", "ho-refused-at-once", "ho-moved",
		"ho-take-raced", "ho-take-lost-race", "ho-take-timeout", "ho-move-failed", "ho-unclean-release",
		"ho-lease-loss", "ho-fa", "ho-cut", "ho-wait-restore", "ho-admitted-entered", "ho-admitted-stopped",
		"ho-redirect", "ho-redirect-read", "ho-successor-slept", "ho-handover-answer", "ho-handover-followed",
		"ho-handover-local", "ho-local-raced", "ho-retry-named",
		"ho-reset-after-send", "ho-dial-before-send", "ho-placed-on-A", "ho-start-refused", "ho-start-refused-fenced",
		"ho-drained", "ho-reboot", "ho-stray-cancel", "ho-agent-restart", "ho-precheck-refused",
		"ho-roll-applied", "ho-edge-stop-unproven", "ho-terminate-dispatched", "ho-edge-restart",
		"ho-replaced", "ho-removed", "ho-replacement-launched", "ho-drain-failed", "ho-cancel",
		"ho-answer-app", "ho-answer-today", "ho-answer-fa", "ho-answer-cut", "ho-answer-reset",
	} {
		if events[e] == 0 {
			t.Errorf("no %s over 200 seeds", e)
		}
	}
	t.Logf("completed: %v", done)
}
