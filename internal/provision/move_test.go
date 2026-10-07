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
