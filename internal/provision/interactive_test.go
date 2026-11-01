package provision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

const (
	ttyA = "tty_aaaaaaaaaaaaaaaaaaaaaaaaaa"
	ttyB = "tty_bbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func interactiveTestRecord(t *testing.T, s release.Store) Record {
	t.Helper()
	rec := Record{Schema: 1, Host: "a.shop.example.com", Slug: "a", App: "shop", Account: "bah", Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC()}
	if err := CreateRecord(context.Background(), s, rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func setInteractive(t *testing.T, s release.Store, rec Record, mut func(*Record) error) (*Record, error) {
	t.Helper()
	return SetRecordInteractive(context.Background(), s, rec.Account, rec.App, rec.Host, mut)
}

func admission(id string) InteractiveAdmission {
	return InteractiveAdmission{ID: id, By: "alice@example.com", Console: "boot-1", PickupBy: time.Date(2026, 10, 30, 13, 0, 0, 0, time.FixedZone("CET", 3600))}
}

// recordField is the record's raw JSON for key, "" when absent.
func recordField(t *testing.T, s release.Store, rec Record, key string) string {
	t.Helper()
	raw, _, err := s.Get(context.Background(), RecordKey(rec.Account, rec.App, rec.Host))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return string(m[key])
}

func TestInteractiveAdmitAndClear(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec := interactiveTestRecord(t, s)
	got, err := setInteractive(t, s, rec, InteractiveAdmit(admission(ttyA)))
	if err != nil || got.Interactive == nil || got.Interactive.ID != ttyA || got.Interactive.Console != "boot-1" {
		t.Fatalf("admit: %+v, %v", got, err)
	}
	want := `{"id":"` + ttyA + `","by":"alice@example.com","console":"boot-1","pickup_by":"2026-10-30T12:00:00Z"}`
	if f := recordField(t, s, rec, "interactive"); f != want {
		t.Fatalf("interactive = %s, want %s", f, want)
	}
	if _, err := setInteractive(t, s, rec, InteractiveClear(ttyB)); !errors.Is(err, ErrInteractiveConflict) {
		t.Fatalf("clearing another session's marker: %v, want ErrInteractiveConflict", err)
	}
	if f := recordField(t, s, rec, "interactive"); f != want {
		t.Fatalf("a refused clear changed the marker: %s", f)
	}
	if _, err := setInteractive(t, s, rec, InteractiveClear(ttyA)); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if f := recordField(t, s, rec, "interactive"); f != "" {
		t.Fatalf("interactive after clear = %s, want absent", f)
	}
	if _, err := setInteractive(t, s, rec, InteractiveClear(ttyA)); !errors.Is(err, ErrInteractiveConflict) {
		t.Fatalf("clearing an absent marker: %v, want ErrInteractiveConflict", err)
	}
	for name, p := range map[string]InteractiveAdmission{
		"no id":        {By: "alice@example.com", Console: "boot-1", PickupBy: time.Now()},
		"no console":   {ID: ttyA, By: "alice@example.com", PickupBy: time.Now()},
		"no pickup by": {ID: ttyA, By: "alice@example.com", Console: "boot-1"},
	} {
		if _, err := setInteractive(t, s, rec, InteractiveAdmit(p)); !errors.Is(err, ErrInteractiveConflict) {
			t.Errorf("%s: %v, want ErrInteractiveConflict", name, err)
		}
	}
	if f := recordField(t, s, rec, "interactive"); f != "" {
		t.Fatalf("a malformed admission wrote %s", f)
	}
}

func TestInteractiveAdmitRefusesALiveMarkerAndReplacesADeadOne(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec := interactiveTestRecord(t, s)
	if _, err := setInteractive(t, s, rec, InteractiveAdmit(admission(ttyA))); err != nil {
		t.Fatal(err)
	}
	var asked []string
	live := func(v bool) func(InteractiveState) bool {
		return func(st InteractiveState) bool { asked = append(asked, st.ID); return v }
	}
	for name, l := range map[string]func(InteractiveState) bool{"nil Live": nil, "Live true": live(true)} {
		p := admission(ttyB)
		p.Live = l
		_, err := setInteractive(t, s, rec, InteractiveAdmit(p))
		var open *InteractiveOpenError
		if !errors.Is(err, ErrInteractiveOpen) || !errors.As(err, &open) || open.State.ID != ttyA || open.State.By != "alice@example.com" {
			t.Fatalf("%s: %v, want *InteractiveOpenError naming %s and its caller", name, err, ttyA)
		}
	}
	if len(asked) != 1 || asked[0] != ttyA {
		t.Fatalf("Live was asked about %q", asked)
	}
	if got, _, err := GetRecordETag(context.Background(), s, rec.Account, rec.App, rec.Host); err != nil || got.Interactive.ID != ttyA {
		t.Fatalf("a refused admission changed the marker: %+v, %v", got.Interactive, err)
	}
	p := admission(ttyB)
	p.By, p.Console = "bob@example.com", "boot-2"
	p.Live = live(false)
	got, err := setInteractive(t, s, rec, InteractiveAdmit(p))
	if err != nil || got.Interactive.ID != ttyB || got.Interactive.By != "bob@example.com" || got.Interactive.Console != "boot-2" {
		t.Fatalf("replacing a dead marker: %+v, %v", got, err)
	}
	if f := recordField(t, s, rec, "interactive"); !strings.Contains(f, `"id":"`+ttyB+`"`) {
		t.Fatalf("stored marker %s, want %s", f, ttyB)
	}
}

func TestInteractiveAdmitRefusesMovesAndImports(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec := interactiveTestRecord(t, s)
	if _, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, MoveRequest("uk", time.Now())); err != nil {
		t.Fatal(err)
	}
	if _, err := setInteractive(t, s, rec, InteractiveAdmit(admission(ttyA))); !errors.Is(err, ErrRunMoving) {
		t.Fatalf("admit while moving: %v, want ErrRunMoving", err)
	}
	// A malformed admission is refused as malformed first, whatever the record says.
	if _, err := setInteractive(t, s, rec, InteractiveAdmit(InteractiveAdmission{ID: ttyA})); !errors.Is(err, ErrInteractiveConflict) {
		t.Fatalf("malformed admission while moving: %v, want ErrInteractiveConflict", err)
	}

	// An import walks its path by the seed transitions; admission is tried
	// at each state on the way, and the committed state is the control.
	s2 := release.NewDirStore(t.TempDir())
	seedID, err := seeds.NewID()
	if err != nil {
		t.Fatal(err)
	}
	imp := Record{Schema: 1, Host: "a.shop.example.com", Slug: "a", App: "shop", Account: "bah", Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC(),
		Seed: &SeedSource{ID: seedID, Kind: seeds.KindImport, State: seeds.StateAwaitingUpload}}
	if err := CreateRecord(context.Background(), s2, imp); err != nil {
		t.Fatal(err)
	}
	if _, err := setInteractive(t, s2, imp, InteractiveAdmit(admission(ttyA))); !errors.Is(err, ErrRunImport) {
		t.Errorf("import awaiting upload: %v, want ErrRunImport", err)
	}
	for _, step := range []struct {
		mut     func(*Record) error
		state   string
		refused bool
	}{
		{SeedUploaded(seedID), seeds.StateUploaded, true},
		{SeedStopped(seedID), seeds.StateReady, true},
		{SeedSwapped(seedID), seeds.StateSwapped, true},
		{SeedPlace(seedID), seeds.StatePlaced, true},
		{SeedCommit(seedID), seeds.StateCommitted, false},
	} {
		if _, err := SetRecordSeed(context.Background(), s2, imp.Account, imp.App, imp.Host, step.mut); err != nil {
			t.Fatalf("to %s: %v", step.state, err)
		}
		_, err := setInteractive(t, s2, imp, InteractiveAdmit(admission(ttyA)))
		if step.refused != errors.Is(err, ErrRunImport) || (!step.refused && err != nil) {
			t.Errorf("import %s: err %v, refused want %v", step.state, err, step.refused)
		}
	}
}

// Sessions do not refuse runs or moves: an open run does not refuse a
// session, and a marker does not refuse a move.
func TestInteractiveDoesNotBlockAnOpenRunOrAMove(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec := interactiveTestRecord(t, s)
	if _, err := SetRecordRun(context.Background(), s, rec.Account, rec.App, rec.Host, RunAdmit(RunAdmission{ID: "run_a", Deadline: time.Now().Add(time.Minute)})); err != nil {
		t.Fatal(err)
	}
	if _, err := setInteractive(t, s, rec, InteractiveAdmit(admission(ttyA))); err != nil {
		t.Fatalf("admit beside a queued run: %v", err)
	}
	if _, err := SetRecordRun(context.Background(), s, rec.Account, rec.App, rec.Host, RunExpire("run_a")); err != nil {
		t.Fatal(err)
	}
	got, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, MoveRequest("uk", time.Now()))
	if err != nil || got.Move == nil {
		t.Fatalf("a move with a marker present: %+v, %v", got, err)
	}
	if got.Interactive == nil || got.Interactive.ID != ttyA {
		t.Fatalf("the move dropped the marker: %+v", got.Interactive)
	}
}

