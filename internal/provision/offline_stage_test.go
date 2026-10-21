package provision

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The pre-copy (offline-staging): OfflineStage creates the move with the
// instance still serving, OfflineStartStaged takes it to stopping, and abort
// from staging ends a move that was never offline.

func TestOfflineStageThenStartThenTheWholeMove(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
	s := release.NewDirStore(t.TempDir())
	rec := offlineRecord(t, s)

	got, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineStage(offID, "", "uk", "ops@example.com", stageAt, now))
	if err != nil {
		t.Fatal(err)
	}
	m := got.Move
	if !m.Offline() || m.State != OfflineStaging || m.ID != offID || m.To != "uk" || got.Region != "" ||
		m.StagedAt == nil || !m.StagedAt.Equal(now) || !m.RequestedAt.Equal(now) || m.Stager != "box-a" || m.StageBucket != "data-uk" || m.StageRegion != "eu-west-2" {
		t.Fatalf("staged record: %+v region %q", m, got.Region)
	}
	// Staging is a move in flight: no second move starts beside it.
	if _, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineStart(otherOff, "", "uk", "ops@example.com", now)); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("a start beside a staged move: %v", err)
	}
	if _, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineStage(otherOff, "", "us", "ops@example.com", stageAt, now)); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("a stage beside a staged move: %v", err)
	}

	start := now.Add(10 * time.Minute)
	got, err = SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineStartStaged(offID, "other@example.com", start))
	if err != nil {
		t.Fatal(err)
	}
	if got.Move.State != OfflineStopping || got.Move.RequestedBy != "other@example.com" || !got.Move.RequestedAt.Equal(start) || !got.Move.StagedAt.Equal(now) || got.Move.Stager != "box-a" {
		t.Fatalf("started: %+v", got.Move)
	}
	// The rest of the move is the ordinary path; offline time counts from
	// the start, not the stage: start at +10m, open at +30m.
	got = offlineWalk(t, s, rec, offlineSteps(now)[1:])
	if got.Move != nil || got.LastMove.Outcome != OfflineOutcomeDone || got.LastMove.OfflineS != 1200 {
		t.Fatalf("finished: %+v", got.LastMove)
	}
}

func TestOfflineStartStagedRefusals(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)

	// From every state but staging, and with another id.
	steps := offlineSteps(now)
	for walked := 1; walked <= 7; walked++ {
		s := release.NewDirStore(t.TempDir())
		rec := offlineRecord(t, s)
		offlineWalk(t, s, rec, steps[:walked])
		before := offlineGet(t, s, rec)
		if _, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineStartStaged(offID, "ops@example.com", now)); !errors.Is(err, ErrMoveConflict) {
			t.Fatalf("start-staged from %s: %v", before.Move.State, err)
		}
		if after := offlineGet(t, s, rec); !reflect.DeepEqual(after, before) {
			t.Fatalf("a refused start-staged from %s changed the record", before.Move.State)
		}
	}
	s := release.NewDirStore(t.TempDir())
	rec := offlineRecord(t, s)
	if _, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineStage(offID, "", "uk", "ops@example.com", stageAt, now)); err != nil {
		t.Fatal(err)
	}
	if _, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineStartStaged(otherOff, "ops@example.com", now)); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("start-staged with another id: %v", err)
	}
	// A region written under the staged move.
	if _, err := updateRecord(ctx, s, rec.Account, rec.App, rec.Host, func(r *Record) error { r.Region = "us"; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineStartStaged(offID, "ops@example.com", now)); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("start-staged over a moved region: %v", err)
	}

	// No other step leaves staging: seal through finish all refuse.
	s = release.NewDirStore(t.TempDir())
	rec = offlineRecord(t, s)
	if _, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineStage(offID, "", "uk", "ops@example.com", stageAt, now)); err != nil {
		t.Fatal(err)
	}
	before := offlineGet(t, s, rec)
	for _, st := range steps[1:] {
		if _, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, st.mut()); !errors.Is(err, ErrMoveConflict) {
			t.Errorf("%s from staging: %v", st.name, err)
		}
	}
	if after := offlineGet(t, s, rec); !reflect.DeepEqual(after, before) {
		t.Fatal("a refused step changed the staged record")
	}
}

// A start in the same instant as the stage still lands after it, so the
// finish can tell the two apart.
func TestOfflineStartStagedIsAlwaysAfterTheStage(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
	s := release.NewDirStore(t.TempDir())
	rec := offlineRecord(t, s)
	if _, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineStage(offID, "", "uk", "ops@example.com", stageAt, now)); err != nil {
		t.Fatal(err)
	}
	got, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineStartStaged(offID, "ops@example.com", now.Add(-time.Second)))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Move.RequestedAt.After(*got.Move.StagedAt) || !got.Move.StartedOffline() {
		t.Fatalf("start %v is not after the stage %v", got.Move.RequestedAt, got.Move.StagedAt)
	}
}

