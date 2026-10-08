package provision

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func moveTestRecord(t *testing.T, s release.Store) Record {
	t.Helper()
	rec := Record{Schema: 1, Host: "a.go.example.com", Slug: "s", App: "app", Account: "bab", Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC()}
	if err := CreateRecord(context.Background(), s, rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestMoveStartWritesTheJournalHead(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec := moveTestRecord(t, s)
	now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	p := MoveStart{ID: "mv_abcdefghijklmnopqrstuvwxyz", Incarnation: strings.Repeat("ab", 32), From: "ie", To: "uk", Cut: "auto", By: "ops@example.com", Now: now}
	got, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, MoveStartTransition(p))
	if err != nil {
		t.Fatal(err)
	}
	m := got.Move
	if m.ID != p.ID || m.Incarnation != p.Incarnation || m.From != "ie" || m.To != "uk" || m.Cut != "auto" || m.RequestedBy != p.By || m.State != MovePreparing || !m.RequestedAt.Equal(now) || m.UpdatedAt.IsZero() || m.Legacy() {
		t.Fatalf("journal head: %+v", m)
	}
	if got.Region != "ie" {
		t.Fatal("the request moved the region")
	}
	// Refusals: in flight, same region, a replica, a bad id, a bad cut mode.
	for name, bad := range map[string]MoveStart{
		"in flight": p,
	} {
		if _, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, MoveStartTransition(bad)); !errors.Is(err, ErrMoveConflict) {
			t.Fatalf("%s: err %v, want ErrMoveConflict", name, err)
		}
	}
	s2 := release.NewDirStore(t.TempDir())
	rec2 := moveTestRecord(t, s2)
	for name, bad := range map[string]MoveStart{
		"same region": {ID: p.ID, Incarnation: p.Incarnation, From: "ie", To: "ie", Cut: "auto", Now: now},
		"bad id":      {ID: "mv_short", Incarnation: p.Incarnation, From: "ie", To: "uk", Cut: "auto", Now: now},
		"bad cut":     {ID: p.ID, Incarnation: p.Incarnation, From: "ie", To: "uk", Cut: "sometime", Now: now},
		"wrong from":  {ID: p.ID, Incarnation: p.Incarnation, From: "us", To: "uk", Cut: "auto", Now: now},
		"no inc":      {ID: p.ID, To: "uk", From: "ie", Cut: "auto", Now: now},
	} {
		if _, err := SetRecordMove(context.Background(), s2, rec2.Account, rec2.App, rec2.Host, MoveStartTransition(bad)); !errors.Is(err, ErrMoveConflict) {
			t.Fatalf("%s: err %v, want ErrMoveConflict", name, err)
		}
	}
	replica := Record{Schema: 1, Host: "r.go.example.com", Slug: "s", App: "app", Account: "bab", Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC(), Role: "replica"}
	if err := CreateRecord(context.Background(), s2, replica); err != nil {
		t.Fatal(err)
	}
	if _, err := SetRecordMove(context.Background(), s2, "bab", "app", replica.Host, MoveStartTransition(p)); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("replica: %v", err)
	}
}

// Review Focus 1: a move a v0.22 console wrote has no id. The journal
// calls it legacy; the legacy transitions still drive it (the legacy path
// stays while the switch is off, Task 0), and no guarded transition
// accepts it.
func TestMoveStateLegacyRecordIsRefusedByTheGuard(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec := moveTestRecord(t, s)
	if _, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, MoveRequest("uk", time.Now())); err != nil {
		t.Fatal(err)
	}
	got, _ := GetRecord(context.Background(), s, rec.Account, rec.App, rec.Host)
	if !got.Move.Legacy() {
		t.Fatal("an id-less move is legacy")
	}
	g := MoveGuard{ID: "mv_abcdefghijklmnopqrstuvwxyz", Incarnation: strings.Repeat("ab", 32)}
	for name, tr := range map[string]func(*Record) error{
		"promote":        MoveGuardedPromoteReady(g, time.Now(), MoveInputs{}),
		"cut":            MoveGuardedCut(g),
		"abort":          MoveGuardedAbort(g),
		"abort complete": MoveGuardedAbortComplete(g, time.Now()),
		// A guard with no id at all must not match an id-less move either.
		"promote, empty guard": MoveGuardedPromoteReady(MoveGuard{}, time.Now(), MoveInputs{}),
	} {
		if _, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, tr); !errors.Is(err, ErrMoveConflict) {
			t.Fatalf("guarded %s on a legacy move: %v", name, err)
		}
	}
	// The legacy transitions still work, unchanged.
	if _, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, MovePromoteReady(time.Now())); err != nil {
		t.Fatal(err)
	}
	if _, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, MoveAbort()); err != nil {
		t.Fatal(err)
	}
	if _, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, MoveAbortComplete()); err != nil {
		t.Fatal(err)
	}
}