// Ordinary record writers carry the marker through unchanged, as they carry
// the run (TestOrdinaryWritersCarryActiveRun).
func TestOrdinaryWritersCarryInteractive(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec := interactiveTestRecord(t, s)
	if _, err := setInteractive(t, s, rec, InteractiveAdmit(admission(ttyA))); err != nil {
		t.Fatal(err)
	}
	want := recordField(t, s, rec, "interactive")
	if !strings.Contains(want, `"id":"`+ttyA+`"`) {
		t.Fatalf("interactive = %s", want)
	}
	if err := SetRecordRegion(context.Background(), s, rec.Account, rec.App, rec.Host, "uk"); err != nil {
		t.Fatal(err)
	}
	if got := recordField(t, s, rec, "interactive"); got != want {
		t.Fatalf("SetRecordRegion: interactive %s, want %s", got, want)
	}
	cur, etag, err := GetRecordETag(context.Background(), s, rec.Account, rec.App, rec.Host)
	if err != nil {
		t.Fatal(err)
	}
	cur.Channel = "beta"
	if err := UpdateRecord(context.Background(), s, *cur, etag); err != nil {
		t.Fatal(err)
	}
	if got := recordField(t, s, rec, "interactive"); got != want {
		t.Fatalf("UpdateRecord: interactive %s, want %s", got, want)
	}
	if got := recordField(t, s, rec, "channel"); got != `"beta"` {
		t.Fatalf("control: UpdateRecord did not write: channel %s", got)
	}
}

