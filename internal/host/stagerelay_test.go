package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func noRefusal(string) (*release.Refusal, error) { return nil, nil }

func TestTheRelayAsksAgainUntilTheHeadIsInstalled(t *testing.T) {
	rows := map[string]*registry.Route{"a": {Host: "a", Version: "v1"}, "b": {Host: "b", Version: "v1"}}
	touches := 0
	r := &stageRelay{pending: map[string]pendingHead{},
		get:     func(h string) (*registry.Route, error) { return rows[h], nil },
		refused: noRefusal,
		touch:   func() { touches++ }}
	if r.tick() || touches != 0 {
		t.Fatal("touched with nothing outstanding")
	}
	r.note("a", "v2")
	r.note("b", "v2")
	if !r.tick() || touches != 1 {
		t.Fatal("one touch per tick while heads are outstanding")
	}
	rows["a"].Version = "v2"
	delete(rows, "b")
	if r.tick() || touches != 1 {
		t.Fatal("kept asking after root installed a's head and b's route went")
	}
	r.note("a", "v3")
	r.get = func(string) (*registry.Route, error) { return nil, errors.New("database is locked") }
	if !r.tick() {
		t.Fatal("an unreadable row is not proof the head is installed")
	}
}

// Root's refusal record is an outcome too: once root has refused a
// (host, version), asking again only reruns the refusal.
func TestTheRelayStopsAtRootsRefusal(t *testing.T) {
	rows := map[string]*registry.Route{"a": {Host: "a", Version: "v1"}, "b": {Host: "b", Version: "v1"}}
	refusals := map[string]*release.Refusal{"a": {Host: "a", Version: "v2", Kind: release.RefusalWrongProgram}}
	touches := 0
	r := &stageRelay{pending: map[string]pendingHead{},
		get:     func(h string) (*registry.Route, error) { return rows[h], nil },
		refused: func(h string) (*release.Refusal, error) { return refusals[h], nil },
		touch:   func() { touches++ }}
	r.note("a", "v2")
	if r.tick() || touches != 0 {
		t.Fatal("touched for a head root has refused")
	}
	r.note("b", "v3")
	refusals["b"] = &release.Refusal{Host: "b", Version: "v2"} // an older refusal names another version
	if !r.tick() || touches != 1 {
		t.Fatal("a refusal of another version is no outcome for this head")
	}
	r.refused = func(string) (*release.Refusal, error) { return nil, errors.New("permission denied") }
	if !r.tick() {
		t.Fatal("an unreadable refusal record is not an outcome")
	}
}

// A newer head replaces the older one for the same host, so the relay asks
// for the newest only and stops when that one is installed.
func TestTheRelayFollowsTheNewestHead(t *testing.T) {
	rows := map[string]*registry.Route{"a": {Host: "a", Version: "v1"}}
	touches := 0
	r := &stageRelay{pending: map[string]pendingHead{},
		get:     func(h string) (*registry.Route, error) { return rows[h], nil },
		refused: noRefusal,
		touch:   func() { touches++ }}
	r.note("a", "v2")
	r.note("a", "v3")
	if !r.tick() || touches != 1 {
		t.Fatal("the newest head is outstanding")
	}
	rows["a"].Version = "v3"
	if r.tick() || touches != 1 {
		t.Fatal("kept asking after the newest head was installed")
	}
}

// A head the channel has moved past is dropped. Root installed v3 straight
// from the channel, so v2 will never match the row, and no blocked pass
// notes it again; asking for it every 15 s would start a root pass each time
// until the route went.
func TestTheRelayDropsAHeadTheHostMovedPast(t *testing.T) {
	rows := map[string]*registry.Route{"a": {Host: "a", Version: "v1"}}
	touches := 0
	r := &stageRelay{pending: map[string]pendingHead{},
		get:     func(h string) (*registry.Route, error) { return rows[h], nil },
		refused: noRefusal,
		touch:   func() { touches++ }}
	r.note("a", "v2")
	if !r.tick() || touches != 1 {
		t.Fatal("v2 is outstanding while the row is still at v1")
	}
	rows["a"].Version = "v3"
	if r.tick() || touches != 1 {
		t.Fatal("kept touching for v2 after root installed v3")
	}
	if len(r.pending) != 0 {
		t.Fatalf("the overtaken head stayed pending: %v", r.pending)
	}
}

// The baseline is the Version at note time. Noting the same head again
// refreshes it when it changed, so a head noted after root moved the host is
// judged against the new Version and stays pending.
func TestTheRelayRenoteRefreshesTheBaseline(t *testing.T) {
	rows := map[string]*registry.Route{"a": {Host: "a", Version: "v1"}}
	touches := 0
	r := &stageRelay{pending: map[string]pendingHead{},
		get:     func(h string) (*registry.Route, error) { return rows[h], nil },
		refused: noRefusal,
		touch:   func() { touches++ }}
	r.note("a", "v4")
	rows["a"].Version = "v3" // root installed something else; a blocked pass notes v4 again
	r.note("a", "v4")
	if !r.tick() || touches != 1 {
		t.Fatal("a re-noted head must be judged against the Version at the re-note")
	}
	r.get = func(string) (*registry.Route, error) { return nil, errors.New("database is locked") }
	r.note("a", "v4") // an unreadable row must not clobber the baseline
	r.get = func(h string) (*registry.Route, error) { return rows[h], nil }
	if !r.tick() {
		t.Fatal("the baseline was lost to an unreadable row")
	}
}