// Abort from staging: reverting with the region untouched, then a finish
// that records the move aborted and never offline. Aborted after its start,
// a staged move counts its offline time from the start.
func TestOfflineAbortFromStaging(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
	s := release.NewDirStore(t.TempDir())
	rec := offlineRecord(t, s)
	if _, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineStage(offID, "", "uk", "ops@example.com", stageAt, now)); err != nil {
		t.Fatal(err)
	}
	got, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineAbort(offID))
	if err != nil || got.Move.State != OfflineReverting || got.Region != "" {
		t.Fatalf("abort from staging: %v %+v", err, got)
	}
	done, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineFinish(offID, now.Add(time.Hour)))
	if err != nil || done.Move != nil || done.LastMove.Outcome != OfflineOutcomeAborted || done.LastMove.OfflineS != 0 {
		t.Fatalf("finish after abort from staging: %v %+v", err, done.LastMove)
	}

	s = release.NewDirStore(t.TempDir())
	rec = offlineRecord(t, s)
	for _, mut := range []func(*Record) error{
		OfflineStage(offID, "", "uk", "ops@example.com", stageAt, now),
		OfflineStartStaged(offID, "ops@example.com", now.Add(20*time.Minute)),
		OfflineAbort(offID),
	} {
		if _, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, mut); err != nil {
			t.Fatal(err)
		}
	}
	done, err = SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineFinish(offID, now.Add(30*time.Minute)))
	if err != nil || done.LastMove.Outcome != OfflineOutcomeAborted || done.LastMove.OfflineS != 600 {
		t.Fatalf("finish after a started staged move: %v %+v", err, done.LastMove)
	}
}

// staged_at is additive like the other offline fields: a staged journal
// round-trips, and every earlier shape still does (TestOfflineFieldsAreAdditiveOnTheWire).
func TestOfflineStagedAtIsAdditiveOnTheWire(t *testing.T) {
	const staged = `{"schema":1,"host":"a.go.example.com","slug":"s","app":"app","account":"bab","region":"ie","channel":"stable","created_at":"2026-09-01T08:00:00Z","move":{"id":"mv_abcdefghijklmnopqrstuvwxyz","from":"ie","to":"uk","state":"offline-staging","requested_by":"ops@example.com","requested_at":"2026-10-21T09:00:00Z","updated_at":"2026-10-21T09:00:00Z","kind":"offline","staged_at":"2026-10-21T09:00:00Z","stager":"box-a","stage_bucket":"data-uk","stage_region":"eu-west-2"}}`
	rec, err := DecodeRecord([]byte(staged))
	if err != nil {
		t.Fatal(err)
	}
	if rec.Move.State != OfflineStaging || rec.Move.StagedAt == nil || rec.Move.StartedOffline() || rec.Move.Stager != "box-a" {
		t.Fatalf("staged journal: %+v", rec.Move)
	}
	if out, _ := json.Marshal(rec); string(out) != staged {
		t.Errorf("staged journal did not round-trip:\n got %s\nwant %s", out, staged)
	}
}

// A second stage is OfflineRestage: staged_at moves forward, never back,
// requested_at stays, and the move still reads as never started. Nothing
// but staging admits it.
func TestOfflineRestage(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
	s := release.NewDirStore(t.TempDir())
	rec := offlineRecord(t, s)
	if _, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineRestage(offID, now)); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("restage at rest: %v", err)
	}
	if _, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineStage(offID, "", "uk", "ops@example.com", stageAt, now)); err != nil {
		t.Fatal(err)
	}
	got, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineRestage(offID, now.Add(5*time.Minute)))
	if err != nil || !got.Move.StagedAt.Equal(now.Add(5*time.Minute)) || !got.Move.RequestedAt.Equal(now) || got.Move.StartedOffline() || got.Move.State != OfflineStaging || got.Move.Stager != "box-a" {
		t.Fatalf("restage: %v %+v", err, got.Move)
	}
	// A clock behind the last request still moves it forward.
	got, err = SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineRestage(offID, now))
	if err != nil || !got.Move.StagedAt.After(now.Add(5*time.Minute)) {
		t.Fatalf("restage with an earlier clock: %v %+v", err, got.Move)
	}
	if _, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineRestage(otherOff, now)); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("restage with another id: %v", err)
	}
	// The start after a restage is still after the last request.
	got, err = SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineStartStaged(offID, "ops@example.com", now.Add(time.Minute)))
	if err != nil || !got.Move.StartedOffline() || got.Move.State != OfflineStopping {
		t.Fatalf("start after restage: %v %+v", err, got.Move)
	}
	if _, err := SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, OfflineRestage(offID, now)); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("restage after the start: %v", err)
	}
}

// stageAt is the stager and staging destination the tests' stage door names.
var stageAt = StageTarget{Stager: "box-a", Bucket: "data-uk", Region: "eu-west-2"}

// The stager is pinned at the stage: a stage that names none is malformed,
// and so is one with no staging bucket.
func TestOfflineStageNamesItsStager(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec := offlineRecord(t, s)
	before := offlineGet(t, s, rec)
	if _, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, OfflineStage(offID, "", "uk", "ops@example.com", StageTarget{Bucket: "data-uk"}, time.Now())); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("a stage with no stager: %v", err)
	}
	if _, err := SetRecordMove(context.Background(), s, rec.Account, rec.App, rec.Host, OfflineStage(offID, "", "uk", "ops@example.com", StageTarget{Stager: "box-a"}, time.Now())); !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("a stage with no staging bucket: %v", err)
	}
	if after := offlineGet(t, s, rec); !reflect.DeepEqual(after, before) {
		t.Fatal("a refused stage changed the record")
	}
}