// SetRecordInteractive reads and writes through the lifetime judge when the
// context carries one: a record its host incarnation slot no longer vouches
// for is refused as TestUpdateRecordRefusesAStaleRecordUnderAJudge refuses
// it, and its bytes are unchanged. A vouched record and an unjudged context
// are the controls.
func TestSetRecordInteractiveIsJudged(t *testing.T) {
	for _, mode := range []string{"stale", "vouched", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			base := release.NewDirStore(t.TempDir())
			rec := Record{Schema: 1, Account: "bah", App: "shop", Host: judgeHost, Channel: "edge", Environment: "production", Incarnation: 1}
			raw, tag := judgePut(t, base, RecordKey("bah", "shop", judgeHost), rec)
			slot := HostIncarnation{Account: "bah", App: "shop", Incarnation: 1, State: SlotLive}
			if mode != "vouched" {
				slot.Incarnation = 2
			}
			judgePut(t, base, HostIncarnationKey(judgeHost), slot)
			s := &judgeStore{Store: base}
			ctx := context.Background()
			if mode != "legacy" {
				ctx = WithLifetimes(ctx, NewLifetimeJudge())
			}
			got, err := SetRecordInteractive(ctx, s, "bah", "shop", judgeHost, InteractiveAdmit(admission(ttyA)))
			after, afterTag, _ := base.Get(context.Background(), RecordKey("bah", "shop", judgeHost))
			if mode == "stale" {
				if !errors.Is(err, os.ErrNotExist) || s.puts != 0 || !bytes.Equal(after, raw) || afterTag != tag {
					t.Fatalf("stale record mutated: %v puts %d", err, s.puts)
				}
				return
			}
			if err != nil || s.puts != 1 || got.Interactive == nil || got.Interactive.ID != ttyA || bytes.Equal(after, raw) {
				t.Fatalf("%s: %+v, %v, puts %d", mode, got, err, s.puts)
			}
		})
	}
}

// Reconcile's pass hands each in-scope record that carries a marker to
// InteractiveSeen once, and no other record.
func TestReconcileCallsInteractiveSeen(t *testing.T) {
	s, sqid := setup(t)
	shopRecord := func(host, slug string) Record {
		rec := acmeRecord(sqid)
		rec.Host, rec.Slug, rec.App, rec.Pool = host, slug, "shop", "shared"
		return rec
	}
	marker := &InteractiveState{ID: ttyA, Console: "boot-1", PickupBy: time.Now().Add(time.Minute).UTC()}
	withMarker := shopRecord("acme.example.com", "acme")
	withMarker.Interactive = marker
	plain := shopRecord("plain.example.com", "plain")
	withRun := shopRecord("run.example.com", "run")
	withRun.ActiveRun = &RunState{ID: "run_abcdefghijklmnopqrstuvwxyz", State: RunQueued, Deadline: time.Now().Add(time.Minute)}
	away := shopRecord("away.example.com", "away")
	away.Region = "uk"
	away.Interactive = marker
	for _, rec := range []Record{withMarker, plain, withRun, away} {
		if err := CreateRecord(ctx, s, rec); err != nil {
			t.Fatal(err)
		}
	}
	var seen, runs []string
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"shared"}, DataDir: "/data",
		InteractiveSeen: func(rec Record) { seen = append(seen, rec.Host+":"+rec.Interactive.ID) },
		RunSeen:         func(rec Record) { runs = append(runs, rec.Host) },
	}
	if err := Reconcile(ctx, s, regWith(t), cfg); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "acme.example.com:"+ttyA {
		t.Fatalf("InteractiveSeen saw %q", seen)
	}
	if len(runs) != 1 || runs[0] != "run.example.com" {
		t.Fatalf("control: RunSeen saw %q", runs)
	}
}