// The switch-off contract: a record written by the legacy transitions
// carries exactly the journal keys main wrote, none of the new ones.
func TestLegacyMoveRecordKeepsMainsKeys(t *testing.T) {
	rec := &Record{Region: "ie"}
	if err := MoveRequest("uk", time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC))(rec); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(rec.Move)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"to":"uk","state":"preparing","requested_at":"2026-10-06T09:00:00Z","updated_at":"0001-01-01T00:00:00Z"}`
	if string(body) != want {
		t.Fatalf("legacy journal drifted:\n got %s\nwant %s", body, want)
	}
	out, err := json.Marshal(Record{Region: "ie"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "last_move") {
		t.Fatalf("a record at rest grew last_move: %s", out)
	}
}

func TestGuardedPromoteReadyPinsTheInputs(t *testing.T) {
	g := MoveGuard{ID: "mv_abcdefghijklmnopqrstuvwxyz", Incarnation: strings.Repeat("ab", 32)}
	now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	in := MoveInputs{BundleETags: map[string]string{"app": "e1"}, OverlayETag: "o1", Release: "v1", FilesPlain: "f1", EnvReport: "r1"}
	rec := &Record{Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, State: MovePreparing}}
	if err := MoveGuardedPromoteReady(g, now, in)(rec); err != nil {
		t.Fatal(err)
	}
	m := rec.Move
	if m.State != MoveReady || m.ReadyAt == nil || !m.ReadyAt.Equal(now) {
		t.Fatalf("not ready: %+v", m)
	}
	if m.Inputs == nil || m.Inputs.OverlayETag != "o1" || m.Inputs.Release != "v1" || m.Inputs.FilesPlain != "f1" || m.Inputs.EnvReport != "r1" || m.Inputs.BundleETags["app"] != "e1" {
		t.Fatalf("inputs not pinned: %+v", m.Inputs)
	}
	in.BundleETags["app"] = "changed"
	if m.Inputs.BundleETags["app"] != "e1" {
		t.Fatal("the pinned inputs alias the caller's map")
	}
	// A second promote is refused and does not re-pin.
	if err := MoveGuardedPromoteReady(g, now, MoveInputs{Release: "v2"})(rec); !errors.Is(err, ErrMoveConflict) || rec.Move.Inputs.Release != "v1" {
		t.Fatalf("second promote: %v %+v", err, rec.Move.Inputs)
	}
	// A refused promote leaves a preparing move without inputs.
	other := &Record{Move: &MoveState{ID: "mv_bbbbbbbbbbbbbbbbbbbbbbbbbb", Incarnation: g.Incarnation, State: MovePreparing}}
	if err := MoveGuardedPromoteReady(g, now, in)(other); !errors.Is(err, ErrMoveConflict) || other.Move.Inputs != nil || other.Move.State != MovePreparing {
		t.Fatalf("guard mismatch: %v %+v", err, other.Move)
	}
}

func TestGuardedCutAndAbortComplete(t *testing.T) {
	g := MoveGuard{ID: "mv_abcdefghijklmnopqrstuvwxyz", Incarnation: strings.Repeat("ab", 32)}
	rec := &Record{Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, State: MovePreparing}}
	if err := MoveGuardedCut(g)(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("cut from preparing: %v", err)
	}
	rec.Move.State = MoveReady
	// G1: a ready move with no pinned inputs cannot be cut.
	if err := MoveGuardedCut(g)(rec); !errors.Is(err, ErrMoveConflict) || rec.Move.State != MoveReady || rec.Move.CutPhase != "" {
		t.Fatalf("cut on nil inputs: %v %+v", err, rec.Move)
	}
	rec.Move.Inputs = &MoveInputs{Release: "v1"}
	if err := MoveGuardedCut(g)(rec); err != nil || rec.Move.State != MoveCutting || rec.Move.CutPhase != CutRequested {
		t.Fatalf("cut from ready: %v %+v", err, rec.Move)
	}
	if err := MoveGuardedCut(g)(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("second cut: %v", err)
	}
	// Incarnation mismatch alone is refused.
	stale := MoveGuard{ID: g.ID, Incarnation: strings.Repeat("cd", 32)}
	if err := MoveGuardedAbort(stale)(rec); !errors.Is(err, ErrMoveConflict) || rec.Move.State != MoveCutting {
		t.Fatalf("stale incarnation: %v", err)
	}
	// Abort from cutting/requested, then abort-complete records the outcome.
	if err := MoveGuardedAbort(g)(rec); err != nil || rec.Move.State != MoveAborting {
		t.Fatalf("abort: %v %+v", err, rec.Move)
	}
	now := time.Date(2026, 10, 6, 9, 5, 0, 0, time.UTC)
	if err := MoveGuardedAbortComplete(g, now)(rec); err != nil {
		t.Fatal(err)
	}
	if rec.Move != nil || rec.LastMove == nil || rec.LastMove.ID != g.ID || rec.LastMove.Outcome != "aborted" || !rec.LastMove.At.Equal(now) {
		t.Fatalf("outcome: move %+v last %+v", rec.Move, rec.LastMove)
	}
	if err := MoveGuardedAbortComplete(g, now)(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("abort-complete with no move: %v", err)
	}
}

func TestGuardedAbortLegalStates(t *testing.T) {
	g := MoveGuard{ID: "mv_abcdefghijklmnopqrstuvwxyz", Incarnation: strings.Repeat("ab", 32)}
	cases := []struct {
		state, cutPhase string
		ok              bool
	}{
		{MovePreparing, "", true}, {MoveReady, "", true},
		{MoveCutting, CutRequested, true}, {MoveCutting, CutAdmitted, false},
		{MoveLanding, "", false}, {MoveRollingBack, "", false}, {MoveReverting, "", false},
		{MoveAborting, "", false}, {"future", "", false},
	}
	for _, c := range cases {
		m := &MoveState{ID: g.ID, Incarnation: g.Incarnation, State: c.state, CutPhase: c.cutPhase}
		rec := &Record{Move: m}
		err := MoveGuardedAbort(g)(rec)
		if (err == nil) != c.ok {
			t.Fatalf("abort from %s/%s: err %v", c.state, c.cutPhase, err)
		}
	}
	// The legacy MoveAbort keeps its allowlist (P0's rule): cutting refused.
	rec := &Record{Move: &MoveState{State: MoveCutting}}
	if err := MoveAbort()(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatal("legacy abort from cutting must stay refused")
	}
}

func TestGuardedTransitionsRefuseAReplacementMove(t *testing.T) {
	now := time.Now()
	gA := MoveGuard{ID: "mv_aaaaaaaaaaaaaaaaaaaaaaaaaa", Incarnation: strings.Repeat("ab", 32)}
	// A's worker observed preparing; the operator aborted A and requested
	// B, which is preparing too.
	rec := &Record{Region: "ie", Move: &MoveState{ID: "mv_bbbbbbbbbbbbbbbbbbbbbbbbbb", Incarnation: gA.Incarnation, From: "ie", To: "uk", State: MovePreparing}}
	if err := MoveGuardedPromoteReady(gA, now, MoveInputs{})(rec); !errors.Is(err, ErrMoveConflict) || rec.Move.State != MovePreparing {
		t.Fatalf("A's round promoted B: %v %+v", err, rec.Move)
	}
	rec.Move.State = MoveAborting
	if err := MoveGuardedAbortComplete(gA, now)(rec); !errors.Is(err, ErrMoveConflict) || rec.Move == nil {
		t.Fatalf("A's abort cleared B: %v", err)
	}
	if rec.LastMove != nil {
		t.Fatalf("A's refused abort left an outcome: %+v", rec.LastMove)
	}
}

func TestInstanceStoreEnv(t *testing.T) {
	if got := InstanceStoreEnv(&Record{Slug: "s"}); got != "s" {
		t.Fatalf("no environment: %q", got)
	}
	if got := InstanceStoreEnv(&Record{Slug: "s", Environment: "canary"}); got != "canary" {
		t.Fatalf("named environment: %q", got)
	}
}

func TestManifestReadyPathDefault(t *testing.T) {
	if (Manifest{}).ReadyPathOrDefault() != "/" {
		t.Fatal("default ready path")
	}
	if (Manifest{Moves: &MovesManifest{ReadyPath: "/healthz"}}).ReadyPathOrDefault() != "/healthz" {
		t.Fatal("declared ready path")
	}
	if (Manifest{Moves: &MovesManifest{}}).ReadyPathOrDefault() != "/" {
		t.Fatal("empty declaration keeps the default")
	}
}

func cutTestGuard() MoveGuard {
	return MoveGuard{ID: "mv_abcdefghijklmnopqrstuvwxyz", Incarnation: strings.Repeat("ab", 32)}
}

func TestCutPhasesAdvanceInOrderUnderTheGuard(t *testing.T) {
	g := cutTestGuard()
	now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	rec := &Record{Region: "ie", Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, From: "ie", To: "uk", State: MoveReady, Inputs: &MoveInputs{Release: "v1"}}}
	if err := MoveGuardedCut(g)(rec); err != nil || rec.Move.State != MoveCutting || rec.Move.CutPhase != CutRequested {
		t.Fatalf("auto cut: %v %+v", err, rec.Move)
	}
	deadline := now.Add(115 * time.Second)
	if err := MoveAdmit(g, now, 120, deadline)(rec); err != nil || rec.Move.CutPhase != CutAdmitted || !rec.Move.CutDeadline.Equal(deadline) || !rec.Move.CutAt.Equal(now) || rec.Move.CutBudgetS != 120 || rec.Move.Inputs.Release != "v1" {
		t.Fatalf("admit: %v %+v", err, rec.Move)
	}
	// Wrong incarnation: refused.
	if err := MoveCutPhase(MoveGuard{ID: g.ID, Incarnation: strings.Repeat("cd", 32)}, CutAdmitted, CutStopping, nil)(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("wrong guard: %v", err)
	}
	// Skipping a phase: refused.
	if err := MoveCutPhase(g, CutStopping, CutStopped, nil)(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("skip: %v", err)
	}
	// Source digests are recorded at stopped only.
	if err := MoveRecordSource(g, MoveSource{FinalTXID: 1})(rec); !errors.Is(err, ErrMoveConflict) || rec.Move.Source != nil {
		t.Fatalf("source before stopped: %v", err)
	}
	for _, step := range [][2]string{{CutAdmitted, CutStopping}, {CutStopping, CutStopped}} {
		if err := MoveCutPhase(g, step[0], step[1], nil)(rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := MoveRecordSource(g, MoveSource{FinalTXID: 42, TimersSHA256: "sha256:t"})(rec); err != nil || rec.Move.Source.FinalTXID != 42 {
		t.Fatalf("source: %v", err)
	}
	// A replay of the same transition succeeds, and the record keeps its
	// own copy of the files digest: the caller mutating its value after
	// the call does not reach the record (P2-T1-1).
	files := &MoveFilesDigest{Plain: "sha256:p", Sealed: "sha256:s", Bytes: 7, Entries: 2}
	src := MoveSource{FinalTXID: 42, TimersSHA256: "sha256:t", Files: files}
	for i := 0; i < 2; i++ {
		if err := MoveRecordSource(g, src)(rec); err != nil || rec.Move.Source.FinalTXID != 42 {
			t.Fatalf("source replay %d: %v", i, err)
		}
	}
	if rec.Move.Source.Files == nil || rec.Move.Source.Files == files {
		t.Fatalf("the record shares the caller's files digest: %p vs %p", rec.Move.Source.Files, files)
	}
	want := MoveFilesDigest{Plain: "sha256:p", Sealed: "sha256:s", Bytes: 7, Entries: 2}
	files.Plain, files.Sealed, files.Bytes, files.Entries = "x", "y", 99, 99
	src.Files = nil
	if got := *rec.Move.Source.Files; got != want {
		t.Fatalf("the record's files digest followed the caller's: %+v, want %+v", got, want)
	}
	for _, step := range [][2]string{{CutStopped, CutStaged}, {CutStaged, CutArchived}} {
		if err := MoveCutPhase(g, step[0], step[1], nil)(rec); err != nil {
			t.Fatal(err)
		}
	}
	// Abort is refused past requested.
	if err := MoveGuardedAbort(g)(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatal("abort past admitted")
	}
	// The cut cannot step to flipped: only MoveFlip writes it.
	if err := MoveCutPhase(g, CutArchived, CutFlipped, nil)(rec); !errors.Is(err, ErrMoveConflict) || rec.Move.CutPhase != CutArchived {
		t.Fatalf("a phase step to flipped: %v", err)
	}
	ld := now.Add(10 * time.Minute)
	if err := MoveFlip(g, now, ld)(rec); err != nil || rec.Region != "uk" || rec.Move.State != MoveLanding || rec.Move.CutPhase != CutFlipped || rec.Move.LandingPhase != LandChecking || !rec.Move.LandingDeadline.Equal(ld) || !rec.Move.FlippedAt.Equal(now) {
		t.Fatalf("flip: %v %+v", err, rec)
	}
	if err := MoveFlip(g, now, ld)(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatal("a second flip")
	}
	if err := MoveLandingPhase(g, LandChecking, LandParking, nil)(rec); err != nil || rec.Move.LandingPhase != LandParking {
		t.Fatalf("landing phase: %v", err)
	}
	if err := MoveLandingPhase(g, LandParking, LandPublished, nil)(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatal("a landing phase skipped")
	}
	stamped := false
	if err := MoveLandingPhase(g, LandParking, LandBuilding, func(m *MoveState) { stamped = m.LandingPhase == LandBuilding })(rec); err != nil || !stamped {
		t.Fatalf("landing stamp: %v", err)
	}
	if err := MoveLandingPhase(MoveGuard{ID: g.ID, Incarnation: strings.Repeat("cd", 32)}, LandBuilding, LandPublished, nil)(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatal("landing phase under a stale guard")
	}
}

// Every legal cut and landing step, and only those, under both orders.
func TestCutAndLandingStepsAreTheOrderedPairsOnly(t *testing.T) {
	g := cutTestGuard()
	cuts := []string{CutRequested, CutAdmitted, CutStopping, CutStopped, CutStaged, CutArchived}
	all := append(append([]string{}, cuts...), CutFlipped, "")
	for _, from := range all {
		for _, to := range all {
			rec := &Record{Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, State: MoveCutting, CutPhase: from, Inputs: &MoveInputs{}}}
			err := MoveCutPhase(g, from, to, nil)(rec)
			want := false
			for i := 0; i+1 < len(cuts); i++ {
				if cuts[i] == from && cuts[i+1] == to {
					want = true
				}
			}
			// archived to flipped is MoveFlip's, not a phase step's.
			if from == CutArchived && to == CutFlipped {
				want = false
			}
			if (err == nil) != want {
				t.Fatalf("cut %q to %q: err %v, want ok=%v", from, to, err, want)
			}
		}
	}
	lands := []string{LandChecking, LandParking, LandBuilding, LandPublished, LandLocal, LandConfigured, LandRestored, LandProbing, LandProbed}
	for i, from := range lands {
		for j, to := range lands {
			rec := &Record{Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, State: MoveLanding, LandingPhase: from}}
			err := MoveLandingPhase(g, from, to, nil)(rec)
			if (err == nil) != (j == i+1) {
				t.Fatalf("landing %q to %q: err %v", from, to, err)
			}
		}
	}
	// A landing step from a state that is not landing is refused.
	rec := &Record{Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, State: MoveCutting, LandingPhase: LandChecking}}
	if err := MoveLandingPhase(g, LandChecking, LandParking, nil)(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatal("landing step in cutting")
	}
}

func TestBackToReadyAndRevert(t *testing.T) {
	g := cutTestGuard()
	now := time.Now()
	rec := &Record{Region: "ie", Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, From: "ie", To: "uk", State: MoveCutting, CutPhase: CutAdmitted, CutAt: &now, CutBudgetS: 120, CutDeadline: &now, Inputs: &MoveInputs{Release: "v1"}}}
	if err := MoveBackToReady(g)(rec); err != nil || rec.Move.State != MoveReady || rec.Move.CutPhase != "" || rec.Move.CutAt != nil || rec.Move.CutBudgetS != 0 || rec.Move.CutDeadline != nil || rec.Move.Inputs != nil {
		t.Fatalf("back to ready: %v %+v", err, rec.Move)
	}
	if err := MoveBackToReady(g)(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatal("back to ready from ready")
	}
	for _, ph := range []string{CutStopping, CutStopped, CutStaged, CutArchived} {
		rec.Move.State, rec.Move.CutPhase = MoveCutting, ph
		if err := MoveBackToReady(g)(rec); !errors.Is(err, ErrMoveConflict) || rec.Move.State != MoveCutting {
			t.Fatalf("back to ready from %s: %v", ph, err)
		}
		if err := MoveRevert(g, RevertStopEvidenceBudget)(rec); err != nil || rec.Move.State != MoveReverting || rec.Move.Reason != "stop evidence budget" {
			t.Fatalf("revert from %s: %v %+v", ph, err, rec.Move)
		}
	}
	// Not from requested or admitted: nothing ran yet, so back-to-ready is the exit there.
	for _, ph := range []string{CutRequested, CutAdmitted, CutFlipped, ""} {
		rec2 := &Record{Region: "ie", Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, State: MoveCutting, CutPhase: ph}}
		if err := MoveRevert(g, "x")(rec2); !errors.Is(err, ErrMoveConflict) || rec2.Move.State != MoveCutting {
			t.Fatalf("revert from %q: %v", ph, err)
		}
	}
	// Only a recorded sentence can be the reason: anything else is refused
	// and nothing is written.
	rec4 := &Record{Region: "ie", Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, State: MoveCutting, CutPhase: CutStopped}}
	if err := MoveRevert(g, "some error text")(rec4); err == nil || errors.Is(err, ErrMoveConflict) || rec4.Move.State != MoveCutting || rec4.Move.Reason != "" {
		t.Fatalf("an unrecorded reason: %v %+v", err, rec4.Move)
	}
	// Every recorded reason is accepted and written as itself (Task 5's
	// reverts: the deadline, the deferred final rounds, the archive).
	for _, reason := range []string{RevertStopEvidenceBudget, RevertCutDeadline, RevertDeferredRounds, RevertArchiveRefused} {
		rec5 := &Record{Region: "ie", Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, State: MoveCutting, CutPhase: CutStaged}}
		if err := MoveRevert(g, reason)(rec5); err != nil || rec5.Move.State != MoveReverting || rec5.Move.Reason != reason {
			t.Fatalf("revert for %q: %v %+v", reason, err, rec5.Move)
		}
	}
	// Revert is a cut's recovery only.
	rec3 := &Record{Region: "uk", Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, State: MoveLanding, CutPhase: CutFlipped}}
	if err := MoveRevert(g, "x")(rec3); !errors.Is(err, ErrMoveConflict) {
		t.Fatal("revert from landing")
	}
}

// G1: the whole loop. Inputs pinned at readiness, drift found at admission,
// back to ready (Inputs nil), repin, cut, admit.
func TestInputsLoopPinDriftBackRepinCutAdmit(t *testing.T) {
	g := cutTestGuard()
	now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	pin := MoveInputs{BundleETags: map[string]string{"app": "e1"}, Release: "v1"}
	rec := &Record{Region: "ie", Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, From: "ie", To: "uk", State: MovePreparing}}
	if err := MoveGuardedPromoteReady(g, now, pin)(rec); err != nil || rec.Move.Inputs == nil {
		t.Fatalf("pin: %v", err)
	}
	// Repin is legal only with Inputs nil.
	if err := MoveGuardedRepin(g, MoveInputs{Release: "v2"})(rec); !errors.Is(err, ErrMoveConflict) || rec.Move.Inputs.Release != "v1" {
		t.Fatalf("repin over a pin: %v", err)
	}
	if err := MoveGuardedCut(g)(rec); err != nil {
		t.Fatal(err)
	}
	// Drift found: back to ready clears the pin.
	if err := MoveBackToReady(g)(rec); err != nil || rec.Move.Inputs != nil {
		t.Fatalf("drift, back to ready: %v %+v", err, rec.Move)
	}
	// A ready move with no pin cannot be cut.
	if err := MoveGuardedCut(g)(rec); !errors.Is(err, ErrMoveConflict) || rec.Move.State != MoveReady {
		t.Fatalf("cut on nil inputs: %v", err)
	}
	// Repin: guarded, legal in ready only.
	if err := MoveGuardedRepin(MoveGuard{ID: g.ID, Incarnation: strings.Repeat("cd", 32)}, MoveInputs{Release: "v2"})(rec); !errors.Is(err, ErrMoveConflict) || rec.Move.Inputs != nil {
		t.Fatalf("repin under a stale guard: %v", err)
	}
	fresh := MoveInputs{BundleETags: map[string]string{"app": "e2"}, Release: "v2"}
	if err := MoveGuardedRepin(g, fresh)(rec); err != nil || rec.Move.Inputs == nil || rec.Move.Inputs.Release != "v2" || rec.Move.State != MoveReady {
		t.Fatalf("repin: %v %+v", err, rec.Move)
	}
	fresh.BundleETags["app"] = "changed"
	if rec.Move.Inputs.BundleETags["app"] != "e2" {
		t.Fatal("the repin aliases the caller's map")
	}
	if err := MoveGuardedRepin(g, MoveInputs{Release: "v3"})(rec); !errors.Is(err, ErrMoveConflict) || rec.Move.Inputs.Release != "v2" {
		t.Fatalf("second repin: %v", err)
	}
	if err := MoveGuardedCut(g)(rec); err != nil {
		t.Fatal(err)
	}
	if err := MoveGuardedRepin(g, MoveInputs{Release: "v3"})(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("repin in cutting: %v", err)
	}
	// Admit pins nothing: it stamps the clock fields and keeps the pin.
	if err := MoveAdmit(g, now, 120, now.Add(time.Minute))(rec); err != nil || rec.Move.CutPhase != CutAdmitted || rec.Move.Inputs.Release != "v2" {
		t.Fatalf("admit: %v %+v", err, rec.Move)
	}
	// Admit on a cut with no pin is refused and writes nothing.
	bare := &Record{Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, State: MoveCutting, CutPhase: CutRequested}}
	if err := MoveAdmit(g, now, 120, now.Add(time.Minute))(bare); !errors.Is(err, ErrMoveConflict) || bare.Move.CutPhase != CutRequested || bare.Move.CutAt != nil || bare.Move.CutBudgetS != 0 {
		t.Fatalf("admit with no pin: %v %+v", err, bare.Move)
	}
}

// G18: the flip refuses any state but cutting/archived, so a record decision
// written first (the C7 conversion's pre-flip guard, a revert, an abort)
// wins over a flip that was already in flight.
func TestFlipRefusesAnyStateButCuttingArchived(t *testing.T) {
	g := cutTestGuard()
	now := time.Now()
	for _, c := range []struct{ state, phase string }{
		{MoveReverting, CutArchived}, {MoveAborting, CutArchived}, {MoveRollingBack, CutArchived}, {MoveStuck, CutArchived},
		{MoveReady, ""}, {MoveCutting, CutStaged}, {MoveCutting, CutRequested}, {MoveCutting, CutFlipped}, {MoveLanding, CutFlipped},
	} {
		rec := &Record{Region: "ie", Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, From: "ie", To: "uk", State: c.state, CutPhase: c.phase}}
		if err := MoveFlip(g, now, now.Add(time.Minute))(rec); !errors.Is(err, ErrMoveConflict) || rec.Region != "ie" || rec.Move.State != c.state || rec.Move.FlippedAt != nil {
			t.Fatalf("flip from %s/%s: %v region %s", c.state, c.phase, err, rec.Region)
		}
	}
	// The sequence that matters: a revert is recorded, then the late flip.
	rec := &Record{Region: "ie", Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, From: "ie", To: "uk", State: MoveCutting, CutPhase: CutArchived}}
	if err := MoveRevert(g, RevertStopEvidenceBudget)(rec); err != nil {
		t.Fatal(err)
	}
	if err := MoveFlip(g, now, now.Add(time.Minute))(rec); !errors.Is(err, ErrMoveConflict) || rec.Region != "ie" || rec.Move.State != MoveReverting {
		t.Fatalf("late flip after a revert: %v %+v", err, rec)
	}
	// And a stale guard cannot flip an archived cut.
	rec = &Record{Region: "ie", Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, From: "ie", To: "uk", State: MoveCutting, CutPhase: CutArchived}}
	if err := MoveFlip(MoveGuard{ID: g.ID, Incarnation: strings.Repeat("cd", 32)}, now, now.Add(time.Minute))(rec); !errors.Is(err, ErrMoveConflict) || rec.Region != "ie" {
		t.Fatalf("flip under a stale guard: %v", err)
	}
}

// The transitions run through SetRecordMove end to end, and the flip's
// region change and state change land in one record write.
func TestFlipIsOneRecordWrite(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec := moveTestRecord(t, s)
	g := cutTestGuard()
	now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	ctx := context.Background()
	seq := []func(*Record) error{
		MoveStartTransition(MoveStart{ID: g.ID, Incarnation: g.Incarnation, From: "ie", To: "uk", Cut: "auto", By: "ops@example.com", Now: now}),
		MoveGuardedPromoteReady(g, now, MoveInputs{Release: "v1"}),
		MoveGuardedCut(g),
		MoveAdmit(g, now, 120, now.Add(115*time.Second)),
		MoveCutPhase(g, CutAdmitted, CutStopping, nil),
		MoveCutPhase(g, CutStopping, CutStopped, nil),
		MoveCutPhase(g, CutStopped, CutStaged, nil),
		MoveCutPhase(g, CutStaged, CutArchived, nil),
	}
	for i, tr := range seq {
		if _, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, tr); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	got, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, MoveFlip(g, now, now.Add(10*time.Minute)))
	if err != nil || got.Region != "uk" || got.Move.State != MoveLanding {
		t.Fatalf("flip: %v %+v", err, got)
	}
	read, _ := GetRecord(ctx, s, rec.Account, rec.App, rec.Host)
	if read.Region != "uk" || read.Move.State != MoveLanding || read.Move.LandingPhase != LandChecking || read.Move.Inputs == nil || read.Move.Inputs.Release != "v1" {
		t.Fatalf("persisted: %+v", read.Move)
	}
}

// A back-to-ready may record why (Task 5 fix round 1, ruling 1): the
// refusal of a holder whose replica layout Phase 1 cannot cut. The reason
// is a recorded sentence; anything else is refused and nothing is written.
// The next admission clears it, so a reason never outlives the refusal.
func TestBackToReadyRecordsARefusal(t *testing.T) {
	g := cutTestGuard()
	now := time.Now()
	rec := &Record{Region: "ie", Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, From: "ie", To: "uk", State: MoveCutting, CutPhase: CutAdmitted, CutAt: &now, CutBudgetS: 120, CutDeadline: &now, Inputs: &MoveInputs{Release: "v1"}}}
	if err := MoveBackToReadyRefused(g, "x")(rec); err == nil || rec.Move.State != MoveCutting || rec.Move.Reason != "" {
		t.Fatalf("an unrecorded reason: %v %+v", err, rec.Move)
	}
	if err := MoveBackToReadyRefused(g, RefusedReplicaLayout)(rec); err != nil || rec.Move.State != MoveReady || rec.Move.CutPhase != "" || rec.Move.Inputs != nil || rec.Move.Reason != RefusedReplicaLayout {
		t.Fatalf("refused: %v %+v", err, rec.Move)
	}
	if err := MoveBackToReadyRefused(g, RefusedReplicaLayout)(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatal("refused from ready")
	}
	rec.Move.Inputs = &MoveInputs{Release: "v1"}
	rec.Move.State, rec.Move.CutPhase = MoveCutting, CutRequested
	if err := MoveAdmit(g, now, 120, now)(rec); err != nil || rec.Move.Reason != "" {
		t.Fatalf("the admission did not clear the reason: %v %+v", err, rec.Move)
	}
}

// The landing marks a rollback it cannot yet start (Plan 2 Task 10): the
// reason is written on the landing record, the state and phase stay as they
// are, and Plan 4's rollback transition is the one call site that replaces
// it. Only a recorded sentence is accepted; a second write of the same
// sentence is a no-op, a different one is refused; and nothing but a landing
// record takes it.
func TestMarkRollbackRecordsASentenceOnALandingRecord(t *testing.T) {
	g := cutTestGuard()
	rec := &Record{Region: "uk", Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, From: "ie", To: "uk", State: MoveLanding, LandingPhase: LandConfigured}}
	if err := MoveMarkRollback(g, "some error text")(rec); err == nil || errors.Is(err, ErrMoveConflict) || rec.Move.Reason != "" {
		t.Fatalf("an unrecorded reason: %v %+v", err, rec.Move)
	}
	for _, reason := range []string{RollbackConfigChanged, RollbackLandingDeadline, RollbackClaimWired, RollbackLandingLayout, RollbackInstallMismatch, RollbackFilesOccupied} {
		rec := &Record{Region: "uk", Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, State: MoveLanding, LandingPhase: LandChecking}}
		if err := MoveMarkRollback(g, reason)(rec); err != nil || rec.Move.State != MoveLanding || rec.Move.LandingPhase != LandChecking || rec.Move.Reason != reason {
			t.Fatalf("%q: %v %+v", reason, err, rec.Move)
		}
		if err := MoveMarkRollback(g, reason)(rec); err != nil || rec.Move.Reason != reason {
			t.Fatalf("%q again: %v %+v", reason, err, rec.Move)
		}
		if err := MoveMarkRollback(g, RollbackLandingDeadline)(rec); reason != RollbackLandingDeadline && (!errors.Is(err, ErrMoveConflict) || rec.Move.Reason != reason) {
			t.Fatalf("%q then another: %v %+v", reason, err, rec.Move)
		}
	}
	for _, state := range []string{MoveCutting, MoveReady, MoveReverting, MoveCommitted} {
		rec := &Record{Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, State: state}}
		if err := MoveMarkRollback(g, RollbackLandingDeadline)(rec); !errors.Is(err, ErrMoveConflict) || rec.Move.Reason != "" {
			t.Fatalf("from %s: %v %+v", state, err, rec.Move)
		}
	}
	if got := LandingOrder(); len(got) != 9 || got[0] != LandChecking || got[8] != LandProbed {
		t.Fatalf("landing order: %v", got)
	}
	got := LandingOrder()
	got[0] = "x"
	if LandingOrder()[0] != LandChecking {
		t.Fatal("LandingOrder hands out the package's slice")
	}
}

func commitTestRecord(g MoveGuard, dl time.Time) *Record {
	return &Record{Region: "uk", Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, From: "ie", To: "uk", State: MoveLanding, LandingPhase: LandProbed, CutDeadline: &dl}}
}

func TestCommitRefusedPastTheDeadline(t *testing.T) {
	g := MoveGuard{ID: "mv_abcdefghijklmnopqrstuvwxyz", Incarnation: strings.Repeat("ab", 32)}
	now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	dl := now.Add(115 * time.Second)
	cut := now.Add(-10 * time.Second)
	rec := &Record{Region: "uk", Move: &MoveState{ID: g.ID, Incarnation: g.Incarnation, From: "ie", To: "uk", State: MoveLanding, LandingPhase: LandProbed, CutDeadline: &dl, CutAt: &cut}}
	if err := MoveCommit(g, dl.Add(time.Second))(rec); !errors.Is(err, ErrCutDeadline) || !errors.Is(err, ErrMoveConflict) || rec.Move.State != MoveLanding {
		t.Fatalf("late commit: %v %s", err, rec.Move.State)
	}
	if err := MoveCommit(g, dl)(rec); err != nil || rec.Move.State != MoveCommitted || rec.Move.CommittedAt == nil {
		t.Fatalf("commit at the deadline: %v", err)
	}
	if err := MoveCommit(g, dl)(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatal("second commit")
	}
	if err := MoveClose(g, now)(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatal("close before open and park")
	}
	if err := MoveOpened(g, now)(rec); err != nil || rec.Move.OpenedAt == nil {
		t.Fatal(err)
	}
	if err := MoveClose(g, now)(rec); !errors.Is(err, ErrMoveConflict) || rec.Move == nil {
		t.Fatalf("close before the source park: %v", err)
	}
	if err := MoveSourceParked(g, now)(rec); err != nil {
		t.Fatal(err)
	}
	if err := MoveClose(g, now)(rec); err != nil || rec.Move != nil || rec.Region != "uk" || rec.LastMove == nil || rec.LastMove.ID != g.ID || rec.LastMove.Outcome != "done" {
		t.Fatalf("close: %v %+v", err, rec)
	}
	if rec.LastMove.OfflineS != 10 || !rec.LastMove.At.Equal(now) {
		t.Fatalf("last move: %+v", rec.LastMove)
	}
}

// Ruling H8: a recorded rollback wins over a commit, and the earlier of the
// cut and landing deadlines bounds it.
func TestCommitRefusesARecordedRollbackAndTheEarlierDeadline(t *testing.T) {
	g := cutTestGuard()
	now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	cutDL, landDL := now.Add(115*time.Second), now.Add(60*time.Second)
	rec := commitTestRecord(g, cutDL)
	rec.Move.LandingDeadline = &landDL
	if err := MoveCommit(g, landDL.Add(time.Second))(rec); !errors.Is(err, ErrCutDeadline) || rec.Move.State != MoveLanding {
		t.Fatalf("past the landing deadline, inside the cut's: %v", err)
	}
	if err := MoveCommit(g, landDL)(rec); err != nil || rec.Move.State != MoveCommitted {
		t.Fatalf("at the earlier deadline: %v", err)
	}
	// The landing deadline alone does not stand in for the cut's.
	rec = commitTestRecord(g, landDL)
	rec.Move.LandingDeadline = &cutDL
	if err := MoveCommit(g, landDL.Add(time.Second))(rec); !errors.Is(err, ErrCutDeadline) {
		t.Fatalf("past the cut deadline, inside the landing's: %v", err)
	}
	// A recorded rollback reason refuses the commit; nothing is written.
	rec = commitTestRecord(g, cutDL)
	if err := MoveMarkRollback(g, RollbackLandingDeadline)(rec); err != nil {
		t.Fatal(err)
	}
	if err := MoveCommit(g, now)(rec); !errors.Is(err, ErrMoveConflict) || errors.Is(err, ErrCutDeadline) || rec.Move.State != MoveLanding || rec.Move.CommittedAt != nil {
		t.Fatalf("commit over a rollback marker: %v %+v", err, rec.Move)
	}
	// No cut deadline recorded: the commit cannot be shown to be in time.
	rec = commitTestRecord(g, cutDL)
	rec.Move.CutDeadline = nil
	if err := MoveCommit(g, now)(rec); !errors.Is(err, ErrCutDeadline) {
		t.Fatalf("no cut deadline: %v", err)
	}
	// Not probed yet, a replacement move, and a record with no move.
	for _, phase := range []string{LandChecking, LandRestored, LandProbing} {
		rec = commitTestRecord(g, cutDL)
		rec.Move.LandingPhase = phase
		if err := MoveCommit(g, now)(rec); !errors.Is(err, ErrMoveConflict) || rec.Move.State != MoveLanding {
			t.Fatalf("commit from %s: %v", phase, err)
		}
	}
	other := MoveGuard{ID: g.ID, Incarnation: strings.Repeat("cd", 32)}
	if err := MoveCommit(other, now)(commitTestRecord(g, cutDL)); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("another incarnation: %v", err)
	}
	if err := MoveCommit(g, now)(&Record{}); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("no move: %v", err)
	}
}

func TestOpenedParkedAndCloseAreCommittedOnly(t *testing.T) {
	g := cutTestGuard()
	now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	later := now.Add(time.Minute)
	for _, state := range []string{MoveLanding, MoveCutting, MoveReverting, MoveRollingBack} {
		for name, step := range map[string]func(*Record) error{"opened": MoveOpened(g, now), "parked": MoveSourceParked(g, now), "close": MoveClose(g, now)} {
			rec := commitTestRecord(g, now)
			rec.Move.State = state
			if err := step(rec); !errors.Is(err, ErrMoveConflict) || rec.Move == nil || rec.Move.OpenedAt != nil || rec.Move.SourceParkedAt != nil {
				t.Fatalf("%s from %s: %v", name, state, err)
			}
		}
	}
	// A replay keeps the first stamp.
	rec := commitTestRecord(g, now)
	rec.Move.State = MoveCommitted
	if err := MoveOpened(g, now)(rec); err != nil {
		t.Fatal(err)
	}
	if err := MoveOpened(g, later)(rec); err != nil || !rec.Move.OpenedAt.Equal(now) {
		t.Fatalf("opened replay: %v %v", err, rec.Move.OpenedAt)
	}
	if err := MoveSourceParked(g, now)(rec); err != nil {
		t.Fatal(err)
	}
	if err := MoveSourceParked(g, later)(rec); err != nil || !rec.Move.SourceParkedAt.Equal(now) {
		t.Fatalf("parked replay: %v %v", err, rec.Move.SourceParkedAt)
	}
	// Close with no cut_at recorded (a record from before it was stamped):
	// the outcome is written and the offline time is left at zero.
	if err := MoveClose(g, later)(rec); err != nil || rec.Move != nil || rec.LastMove == nil || rec.LastMove.OfflineS != 0 {
		t.Fatalf("close without cut_at: %v %+v", err, rec.LastMove)
	}
	// Close refuses a record whose region is not the target's.
	rec = commitTestRecord(g, now)
	rec.Move.State, rec.Move.OpenedAt, rec.Move.SourceParkedAt = MoveCommitted, &now, &now
	rec.Region = "ie"
	if err := MoveClose(g, later)(rec); !errors.Is(err, ErrMoveConflict) || rec.Move == nil || rec.LastMove != nil {
		t.Fatalf("close with the region still the source's: %v", err)
	}
}

func TestProbeAttemptRecordsTheCountOnAProbingLanding(t *testing.T) {
	g := cutTestGuard()
	now := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	rec := commitTestRecord(g, now)
	rec.Move.LandingPhase = LandProbing
	for _, n := range []int{1, 1, 2, 3} {
		if err := MoveProbeAttempt(g, n)(rec); err != nil || rec.Move.Landing == nil || rec.Move.Landing.Attempts != n {
			t.Fatalf("attempt %d: %v %+v", n, err, rec.Move.Landing)
		}
	}
	rec.Move.Landing.InstalledDBSHA256 = "keep"
	if err := MoveProbeAttempt(g, 4)(rec); err != nil || rec.Move.Landing.InstalledDBSHA256 != "keep" {
		t.Fatalf("the install digest was lost: %v %+v", err, rec.Move.Landing)
	}
	for _, n := range []int{3, 0, -1} {
		if err := MoveProbeAttempt(g, n)(rec); !errors.Is(err, ErrMoveConflict) || rec.Move.Landing.Attempts != 4 {
			t.Fatalf("attempt %d after 4: %v %+v", n, err, rec.Move.Landing)
		}
	}
	for _, phase := range []string{LandChecking, LandRestored, LandProbed} {
		rec := commitTestRecord(g, now)
		rec.Move.LandingPhase = phase
		if err := MoveProbeAttempt(g, 1)(rec); !errors.Is(err, ErrMoveConflict) || rec.Move.Landing != nil {
			t.Fatalf("from %s: %v", phase, err)
		}
	}
	rec = commitTestRecord(g, now)
	rec.Move.LandingPhase = LandProbing
	if err := MoveMarkRollback(g, RollbackProbeAttempts)(rec); err != nil || rec.Move.Reason != RollbackProbeAttempts {
		t.Fatalf("out of attempts: %v %q", err, rec.Move.Reason)
	}
	if err := MoveProbeAttempt(g, 1)(rec); !errors.Is(err, ErrMoveConflict) || rec.Move.Landing != nil {
		t.Fatalf("an attempt over a rollback marker: %v", err)
	}
	rec = commitTestRecord(g, now)
	if err := MoveMarkRollback(g, RollbackCommitDeadline)(rec); err != nil || rec.Move.Reason != RollbackCommitDeadline {
		t.Fatalf("commit past the deadline: %v %q", err, rec.Move.Reason)
	}
	rec = commitTestRecord(g, now)
	rec.Move.State = MoveCommitted
	if err := MoveProbeAttempt(g, 1)(rec); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("committed: %v", err)
	}
}