// A row unreadable at note time gets its baseline from the first readable
// tick, and the head stays pending until then.
func TestTheRelayBaselinesAtTheFirstReadableTick(t *testing.T) {
	rows := map[string]*registry.Route{"a": {Host: "a", Version: "v1"}}
	readable := false
	touches := 0
	r := &stageRelay{pending: map[string]pendingHead{},
		get: func(h string) (*registry.Route, error) {
			if !readable {
				return nil, errors.New("database is locked")
			}
			return rows[h], nil
		},
		refused: noRefusal,
		touch:   func() { touches++ }}
	r.note("a", "v2")
	if !r.tick() {
		t.Fatal("an unreadable row is not an outcome")
	}
	readable = true
	if !r.tick() {
		t.Fatal("v2 is still outstanding at the first readable tick")
	}
	rows["a"].Version = "v3"
	if r.tick() {
		t.Fatal("kept asking after the host moved off its baseline")
	}
}

// The loop runs on its own goroutine, touches on its own interval and stops
// when the agent's context is cancelled.
func TestTheRelayLoopTicksAndStopsWithTheContext(t *testing.T) {
	t.Parallel()
	var touches atomic.Int32
	r := &stageRelay{pending: map[string]pendingHead{},
		get:     func(h string) (*registry.Route, error) { return &registry.Route{Host: h, Version: "v1"}, nil },
		refused: noRefusal,
		touch:   func() { touches.Add(1) }}
	r.note("a", "v2")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.run(ctx, 5*time.Millisecond); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for touches.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if touches.Load() < 2 {
		t.Fatal("the loop did not retransmit")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop outlived its context")
	}
	n := touches.Load()
	time.Sleep(30 * time.Millisecond)
	if touches.Load() != n {
		t.Fatal("touched after the context was cancelled")
	}
}

// stageRequester feeds the armed relay; mintRequester shares its marker and
// throttle but a proof-mint request is not a stage-blocked head, so it must
// not. With no relay armed (the flag off) stageRequester is as before.
func TestOnlyStageRequestsFeedTheRelay(t *testing.T) {
	dd := t.TempDir()
	stageRequester(dd)("a", "v2", nil) // unarmed: no panic, marker as before
	if _, err := os.Stat(filepath.Join(dd, stageRequestMarker)); err != nil {
		t.Fatalf("marker not written with no relay armed: %v", err)
	}
	r := &stageRelay{pending: map[string]pendingHead{}, get: func(string) (*registry.Route, error) { return nil, nil }, refused: noRefusal, touch: func() {}}
	armedStageRelay.Store(r)
	t.Cleanup(func() { armedStageRelay.Store(nil) })
	mintRequester(dd)("m", "v9", nil)
	if len(r.pending) != 0 {
		t.Fatalf("a mint request reached the relay: %v", r.pending)
	}
	stageRequester(dd)("a", "v2", nil)
	if r.pending["a"].ver != "v2" {
		t.Fatalf("a stage-blocked head did not reach the relay: %v", r.pending)
	}
}

// armStageRelay reads root's real records: the registry row and the refusal
// file in the data dir.
func TestArmStageRelayReadsRootsRecords(t *testing.T) {
	reg, dd := testRegistry(t), t.TempDir()
	if err := reg.Upsert(registry.Route{Host: "a.example.com", Version: "v1"}); err != nil {
		t.Fatalf("seed a route: %v", err)
	}
	r := newStageRelay(reg, dd)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }
	r.note("a.example.com", "v2")
	now = now.Add(relayFirstWait) // #1582: first due relayFirstWait after the note
	if !r.tick() {
		t.Fatal("an uninstalled, unrefused head must be outstanding")
	}
	if _, err := os.Stat(filepath.Join(dd, stageRequestMarker)); err != nil {
		t.Fatalf("tick did not touch the marker: %v", err)
	}
	if err := release.WriteRefusal(dd, release.Refusal{Schema: 1, Host: "a.example.com", Version: "v2", Kind: release.RefusalNotProven}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(stageRequestEvery) // past the next wait, so the head is read again
	if r.tick() {
		t.Fatal("kept asking after root wrote a refusal for the head")
	}
}

// The moves worker's requester (movespass.go) asks root for a pass like
// stageRequester but never feeds the relay: its version is a move's held
// version, and nothing would ever tell the relay it was answered.
func TestTheMovesRequesterDoesNotFeedTheRelay(t *testing.T) {
	dd := t.TempDir()
	r := &stageRelay{pending: map[string]pendingHead{}, get: func(string) (*registry.Route, error) { return nil, nil }, refused: noRefusal, touch: func() {}}
	armedStageRelay.Store(r)
	t.Cleanup(func() { armedStageRelay.Store(nil) })
	stageMarkerRequester(dd)("a", "v2", nil)
	if _, err := os.Stat(filepath.Join(dd, stageRequestMarker)); err != nil {
		t.Fatalf("the moves requester did not touch the marker: %v", err)
	}
	if len(r.pending) != 0 {
		t.Fatalf("a moves-path request entered the relay: %v", r.pending)
	}
}

// armRolloutAndRelay arms no relay with CARLOS_SWAP unset (nor set, since
// #1582): the agent arms the relay itself on every box
// (TestTheAgentArmsTheStageRelayOnEveryBox).
func TestTheFlagOffLeavesTheStageRelayUnarmed(t *testing.T) {
	armedStageRelay.Store(nil)
	svc, reg, dd := rolloutFixture(t, false)
	if m := armRolloutAndRelay(context.Background(), noEnv, svc, reg, dd, nil, unusedStore); m != nil {
		t.Fatal("CARLOS_SWAP unset armed the scheduler")
	}
	if armedStageRelay.Load() != nil {
		t.Fatal("CARLOS_SWAP unset armed the stage relay")
	}
}

// Astra R1 T15: root can fail to answer for good, and the relay must not
// touch the marker for as long as the head stays on the channel. After
// relayGiveUp with neither an install nor a refusal it drops the head with a
// log line and stops touching; the next blocked pass notes it again, which
// asks for another relayGiveUp.
func TestTheRelayGivesUpOnAHeadRootNeverAnswersAndNotesItAgain(t *testing.T) {
	rows := map[string]*registry.Route{"a": {Host: "a", Version: "v1"}}
	now := time.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC)
	touches := 0
	var lines []string
	r := &stageRelay{pending: map[string]pendingHead{},
		get:     func(h string) (*registry.Route, error) { return rows[h], nil },
		refused: noRefusal,
		touch:   func() { touches++ },
		now:     func() time.Time { return now },
		logf:    func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }}
	r.note("a", "v2")
	now = now.Add(relayGiveUp - time.Second)
	if !r.tick() || touches != 1 {
		t.Fatalf("just under the give-up: outstanding or touches wrong (touches %d)", touches)
	}
	if len(lines) != 0 {
		t.Fatalf("logged before the give-up: %q", lines)
	}
	now = now.Add(time.Second)
	if r.tick() || touches != 1 {
		t.Fatalf("at the give-up the relay still asked (touches %d)", touches)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "v2") || !strings.Contains(lines[0], "a") {
		t.Fatalf("give-up log = %q, want one line naming the head and the host", lines)
	}
	if len(r.pending) != 0 {
		t.Fatalf("the dropped head is still pending: %v", r.pending)
	}
	if r.tick() || touches != 1 || len(lines) != 1 {
		t.Fatalf("a tick after the drop touched or logged again (touches %d, lines %q)", touches, lines)
	}
	r.note("a", "v2") // the next blocked pass
	if !r.tick() || touches != 2 {
		t.Fatalf("the head noted again was not asked for (touches %d)", touches)
	}
	now = now.Add(relayGiveUp - time.Second)
	if !r.tick() {
		t.Fatal("the fresh hour ended early: a re-noted head must count from the new note")
	}
}

// The hour counts from the first note of a head, not from each note: a
// blocked pass every few seconds re-notes the same head, and that must not
// keep it alive for ever. A newer head is a different request and starts its
// own hour.
func TestTheRelayCountsTheHourFromTheFirstNoteOfAHead(t *testing.T) {
	now := time.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC)
	touches := 0
	r := &stageRelay{pending: map[string]pendingHead{},
		get:     func(h string) (*registry.Route, error) { return &registry.Route{Host: h, Version: "v1"}, nil },
		refused: noRefusal,
		touch:   func() { touches++ },
		now:     func() time.Time { return now },
		logf:    func(string, ...any) {}}
	r.note("a", "v2")
	for range 4 {
		now = now.Add(15 * time.Minute)
		r.note("a", "v2")
	}
	if r.tick() {
		t.Fatal("re-noting the same head kept it past the hour")
	}
	r.note("a", "v3")
	now = now.Add(relayGiveUp - time.Minute)
	if !r.tick() {
		t.Fatal("a newer head did not get its own hour")
	}
}

// Root's outcome still wins over the clock: a head installed or refused
// inside the hour is dropped quietly, with no give-up line.
func TestTheRelayLogsNoGiveUpForAnAnsweredHead(t *testing.T) {
	rows := map[string]*registry.Route{"a": {Host: "a", Version: "v1"}}
	now := time.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC)
	var lines []string
	r := &stageRelay{pending: map[string]pendingHead{},
		get:     func(h string) (*registry.Route, error) { return rows[h], nil },
		refused: noRefusal,
		touch:   func() {},
		now:     func() time.Time { return now },
		logf:    func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }}
	r.note("a", "v2")
	now = now.Add(time.Minute)
	rows["a"].Version = "v2"
	if r.tick() || len(lines) != 0 {
		t.Fatalf("an installed head: outstanding or logged %q", lines)
	}
}
