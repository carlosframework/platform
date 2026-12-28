package dbverify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/plaincopy"
	"github.com/carlosframework/platform/internal/release"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

var (
	idA = Identity{Account: "bab", App: "shop", Host: "a.example.com", Region: "eu-west-1", Incarnation: "1"}
	idB = Identity{Account: "bab", App: "shop", Host: "a.example.com", Region: "eu-west-1", Incarnation: "2"}
)

func passed(id Identity, when time.Time) Verdict {
	return Verdict{Result: ResultPassed, Identity: id, VerifiedAt: when}
}

func failed(id Identity, when time.Time) Verdict {
	return Verdict{Result: ResultFailed, Reason: "restore_error", Identity: id, VerifiedAt: when}
}

func unverified(id Identity, reason string, when time.Time) Verdict {
	return Verdict{Result: ResultUnverified, Reason: reason, Identity: id, VerifiedAt: when}
}

// One record per box, at a key only that box writes.
func TestKeyFor(t *testing.T) {
	if got := KeyFor("box-a"); got != "control/verify/box-a.json" {
		t.Fatalf("KeyFor(box-a) = %q", got)
	}
	for _, ref := range []string{"", ".", "..", "a/b", `a\b`, "a b", "a\tb", "a\x00b", strings.Repeat("x", 129)} {
		if got := KeyFor(ref); got != "" {
			t.Errorf("KeyFor(%q) = %q, want a refusal", ref, got)
		}
	}
}

// A capped run must not erase the hosts it did not reach, and must not
// restamp them either. The old timestamp is what makes thin coverage visible.
func TestMergeKeepsUnvisitedHostsWithTheirOldTimestamp(t *testing.T) {
	old := at("2026-08-01T00:00:00Z")
	prior := Merge(nil, "box-a", old, []string{"a.example.com", "b.example.com"}, map[string]Verdict{
		"a.example.com": passed(idA, old),
		"b.example.com": passed(Identity{Host: "b.example.com", Incarnation: "1"}, old),
	})
	now := at("2026-08-15T09:00:00Z")

	rec := Merge(prior, "box-a", now, []string{"a.example.com", "b.example.com"},
		map[string]Verdict{"a.example.com": passed(idA, now)})

	if got := rec.Hosts["a.example.com"].VerifiedAt; !got.Equal(now) {
		t.Fatalf("visited host kept the old stamp: %v", got)
	}
	b, ok := rec.Hosts["b.example.com"]
	if !ok {
		t.Fatal("a host the capped run never reached was dropped from the record")
	}
	if b != prior.Hosts["b.example.com"] {
		t.Fatalf("an unvisited host was changed: %+v, was %+v", b, prior.Hosts["b.example.com"])
	}
}

// A retired instance's last pass must not linger and pad the coverage of a
// database that no longer exists.
func TestMergeDropsHostsNoLongerInTheFleet(t *testing.T) {
	old := at("2026-08-01T00:00:00Z")
	prior := &Record{V: 2, Hosts: map[string]Verdict{
		"gone.example.com": passed(Identity{}, old),
		"live.example.com": passed(Identity{}, old),
	}}
	rec := Merge(prior, "box-a", at("2026-08-15T09:00:00Z"), []string{"live.example.com"},
		map[string]Verdict{"other.example.com": passed(Identity{}, old)})
	if _, ok := rec.Hosts["gone.example.com"]; ok {
		t.Fatal("a retired host kept its verdict")
	}
	if _, ok := rec.Hosts["other.example.com"]; ok {
		t.Fatal("a result for a host outside the fleet was recorded")
	}
	if _, ok := rec.Hosts["live.example.com"]; !ok {
		t.Fatal("a live host lost its verdict")
	}
	if rec.V != 2 || rec.Box != "box-a" {
		t.Fatalf("record header: v %d box %q", rec.V, rec.Box)
	}
}

// A fleet host this box has never verdicted is counted, not absent: it is
// unverified, not reached, first seen now, so coverage can be measured
// from the day it appeared.
func TestMergeAddsNeverSeenFleetHostsAsNotReached(t *testing.T) {
	now := at("2026-08-15T09:00:00Z")
	rec := Merge(nil, "box-a", now, []string{"new.example.com"}, nil)
	v, ok := rec.Hosts["new.example.com"]
	if !ok {
		t.Fatal("a never-seen fleet host is missing from the record")
	}
	if v.Result != ResultUnverified || v.Reason != ReasonNotReached || !v.FirstSeen.Equal(now) || v.UnverifiedRuns != 0 || !v.LastDecidedAt.IsZero() {
		t.Fatalf("never-seen host: %+v", v)
	}
	if rec.Unverified() != 1 || rec.Failures() != 0 {
		t.Fatalf("Unverified %d Failures %d", rec.Unverified(), rec.Failures())
	}

	// A later run keeps its first sighting, whatever it finds.
	later := now.Add(24 * time.Hour)
	rec = Merge(rec, "box-a", later, []string{"new.example.com"},
		map[string]Verdict{"new.example.com": unverified(idA, "nothing_replicated", later)})
	if got := rec.Hosts["new.example.com"].FirstSeen; !got.Equal(now) {
		t.Fatalf("FirstSeen = %v, want the first sighting %v", got, now)
	}
	rec = Merge(rec, "box-a", later.Add(24*time.Hour), []string{"new.example.com"},
		map[string]Verdict{"new.example.com": passed(idA, later.Add(24*time.Hour))})
	if got := rec.Hosts["new.example.com"].FirstSeen; !got.Equal(now) {
		t.Fatalf("FirstSeen after a pass = %v, want %v", got, now)
	}
}

// The streak counts runs that tried and could not decide; a decision ends
// it, and a run that never tried (not_reached, no_record) holds it, as
// TestMergeNotReachedHoldsTheStreak shows.
func TestMergeUnverifiedRuns(t *testing.T) {
	fleet := []string{"a.example.com"}
	day := at("2026-08-01T03:00:00Z")
	var rec *Record
	run := func(v Verdict) Verdict {
		rec = Merge(rec, "box-a", day, fleet, map[string]Verdict{"a.example.com": v})
		day = day.Add(24 * time.Hour)
		return rec.Hosts["a.example.com"]
	}
	for i := 1; i <= 3; i++ {
		if got := run(unverified(idA, "record_changed", day)).UnverifiedRuns; got != i {
			t.Fatalf("after %d unverified runs UnverifiedRuns = %d", i, got)
		}
	}
	if got := run(passed(idA, day)).UnverifiedRuns; got != 0 {
		t.Fatalf("a pass left UnverifiedRuns = %d", got)
	}
	run(unverified(idA, "moving", day))
	if got := run(failed(idA, day)).UnverifiedRuns; got != 0 {
		t.Fatalf("a failure left UnverifiedRuns = %d", got)
	}
}

// A run that never reached the host (not_reached, or no_record for a host
// with no record of any family to bind a test to) learned nothing: it
// neither adds to the streak nor ends it.
func TestMergeNotReachedHoldsTheStreak(t *testing.T) {
	for _, reason := range []string{ReasonNotReached, ReasonNoRecord} {
		fleet := []string{"a.example.com"}
		day := at("2026-08-01T03:00:00Z")
		var rec *Record
		run := func(v Verdict) int {
			rec = Merge(rec, "box-a", day, fleet, map[string]Verdict{"a.example.com": v})
			day = day.Add(24 * time.Hour)
			return rec.Hosts["a.example.com"].UnverifiedRuns
		}
		run(unverified(idA, "record_changed", day))
		run(unverified(idA, "record_changed", day))
		if got := run(unverified(idA, reason, day)); got != 2 {
			t.Fatalf("%s: UnverifiedRuns = %d, want the streak held at 2", reason, got)
		}
		if got := run(unverified(idA, "record_changed", day)); got != 3 {
			t.Fatalf("%s: unverified, unverified, %s, unverified gave %d, want 3", reason, reason, got)
		}
		if got := run(unverified(idA, reason, day)); got != 3 {
			t.Fatalf("%s: a second hold gave %d, want 3", reason, got)
		}
		if got := run(passed(idA, day)); got != 0 {
			t.Fatalf("%s: a pass left %d", reason, got)
		}
		if got := run(unverified(idA, reason, day)); got != 0 {
			t.Fatalf("%s: a hold after a pass gave %d, want 0", reason, got)
		}
	}
}

// A group box's host that no usable assignment gave a box is an
// operational fault, not budget exhaustion: three such nights in a row
// raise the unverified alert like any other reason (controller ruling on
// Astra's P2-5).
func TestMergeNoAssignmentCounts(t *testing.T) {
	fleet := []string{"a.example.com"}
	day := at("2026-08-01T03:00:00Z")
	var rec *Record
	for i := 1; i <= 3; i++ {
		rec = Merge(rec, "box-a", day, fleet, map[string]Verdict{"a.example.com": unverified(Identity{}, ReasonNoAssignment, day)})
		day = day.Add(24 * time.Hour)
		if got := rec.Hosts["a.example.com"].UnverifiedRuns; got != i {
			t.Fatalf("after %d no_assignment nights UnverifiedRuns = %d, want %d", i, got, i)
		}
	}
}

// A host the run started and abandoned (cut by the deadline, or stopped)
// learned nothing, so it keeps the verdict it had, streak and all; but it
// carries the attempt's time, so the next run does not start with it
// again (Fable P2-3). A host with no verdict yet is not_reached, attempted.
// The next decided verdict carries no attempt of its own.
func TestMergeAttemptKeepsTheVerdictAndStampsIt(t *testing.T) {
	fleet := []string{"a.example.com", "new.example.com"}
	first := at("2026-08-01T03:00:00Z")
	rec := Merge(nil, "box-a", first, fleet[:1], map[string]Verdict{"a.example.com": passed(idA, first)})
	was := rec.Hosts["a.example.com"]
	night := first.Add(24 * time.Hour)
	tried := night.Add(20 * time.Minute)
	attempt := Verdict{Result: ResultUnverified, Reason: ReasonNotReached, AttemptedAt: tried}
	rec = Merge(rec, "box-a", night, fleet, map[string]Verdict{"a.example.com": attempt, "new.example.com": attempt})
	got := rec.Hosts["a.example.com"]
	want := was
	want.AttemptedAt = tried
	if got != want {
		t.Fatalf("an attempted host\n got %+v\nwant %+v", got, want)
	}
	if v := rec.Hosts["new.example.com"]; v.Result != ResultUnverified || v.Reason != ReasonNotReached ||
		!v.AttemptedAt.Equal(tried) || !v.FirstSeen.Equal(night) || v.UnverifiedRuns != 0 {
		t.Fatalf("an attempted host with no verdict: %+v", v)
	}
	next := night.Add(24 * time.Hour)
	rec = Merge(rec, "box-a", next, fleet, map[string]Verdict{"a.example.com": passed(idA, next)})
	if v := rec.Hosts["a.example.com"]; !v.AttemptedAt.IsZero() || !v.VerifiedAt.Equal(next) {
		t.Fatalf("a decided verdict after an attempt: %+v", v)
	}
	if v := rec.Hosts["new.example.com"]; !v.AttemptedAt.Equal(tried) {
		t.Fatalf("an untouched host lost its attempt: %+v", v)
	}
}

// LastDecidedAt is the last time a restore was decided, passed or failed.
// Undecided nights leave it where it was, which is what lets coverage
// alert on a host that has been unverified for a week.
func TestMergeLastDecidedAt(t *testing.T) {
	fleet := []string{"a.example.com"}
	pass := at("2026-08-01T03:00:00Z")
	rec := Merge(nil, "box-a", pass, fleet, map[string]Verdict{"a.example.com": passed(idA, pass)})
	if got := rec.Hosts["a.example.com"].LastDecidedAt; !got.Equal(pass) {
		t.Fatalf("a pass set LastDecidedAt = %v, want %v", got, pass)
	}
	night5 := pass.Add(5 * 24 * time.Hour)
	night6 := pass.Add(6 * 24 * time.Hour)
	rec = Merge(rec, "box-a", night5, fleet, map[string]Verdict{"a.example.com": unverified(idA, "nothing_replicated", night5)})
	rec = Merge(rec, "box-a", night6, fleet, map[string]Verdict{"a.example.com": unverified(idA, "restore_unreachable", night6)})
	v := rec.Hosts["a.example.com"]
	if !v.LastDecidedAt.Equal(pass) {
		t.Fatalf("unverified nights moved LastDecidedAt to %v, want the pass's %v", v.LastDecidedAt, pass)
	}
	if !v.VerifiedAt.Equal(night6) || v.Result != ResultUnverified {
		t.Fatalf("the latest verdict was not recorded: %+v", v)
	}

	// A failure is a decision too.
	night7 := pass.Add(7 * 24 * time.Hour)
	rec = Merge(rec, "box-a", night7, fleet, map[string]Verdict{"a.example.com": failed(idA, night7)})
	if got := rec.Hosts["a.example.com"].LastDecidedAt; !got.Equal(night7) {
		t.Fatalf("a failure set LastDecidedAt = %v, want %v", got, night7)
	}
}

// A verdict about another incarnation says nothing about this one: the
// first sighting, the last decision and the streak all start over.
func TestMergeIdentityChangeResets(t *testing.T) {
	fleet := []string{"a.example.com"}
	first := at("2026-08-01T03:00:00Z")
	rec := Merge(nil, "box-a", first, fleet, map[string]Verdict{"a.example.com": passed(idA, first)})
	for i := 1; i <= 2; i++ {
		n := first.Add(time.Duration(i) * 24 * time.Hour)
		rec = Merge(rec, "box-a", n, fleet, map[string]Verdict{"a.example.com": unverified(idA, "record_changed", n)})
	}
	if v := rec.Hosts["a.example.com"]; v.UnverifiedRuns != 2 || !v.LastDecidedAt.Equal(first) || !v.FirstSeen.Equal(first) {
		t.Fatalf("setup: %+v", v)
	}

	now := first.Add(3 * 24 * time.Hour)
	got := Merge(rec, "box-a", now, fleet, map[string]Verdict{"a.example.com": unverified(idB, "nothing_replicated", now)}).Hosts["a.example.com"]
	if !got.FirstSeen.Equal(now) || !got.LastDecidedAt.IsZero() || got.UnverifiedRuns != 1 || got.Identity != idB {
		t.Fatalf("a new incarnation's unverified verdict: %+v", got)
	}

	got = Merge(rec, "box-a", now, fleet, map[string]Verdict{"a.example.com": passed(idB, now)}).Hosts["a.example.com"]
	if !got.FirstSeen.Equal(now) || !got.LastDecidedAt.Equal(now) || got.UnverifiedRuns != 0 || got.Identity != idB {
		t.Fatalf("a new incarnation's pass: %+v", got)
	}
}

// A verdict with no identity (the capture itself could not decide one) is
// not evidence of a different instance, and neither is a prior that never
// had one (a not_reached placeholder): nothing resets, so a host that
// cannot be captured for a week still trips coverage on time.
func TestMergeUnknownIdentityIsNotAChange(t *testing.T) {
	fleet := []string{"a.example.com"}
	first := at("2026-08-01T03:00:00Z")
	rec := Merge(nil, "box-a", first, fleet, map[string]Verdict{"a.example.com": passed(idA, first)})
	n1 := first.Add(24 * time.Hour)
	rec = Merge(rec, "box-a", n1, fleet, map[string]Verdict{"a.example.com": unverified(Identity{}, "moving", n1)})
	n2 := first.Add(48 * time.Hour)
	rec = Merge(rec, "box-a", n2, fleet, map[string]Verdict{"a.example.com": unverified(idA, "nothing_replicated", n2)})
	v := rec.Hosts["a.example.com"]
	if !v.FirstSeen.Equal(first) || !v.LastDecidedAt.Equal(first) || v.UnverifiedRuns != 2 {
		t.Fatalf("an unknown identity reset the host: %+v", v)
	}

	if v.Identity != idA {
		t.Fatalf("identity after A, unknown, A: %+v", v.Identity)
	}

	placeholder := Merge(nil, "box-a", first, fleet, nil)
	v = Merge(placeholder, "box-a", n1, fleet, map[string]Verdict{"a.example.com": unverified(idA, "nothing_replicated", n1)}).Hosts["a.example.com"]
	if !v.FirstSeen.Equal(first) || v.UnverifiedRuns != 1 {
		t.Fatalf("the first real verdict after a not_reached placeholder: %+v", v)
	}
}

// Merge owns the bookkeeping: whatever the caller put in FirstSeen,
// LastDecidedAt or UnverifiedRuns is replaced.
func TestMergeOwnsTheBookkeeping(t *testing.T) {
	now := at("2026-08-15T09:00:00Z")
	in := unverified(idA, "moving", now)
	in.FirstSeen, in.LastDecidedAt, in.UnverifiedRuns = at("2020-01-01T00:00:00Z"), at("2020-01-01T00:00:00Z"), 40
	v := Merge(nil, "box-a", now, []string{"a.example.com"}, map[string]Verdict{"a.example.com": in}).Hosts["a.example.com"]
	if !v.FirstSeen.Equal(now) || !v.LastDecidedAt.IsZero() || v.UnverifiedRuns != 1 {
		t.Fatalf("Merge kept the caller's bookkeeping: %+v", v)
	}
}

// The three-valued vocabulary is the point: unreachable is not a pass and not
// an alarm.
func TestUnverifiedIsNeitherPassNorFailure(t *testing.T) {
	rec := &Record{Hosts: map[string]Verdict{
		"ok.example.com":      {Result: ResultPassed},
		"bad.example.com":     {Result: ResultFailed, Reason: "restore_error"},
		"unknown.example.com": {Result: ResultUnverified, Reason: "nothing_replicated"},
	}}
	if got := rec.Failures(); got != 1 {
		t.Fatalf("Failures() = %d, want 1: only the damaged replica is an alarm", got)
	}
	if got := rec.Unverified(); got != 1 {
		t.Fatalf("Unverified() = %d, want 1", got)
	}
	if v := rec.Hosts["unknown.example.com"]; v.OK() || !v.Unverified() {
		t.Fatal("an undecided verdict reported OK")
	}
	if v := rec.Hosts["ok.example.com"]; !v.OK() || v.Unverified() {
		t.Fatal("a pass did not report OK")
	}
	// A result this version does not know is never read as fine.
	odd := &Record{Hosts: map[string]Verdict{"x.example.com": {Result: "current"}}}
	if odd.Failures() != 1 || odd.Hosts["x.example.com"].OK() {
		t.Fatal("an unknown result read as a pass")
	}
}

func TestLoadPublishRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())

	// Never run: absent is not an error.
	got, err := Load(ctx, store, "box-a")
	if err != nil {
		t.Fatalf("Load on a fresh deployment: %v", err)
	}
	if got != nil {
		t.Fatalf("Load invented a record: %+v", got)
	}

	now := at("2026-08-15T09:00:00Z")
	full := Verdict{
		Result: ResultPassed, Identity: idA, Prefix: "hib/a.example.com",
		BracketOpenedAt: now.Add(-time.Minute), VerifiedAt: now, TXID: 0x2a,
		WrittenAt: now.Add(-time.Hour), RestoredBytes: 4096, Freshness: FreshnessUnknown,
		Detail: "restored clean",
	}
	rec := Merge(nil, "box-a", now, []string{"a.example.com"}, map[string]Verdict{"a.example.com": full})
	if err := Publish(ctx, store, rec); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	got, err = Load(ctx, store, "box-a")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got == nil || got.Hosts["a.example.com"] != rec.Hosts["a.example.com"] {
		t.Fatalf("round-trip lost the verdict: %+v, want %+v", got, rec.Hosts["a.example.com"])
	}
	if got.V != 2 || got.Box != "box-a" || !got.CheckedAt.Equal(now) {
		t.Fatalf("round-trip lost the provenance: %+v", got)
	}
	body, _, err := store.Get(ctx, "control/verify/box-a.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"result":"passed"`, `"incarnation":"1"`, `"txid":42`, `"restored_bytes":4096`, `"freshness":"unknown"`, `"first_seen"`, `"last_decided_at"`, `"bracket_opened_at"`, `"written_at"`} {
		if !bytes.Contains(body, []byte(field)) {
			t.Errorf("the published record has no %s: %s", field, body)
		}
	}

	// And a second publish replaces rather than conflicting.
	rec2 := Merge(got, "box-a", now.Add(time.Hour), []string{"a.example.com"},
		map[string]Verdict{"a.example.com": failed(idA, now.Add(time.Hour))})
	if err := Publish(ctx, store, rec2); err != nil {
		t.Fatalf("second Publish: %v", err)
	}
	got, err = Load(ctx, store, "box-a")
	if err != nil {
		t.Fatalf("Load after replace: %v", err)
	}
	if got.Failures() != 1 {
		t.Fatalf("replace did not land: %+v", got)
	}
}

func TestInvalidRefIsRefused(t *testing.T) {
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	if _, err := Load(ctx, store, "a/b"); !errors.Is(err, ErrInvalidRef) {
		t.Fatalf("Load: %v", err)
	}
	if err := Publish(ctx, store, &Record{V: 2, Box: ".."}); !errors.Is(err, ErrInvalidRef) {
		t.Fatalf("Publish: %v", err)
	}
	if err := RemoveHost(ctx, store, "", "a.example.com"); !errors.Is(err, ErrInvalidRef) {
		t.Fatalf("RemoveHost: %v", err)
	}
	if keys, _ := store.List(ctx, ""); len(keys) != 0 {
		t.Fatalf("a refused call wrote %v", keys)
	}
}

// Two boxes publishing at once never touch each other's record: each
// writes only its own key, so neither can erase the other's verdicts.
func TestPublishWritesOnlyItsOwnKey(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	fleetA, fleetB := []string{"a.example.com"}, []string{"b.example.com"}
	var recA, recB *Record
	for i := 0; i < 3; i++ {
		now := at("2026-08-15T09:00:00Z").Add(time.Duration(i) * 10 * time.Minute)
		recA = Merge(recA, "box-a", now, fleetA, map[string]Verdict{"a.example.com": passed(idA, now)})
		recB = Merge(recB, "box-b", now, fleetB, map[string]Verdict{"b.example.com": unverified(Identity{}, "moving", now)})
		// box-b publishes between box-a's read and box-a's write.
		racing := releaseStoreFunc{Store: s, beforePut: func() {
			if err := Publish(ctx, s, recB); err != nil {
				t.Fatal(err)
			}
		}}
		if err := Publish(ctx, racing, recA); err != nil {
			t.Fatalf("box-a publish %d: %v", i, err)
		}
	}
	gotA, err := Load(ctx, s, "box-a")
	if err != nil {
		t.Fatal(err)
	}
	gotB, err := Load(ctx, s, "box-b")
	if err != nil {
		t.Fatal(err)
	}
	if gotA.Box != "box-a" || len(gotA.Hosts) != 1 || !gotA.Hosts["a.example.com"].OK() {
		t.Fatalf("box-a's record: %+v", gotA)
	}
	if gotB.Box != "box-b" || len(gotB.Hosts) != 1 || !gotB.Hosts["b.example.com"].Unverified() || gotB.Hosts["b.example.com"].UnverifiedRuns != 3 {
		t.Fatalf("box-b's record: %+v", gotB)
	}
	keys, err := s.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(keys)
	if want := []string{"control/verify/box-a.json", "control/verify/box-b.json"}; !slices.Equal(keys, want) {
		t.Fatalf("keys written: %v, want %v", keys, want)
	}
}

// A moved host's restore-verification entry is removed by the landing
// (moves spec §6.3, §7.6 local): the load, the delete and the put happen
// inside each CAS attempt (Plan 2 ruling G31), so a record that changed
// between the read and the write is re-read rather than overwritten with
// a stale body. No record, or no entry for the host, is nothing to do.
func TestRemoveHostDeletesInsideTheCAS(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	if err := RemoveHost(ctx, s, "b", "a.example"); err != nil {
		t.Fatalf("no record: %v", err)
	}
	v := passed(Identity{}, at("2026-10-07T08:00:00Z"))
	rec := &Record{V: 2, Box: "b", CheckedAt: at("2026-10-07T09:00:00Z"), Hosts: map[string]Verdict{
		"a.example": v,
		"b.example": v,
	}}
	if err := Publish(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	if err := RemoveHost(ctx, s, "b", "c.example"); err != nil {
		t.Fatalf("no entry: %v", err)
	}
	// Another writer adds a host between this remove's read and its put: the
	// race is lost once, then won on a fresh read that keeps the newcomer.
	raced := false
	racing := releaseStoreFunc{Store: s, beforePut: func() {
		if raced {
			return
		}
		raced = true
		cur, _ := Load(ctx, s, "b")
		cur.Hosts["d.example"] = unverified(Identity{}, "moving", at("2026-10-07T09:30:00Z"))
		if err := Publish(ctx, s, cur); err != nil {
			t.Fatal(err)
		}
	}}
	if err := RemoveHost(ctx, racing, "b", "a.example"); err != nil {
		t.Fatal(err)
	}
	got, err := Load(ctx, s, "b")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Hosts["a.example"]; ok || len(got.Hosts) != 2 || !got.Hosts["d.example"].Unverified() || !got.Hosts["b.example"].OK() {
		t.Fatalf("after the remove: %+v", got.Hosts)
	}
	if !raced {
		t.Fatal("the race was never run")
	}
}

// RemoveHost edits only the named box's record: another box's verdict for
// the same host stays, byte for byte.
func TestRemoveHostOwnRecordOnly(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := at("2026-10-07T09:00:00Z")
	for _, ref := range []string{"box-a", "box-b"} {
		rec := Merge(nil, ref, now, []string{"a.example.com", "other.example.com"}, map[string]Verdict{
			"a.example.com":     passed(idA, now),
			"other.example.com": passed(Identity{}, now),
		})
		if err := Publish(ctx, s, rec); err != nil {
			t.Fatal(err)
		}
	}
	beforeB, _, err := s.Get(ctx, KeyFor("box-b"))
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveHost(ctx, s, "box-a", "a.example.com"); err != nil {
		t.Fatal(err)
	}
	gotA, err := Load(ctx, s, "box-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := gotA.Hosts["a.example.com"]; ok || len(gotA.Hosts) != 1 {
		t.Fatalf("box-a's record after the remove: %+v", gotA.Hosts)
	}
	afterB, _, err := s.Get(ctx, KeyFor("box-b"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeB, afterB) {
		t.Fatalf("box-b's record changed:\n%s\n%s", beforeB, afterB)
	}
}

// PublishOver drops what someone else removed since the caller last saw
// the record: a host in known that the record in the bucket no longer has
// was removed by a landing move (RemoveHost), and a publish built from an
// older record must not put it back (Astra P2-4). The check runs inside
// each CAS attempt, so a removal between the read and the write is seen on
// the retry. Hosts the caller did not know about are kept: they are its
// own news.
func TestPublishOverKeepsRemovals(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := at("2026-10-07T09:00:00Z")
	start := Merge(nil, "box-a", now, []string{"a.example.com", "b.example.com"}, map[string]Verdict{
		"a.example.com": passed(idA, now), "b.example.com": passed(Identity{}, now),
	})
	if err := Publish(ctx, s, start); err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{"a.example.com": true, "b.example.com": true}

	// The landing removes a.example.com between this publish's read and
	// its write: the put loses the CAS, rereads, and leaves a out.
	raced := false
	racing := releaseStoreFunc{Store: s, beforePut: func() {
		if raced {
			return
		}
		raced = true
		if err := RemoveHost(ctx, s, "box-a", "a.example.com"); err != nil {
			t.Fatal(err)
		}
	}}
	later := now.Add(10 * time.Minute)
	rec := Merge(start, "box-a", later, []string{"a.example.com", "b.example.com", "c.example.com"}, map[string]Verdict{
		"a.example.com": passed(idA, later), "c.example.com": passed(Identity{}, later),
	})
	dropped, err := PublishOver(ctx, racing, rec, known)
	if err != nil {
		t.Fatal(err)
	}
	if !raced {
		t.Fatal("the race was never run")
	}
	if !slices.Equal(dropped, []string{"a.example.com"}) {
		t.Fatalf("dropped %v, want the removed host", dropped)
	}
	got, err := Load(ctx, s, "box-a")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"b.example.com", "c.example.com"}; !slices.Equal(sortedKeys(got.Hosts), want) {
		t.Fatalf("published %v, want %v", sortedKeys(got.Hosts), want)
	}
	if _, ok := rec.Hosts["a.example.com"]; ok {
		t.Fatal("the caller's record still carries the removed host")
	}

	// With no record at all there is nothing anyone removed.
	empty := release.NewDirStore(t.TempDir())
	dropped, err = PublishOver(ctx, empty, Merge(nil, "box-a", now, []string{"a.example.com"}, nil), known)
	if err != nil || len(dropped) != 0 {
		t.Fatalf("over no record: dropped %v, %v", dropped, err)
	}
}

func sortedKeys(m map[string]Verdict) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// releaseStoreFunc is a release.Store whose Put first runs beforePut.
type releaseStoreFunc struct {
	release.Store
	beforePut func()
}

func (r releaseStoreFunc) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if r.beforePut != nil {
		r.beforePut()
	}
	return r.Store.Put(ctx, key, body, ifMatch)
}

// An unknown identity carries the last known one forward, so a later
// verdict about a different incarnation is still recognised as one: A
// passes, a night cannot capture, then B appears. B starts over.
func TestMergeUnknownIdentityKeepsTheLastKnown(t *testing.T) {
	fleet := []string{"a.example.com"}
	first := at("2026-08-01T03:00:00Z")
	rec := Merge(nil, "box-a", first, fleet, map[string]Verdict{"a.example.com": passed(idA, first)})
	n1 := first.Add(24 * time.Hour)
	rec = Merge(rec, "box-a", n1, fleet, map[string]Verdict{"a.example.com": unverified(Identity{}, "moving", n1)})
	if v := rec.Hosts["a.example.com"]; v.Identity != idA || v.UnverifiedRuns != 1 || !v.LastDecidedAt.Equal(first) {
		t.Fatalf("the unknown night lost A: %+v", v)
	}
	n2 := first.Add(48 * time.Hour)
	v := Merge(rec, "box-a", n2, fleet, map[string]Verdict{"a.example.com": unverified(idB, "nothing_replicated", n2)}).Hosts["a.example.com"]
	if v.Identity != idB || !v.FirstSeen.Equal(n2) || !v.LastDecidedAt.IsZero() || v.UnverifiedRuns != 1 {
		t.Fatalf("A, unknown, B kept A's history for B: %+v", v)
	}
}

// TestMergeLeftOut: a host the run left out (no database to back up) is
// recorded under LeftOut, never in Hosts, whatever the prior verdict was.
// An unvisited host keeps what it had, a verdict or a LeftOut entry; a
// host with a verdict this run leaves LeftOut; a host started and
// abandoned is an attempt like any other, so it goes to Hosts as
// not_reached rather than staying hidden; and a host no longer in the
// fleet leaves LeftOut as it leaves Hosts.
func TestMergeLeftOut(t *testing.T) {
	night1 := at("2026-11-13T03:00:00Z")
	night2 := night1.Add(24 * time.Hour)
	fleet := []string{"was-unverified.example.com", "still-out.example.com", "came-back.example.com",
		"abandoned.example.com", "new.example.com"}
	prior := &Record{V: 2, Box: "box-a", CheckedAt: night1,
		Hosts: map[string]Verdict{
			"was-unverified.example.com": {Result: ResultUnverified, Reason: "nothing_replicated", UnverifiedRuns: 2, FirstSeen: night1},
		},
		LeftOut: map[string]LeftOut{
			"still-out.example.com": {At: night1, Incarnation: "s1"},
			"came-back.example.com": {At: night1, Incarnation: "c1"},
			"abandoned.example.com": {At: night1, Incarnation: "a1"},
			"gone.example.com":      {At: night1, Incarnation: "g1"},
		}}
	rec := MergeLeftOut(prior, "box-a", night2, fleet,
		map[string]Verdict{
			"came-back.example.com": passed(Identity{Incarnation: "c1"}, night2),
			"abandoned.example.com": {Result: ResultUnverified, Reason: ReasonNotReached, AttemptedAt: night2},
		},
		map[string]LeftOut{"was-unverified.example.com": {At: night2, Incarnation: "w1"}})

	if want := []string{"abandoned.example.com", "came-back.example.com", "new.example.com"}; !slices.Equal(sortedKeys(rec.Hosts), want) {
		t.Fatalf("Hosts %v, want %v", sortedKeys(rec.Hosts), want)
	}
	if got := sortedLeftOut(rec.LeftOut); !slices.Equal(got, []string{"still-out.example.com", "was-unverified.example.com"}) {
		t.Fatalf("LeftOut %v", got)
	}
	if lo := rec.LeftOut["was-unverified.example.com"]; !lo.At.Equal(night2) || lo.Incarnation != "w1" {
		t.Fatalf("this run's entry: %+v", lo)
	}
	if lo := rec.LeftOut["still-out.example.com"]; !lo.At.Equal(night1) || lo.Incarnation != "s1" {
		t.Fatalf("an unvisited host's entry was not carried: %+v", lo)
	}
	if v := rec.Hosts["came-back.example.com"]; !v.OK() {
		t.Fatalf("came-back: %+v", v)
	}
	if v := rec.Hosts["abandoned.example.com"]; v.Reason != ReasonNotReached || !v.AttemptedAt.Equal(night2) {
		t.Fatalf("abandoned: %+v", v)
	}

	// Merge is MergeLeftOut with nothing left out this run: it still
	// carries an unvisited host's entry.
	if lo, ok := Merge(prior, "box-a", night2, fleet, nil).LeftOut["still-out.example.com"]; !ok || !lo.At.Equal(night1) {
		t.Fatalf("Merge dropped an unvisited LeftOut entry: %+v", lo)
	}
	// And a record with none says nothing about it on the wire.
	body, err := json.Marshal(Merge(nil, "box-a", night2, []string{"a.example.com"}, nil))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(body, []byte("left_out")) {
		t.Fatalf("an empty LeftOut was written: %s", body)
	}
}

func sortedLeftOut(m map[string]LeftOut) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// A landing move clears a left-out host from the landing box's record as
// it clears a verdict, and a publish built before the landing does not put
// it back.
func TestRemoveHostAndPublishOverClearLeftOut(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := at("2026-11-13T03:00:00Z")
	start := MergeLeftOut(nil, "box-a", now, []string{"a.example.com", "site.example.com"},
		map[string]Verdict{"a.example.com": passed(idA, now)},
		map[string]LeftOut{"site.example.com": {At: now, Incarnation: "s1"}})
	if err := Publish(ctx, s, start); err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{"a.example.com": true, "site.example.com": true}
	if err := RemoveHost(ctx, s, "box-a", "site.example.com"); err != nil {
		t.Fatal(err)
	}
	got, err := Load(ctx, s, "box-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.LeftOut["site.example.com"]; ok {
		t.Fatalf("RemoveHost left the LeftOut entry: %+v", got.LeftOut)
	}
	later := now.Add(10 * time.Minute)
	rec := MergeLeftOut(start, "box-a", later, []string{"a.example.com", "site.example.com"}, nil,
		map[string]LeftOut{"site.example.com": {At: later, Incarnation: "s1"}})
	dropped, err := PublishOver(ctx, s, rec, known)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(dropped, []string{"site.example.com"}) {
		t.Fatalf("dropped %v, want the removed left-out host", dropped)
	}
	if got, err = Load(ctx, s, "box-a"); err != nil || len(got.LeftOut) != 0 || !slices.Equal(sortedKeys(got.Hosts), []string{"a.example.com"}) {
		t.Fatalf("published %+v, %v; want a alone and nothing left out", got, err)
	}
}

// --- the plain outcome (plain-backup slice 1, Task 1; spec §4.8) ---------------

const plainKey = "plain/r7/hosts/a.example.com/1/0/79798787.sqlite3"

func plainAt(reason plaincopy.Reason, when time.Time) *PlainOutcome {
	return &PlainOutcome{LastAttempt: string(reason), LastAttemptAt: when}
}

// TestMergePlainFirstOff: the first attempt, refused by the switch, is
// recorded with its time and no copy.
func TestMergePlainFirstOff(t *testing.T) {
	now := at("2026-12-13T03:00:00Z")
	got := MergePlain(nil, plainAt(plaincopy.Off, now))
	want := &PlainOutcome{LastAttempt: "off", LastAttemptAt: now}
	if got == nil || *got != *want {
		t.Fatalf("MergePlain(nil, off) = %+v, want %+v", got, want)
	}
}

// TestMergePlainOffKeepsSuccessResetsStreak: a refusal keeps the last copy
// and ends a failure streak.
func TestMergePlainOffKeepsSuccessResetsStreak(t *testing.T) {
	okAt := at("2026-12-10T03:00:00Z")
	prev := &PlainOutcome{LastOKAt: okAt, LastOKKey: plainKey, LastOKTimeKnown: true,
		LastAttempt: "put_failed", LastAttemptAt: at("2026-12-12T03:00:00Z"), FailedDays: 2}
	now := at("2026-12-13T03:00:00Z")
	got := MergePlain(prev, plainAt(plaincopy.Off, now))
	want := PlainOutcome{LastOKAt: okAt, LastOKKey: plainKey, LastOKTimeKnown: true, LastAttempt: "off", LastAttemptAt: now}
	if *got != want {
		t.Fatalf("got %+v, want %+v", *got, want)
	}
	if prev.LastAttempt != "put_failed" || prev.FailedDays != 2 {
		t.Fatalf("the merge changed prev: %+v", *prev)
	}
}

// TestMergePlainFailedOncePerUTCDay: put_failed counts a day once, however
// many runs fail that UTC day; the next day adds one, and anything else
// ends the streak.
func TestMergePlainFailedOncePerUTCDay(t *testing.T) {
	var p *PlainOutcome
	steps := []struct {
		at     string
		reason plaincopy.Reason
		want   int
	}{
		{"2026-12-11T03:00:00Z", plaincopy.PutFailed, 1},
		{"2026-12-11T23:59:59Z", plaincopy.PutFailed, 1},
		{"2026-12-12T00:00:00Z", plaincopy.PutFailed, 2},
		{"2026-12-12T18:00:00Z", plaincopy.PutFailed, 2},
		{"2026-12-13T03:00:00Z", plaincopy.PutFailed, 3},
		{"2026-12-13T04:00:00Z", plaincopy.Plan, 0},
		{"2026-12-13T05:00:00Z", plaincopy.PutFailed, 1},
		{"2026-12-14T03:00:00Z", plaincopy.OK, 0},
	}
	for i, s := range steps {
		cur := plainAt(s.reason, at(s.at))
		if s.reason == plaincopy.OK {
			cur.LastOKKey, cur.LastOKAt = plainKey, at(s.at)
		}
		p = MergePlain(p, cur)
		if p.FailedDays != s.want {
			t.Fatalf("step %d (%s at %s): failed_days %d, want %d", i, s.reason, s.at, p.FailedDays, s.want)
		}
	}
	// A run in another zone is still counted by its UTC day.
	dub := time.FixedZone("UTC+1", 3600)
	p = MergePlain(nil, plainAt(plaincopy.PutFailed, time.Date(2026, 12, 15, 23, 30, 0, 0, time.UTC)))
	p = MergePlain(p, plainAt(plaincopy.PutFailed, time.Date(2026, 12, 16, 0, 15, 0, 0, dub))) // 23:15 UTC on the 15th
	if p.FailedDays != 1 {
		t.Fatalf("two failures on one UTC day in two zones: failed_days %d, want 1", p.FailedDays)
	}
}

// TestMergePlainNotReachedKeeps: a nil outcome (the drill did not reach the
// upload) is no attempt: the previous outcome stands, whether the host's
// verdict this run is not_reached (kept whole) or a failure (merged).
func TestMergePlainNotReachedKeeps(t *testing.T) {
	prev := &PlainOutcome{LastOKAt: at("2026-12-10T03:00:00Z"), LastOKKey: plainKey, LastOKTimeKnown: true,
		LastAttempt: "put_failed", LastAttemptAt: at("2026-12-12T03:00:00Z"), FailedDays: 1}
	if got := MergePlain(prev, nil); got == nil || *got != *prev {
		t.Fatalf("MergePlain(prev, nil) = %+v, want %+v", got, *prev)
	}
	if got := MergePlain(nil, nil); got != nil {
		t.Fatalf("MergePlain(nil, nil) = %+v, want nil", got)
	}

	old := at("2026-12-12T03:00:00Z")
	now := at("2026-12-13T03:00:00Z")
	pass := passed(idA, old)
	pass.Plain = prev
	prior := &Record{V: 2, Box: "box-a", CheckedAt: old, Hosts: map[string]Verdict{"a.example.com": pass}}
	for name, r := range map[string]Verdict{
		"not reached": {Result: ResultUnverified, Reason: ReasonNotReached, AttemptedAt: now},
		"failed":      failed(idA, now),
		"unverified":  unverified(idA, "storage_unavailable", now),
	} {
		rec := Merge(prior, "box-a", now, []string{"a.example.com"}, map[string]Verdict{"a.example.com": r})
		got := rec.Hosts["a.example.com"].Plain
		if got == nil || *got != *prev {
			t.Fatalf("%s: plain %+v, want the previous %+v", name, got, *prev)
		}
	}
}

// TestMergePlainNewIdentityResets: a new instance under the same host
// starts the plain outcome over, through mergeOne, as the verdict's own
// bookkeeping does.
func TestMergePlainNewIdentityResets(t *testing.T) {
	old := at("2026-12-12T03:00:00Z")
	now := at("2026-12-13T03:00:00Z")
	pass := passed(idA, old)
	pass.Plain = &PlainOutcome{LastOKAt: old, LastOKKey: plainKey, LastOKTimeKnown: true,
		LastAttempt: "put_failed", LastAttemptAt: old, FailedDays: 3}
	prior := &Record{V: 2, Box: "box-a", CheckedAt: old, Hosts: map[string]Verdict{"a.example.com": pass}}

	next := passed(idB, now)
	next.Plain = plainAt(plaincopy.Off, now)
	rec := Merge(prior, "box-a", now, []string{"a.example.com"}, map[string]Verdict{"a.example.com": next})
	want := PlainOutcome{LastAttempt: "off", LastAttemptAt: now}
	if got := rec.Hosts["a.example.com"].Plain; got == nil || *got != want {
		t.Fatalf("new identity, off: plain %+v, want %+v", got, want)
	}

	none := failed(idB, now)
	rec = Merge(prior, "box-a", now, []string{"a.example.com"}, map[string]Verdict{"a.example.com": none})
	if got := rec.Hosts["a.example.com"].Plain; got != nil {
		t.Fatalf("new identity, no attempt: plain %+v, want none", got)
	}
}

// TestMergePlainExistsSameKeyKeepsTime: a run at 03:00 copies; a run at
// 18:00 finds the same key already there (412). The copy's time stays
// 03:00, still known.
func TestMergePlainExistsSameKeyKeepsTime(t *testing.T) {
	three := at("2026-12-13T03:00:00Z")
	eighteen := at("2026-12-13T18:00:00Z")
	p := MergePlain(nil, &PlainOutcome{LastAttempt: "ok", LastAttemptAt: three, LastOKKey: plainKey, LastOKAt: three})
	p = MergePlain(p, &PlainOutcome{LastAttempt: "exists", LastAttemptAt: eighteen, LastOKKey: plainKey,
		LastOKAt: at("2026-12-13T00:00:00Z")})
	want := PlainOutcome{LastOKAt: three, LastOKKey: plainKey, LastOKTimeKnown: true, LastAttempt: "exists", LastAttemptAt: eighteen}
	if *p != want {
		t.Fatalf("got %+v, want %+v", *p, want)
	}
}

// TestMergePlainExistsLostPublication: the 03:00 copy's verdict was never
// published, and the 18:00 run gets 412. The key is recorded, the time
// is the key's UTC day start (what the caller fills in), not 18:00, and
// it is marked unknown.
func TestMergePlainExistsLostPublication(t *testing.T) {
	dayStart := at("2026-12-13T00:00:00Z")
	eighteen := at("2026-12-13T18:00:00Z")
	prev := &PlainOutcome{LastOKAt: at("2026-12-12T03:00:00Z"), LastOKKey: "plain/r7/hosts/a.example.com/1/0/79798788.sqlite3",
		LastOKTimeKnown: true, LastAttempt: "ok", LastAttemptAt: at("2026-12-12T03:00:00Z")}
	for name, p := range map[string]*PlainOutcome{"no earlier outcome": nil, "an earlier day's copy": prev} {
		got := MergePlain(p, &PlainOutcome{LastAttempt: "exists", LastAttemptAt: eighteen, LastOKKey: plainKey, LastOKAt: dayStart})
		want := PlainOutcome{LastOKAt: dayStart, LastOKKey: plainKey, LastOKTimeKnown: false, LastAttempt: "exists", LastAttemptAt: eighteen}
		if *got != want {
			t.Fatalf("%s: got %+v, want %+v", name, *got, want)
		}
	}
}

// The field is additive: a verdict without one omits it, and a record
// from before it parses with none.
func TestPlainOutcomeWire(t *testing.T) {
	b, err := json.Marshal(passed(idA, at("2026-12-13T03:00:00Z")))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["plain"]; ok {
		t.Fatalf("a verdict with no plain outcome carries one: %s", b)
	}
	v := passed(idA, at("2026-12-13T03:00:00Z"))
	v.Plain = plainAt(plaincopy.Off, at("2026-12-13T03:00:00Z"))
	b, err = json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var back struct {
		Plain map[string]any `json:"plain"`
	}
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Plain["last_attempt"] != "off" || back.Plain["last_attempt_at"] != "2026-12-13T03:00:00Z" {
		t.Fatalf("plain on the wire: %s", b)
	}
	if _, ok := back.Plain["failed_days"]; !ok {
		t.Fatalf("failed_days missing: %s", b)
	}
}

// TestFitPlain (astra R1 P2c): a record within the limit is returned as it
// is; one over it only with its plain outcomes comes back without them,
// every other field kept, and the caller's record untouched; one over it
// even without them is returned as it is, for the caller's own refusal.
func TestFitPlain(t *testing.T) {
	now := at("2026-12-13T03:00:00Z")
	pass := passed(idA, now)
	pass.Plain = plainAt(plaincopy.Off, now)
	rec := Merge(nil, "box-a", now, []string{"a.example.com", "b.example.com"}, map[string]Verdict{
		"a.example.com": pass,
		"b.example.com": failed(Identity{Host: "b.example.com", Incarnation: "1"}, now),
	})
	with, _ := json.Marshal(rec)
	without, _ := json.Marshal(rec.WithoutPlain())
	if len(without) >= len(with) {
		t.Fatalf("sanity: without plain %d bytes, with %d", len(without), len(with))
	}

	got, dropped, err := FitPlain(rec, len(with))
	if err != nil || dropped || got != rec {
		t.Fatalf("within the limit: %p dropped %v err %v, want rec as it is", got, dropped, err)
	}
	got, dropped, err = FitPlain(rec, len(with)-1)
	if err != nil || !dropped {
		t.Fatalf("over the limit: dropped %v err %v", dropped, err)
	}
	if b, _ := json.Marshal(got); !bytes.Equal(b, without) {
		t.Fatalf("fitted record\n%s\nwant\n%s", b, without)
	}
	if rec.Hosts["a.example.com"].Plain == nil {
		t.Fatal("FitPlain changed the caller's record")
	}
	if got.Hosts["b.example.com"] != rec.Hosts["b.example.com"] {
		t.Fatalf("the failure changed: %+v", got.Hosts["b.example.com"])
	}
	got, dropped, err = FitPlain(rec, len(without)-1)
	if err != nil || dropped || got != rec {
		t.Fatalf("over the limit even without plain: dropped %v err %v, want rec as it is", dropped, err)
	}
}

// TestMergePlainBindsTheAttempt (astra R2 P2.1): the outcome carries the
// replica prefix and bracket-opening time of the attempt that produced
// its last attempt, so a reader can bind it to that replica and copy; a
// run with no attempt keeps them with the outcome they belong to.
func TestMergePlainBindsTheAttempt(t *testing.T) {
	t1, t2 := at("2026-12-12T03:00:00Z"), at("2026-12-13T03:00:00Z")
	first := &PlainOutcome{LastAttempt: "off", LastAttemptAt: t1, Prefix: "hib/a", BracketOpenedAt: t1.Add(-time.Minute)}
	p := MergePlain(nil, first)
	if p.Prefix != "hib/a" || !p.BracketOpenedAt.Equal(t1.Add(-time.Minute)) {
		t.Fatalf("first attempt: %+v", *p)
	}
	if kept := MergePlain(p, nil); kept.Prefix != "hib/a" || !kept.BracketOpenedAt.Equal(p.BracketOpenedAt) {
		t.Fatalf("no attempt: %+v", *kept)
	}
	next := MergePlain(p, &PlainOutcome{LastAttempt: "plan", LastAttemptAt: t2, Prefix: "hib/b", BracketOpenedAt: t2.Add(-time.Minute)})
	if next.Prefix != "hib/b" || !next.BracketOpenedAt.Equal(t2.Add(-time.Minute)) {
		t.Fatalf("next attempt: %+v", *next)
	}
}

// bigRecord is box-a's record: n passing hosts with a plain outcome each,
// and gone.example.com, a failure whose detail is pad bytes long.
func bigRecord(n, pad int, now time.Time) *Record {
	vs := map[string]Verdict{}
	fleet := []string{"gone.example.com"}
	for i := 0; i < n; i++ {
		h := strings.Repeat("h", 1) + string(rune('a'+i%26)) + strings.Repeat("x", i/26) + ".example.com"
		v := passed(Identity{Host: h, Incarnation: "1"}, now)
		v.Plain = &PlainOutcome{LastAttempt: "off", LastAttemptAt: now, Prefix: "hib/" + h, BracketOpenedAt: now}
		vs[h], fleet = v, append(fleet, h)
	}
	gone := failed(Identity{Host: "gone.example.com", Incarnation: "1"}, now)
	gone.Detail = strings.Repeat("x", pad)
	vs["gone.example.com"] = gone
	return Merge(nil, "box-a", now, fleet, vs)
}

func jsonLen(t *testing.T, v any) int {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return len(b)
}

// TestPublishOverFitsAfterRemovals (astra R2 P2.2): the body is fitted to
// RecordMax inside each attempt, after the hosts someone else removed
// are taken out. A removal that brings the record under the limit keeps
// every plain outcome; one that leaves it over only with them drops them,
// and the body is within the limit; one over even without them is
// published as it is.
func TestPublishOverFitsAfterRemovals(t *testing.T) {
	ctx := context.Background()
	now := at("2026-12-13T03:00:00Z")
	const n = 40
	probe := bigRecord(n, 0, now)
	withPlain, bare := jsonLen(t, probe), jsonLen(t, probe.WithoutPlain())
	delta := withPlain - bare
	if delta < 200 {
		t.Fatalf("sanity: the plain outcomes add %d bytes", delta)
	}
	known := map[string]bool{"gone.example.com": true}
	publishOver := func(t *testing.T, rec *Record) *Record {
		t.Helper()
		s := release.NewDirStore(t.TempDir())
		// The bucket's record no longer has gone.example.com: a landing
		// move removed it since the run read it.
		cur := rec.WithoutPlain()
		cur.Hosts = map[string]Verdict{}
		for h, v := range rec.Hosts {
			if h != "gone.example.com" {
				cur.Hosts[h] = v
			}
		}
		if err := Publish(ctx, s, cur); err != nil {
			t.Fatal(err)
		}
		dropped, err := PublishOver(ctx, s, rec, known)
		if err != nil || !slices.Equal(dropped, []string{"gone.example.com"}) {
			t.Fatalf("dropped %v, %v", dropped, err)
		}
		body, _, err := s.Get(ctx, KeyFor("box-a"))
		if err != nil {
			t.Fatal(err)
		}
		var got Record
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Hosts) != n {
			t.Fatalf("published %d hosts, want %d", len(got.Hosts), n)
		}
		return &got
	}
	plains := func(r *Record) int {
		k := 0
		for _, v := range r.Hosts {
			if v.Plain != nil {
				k++
			}
		}
		return k
	}

	t.Run("the removal brings it under", func(t *testing.T) {
		// Over the limit with gone's detail, under without it.
		rec := bigRecord(n, RecordMax-withPlain+1000, now)
		if jsonLen(t, rec) <= RecordMax {
			t.Fatal("sanity: the record is not over the limit")
		}
		if got := publishOver(t, rec); plains(got) != n {
			t.Fatalf("%d plain outcomes kept, want all %d", plains(got), n)
		}
	})
	t.Run("still over only with the outcomes", func(t *testing.T) {
		// After the removal, the hosts without their outcomes are under
		// the limit by half the outcomes' size.
		hostsOnly := bigRecord(n, 0, now)
		delete(hostsOnly.Hosts, "gone.example.com")
		base := jsonLen(t, hostsOnly.WithoutPlain())
		// Make the remaining hosts large by padding one passing host's
		// detail, so the removal alone is not enough.
		rec := bigRecord(n, 10, now)
		var first string
		for h := range rec.Hosts {
			if h != "gone.example.com" && (first == "" || h < first) {
				first = h
			}
		}
		v := rec.Hosts[first]
		v.Detail = strings.Repeat("y", RecordMax-base-delta/2)
		rec.Hosts[first] = v
		bare := rec.WithoutPlain()
		delete(bare.Hosts, "gone.example.com")
		if jsonLen(t, bare) > RecordMax {
			t.Fatal("sanity: over the limit even without the outcomes")
		}
		got := publishOver(t, rec)
		if plains(got) != 0 {
			t.Fatalf("%d plain outcomes kept over the limit", plains(got))
		}
		if jsonLen(t, got) > RecordMax {
			t.Fatalf("published %d bytes, over %d", jsonLen(t, got), RecordMax)
		}
		if rec.Hosts[first].Plain == nil {
			t.Fatal("PublishOver stripped the caller's outcomes")
		}
	})
	t.Run("over even without them", func(t *testing.T) {
		rec := bigRecord(n, 10, now)
		var first string
		for h := range rec.Hosts {
			if h != "gone.example.com" && (first == "" || h < first) {
				first = h
			}
		}
		v := rec.Hosts[first]
		v.Detail = strings.Repeat("y", RecordMax)
		rec.Hosts[first] = v
		if got := publishOver(t, rec); plains(got) != n {
			t.Fatalf("%d plain outcomes, want the record as it is", plains(got))
		}
	})
}

// A full copy is too old when it is over two days older than the newest change
// that came back with it. A night that restored nothing leaves that as it was,
// another instance under the same name does not.
func TestMergeSnapshotOld(t *testing.T) {
	now := at("2026-12-20T03:00:00Z")
	restored := func(id Identity, older time.Duration) Verdict {
		v := passed(id, now)
		v.WrittenAt, v.SnapshotAt = now, now.Add(-older)
		return v
	}
	const h = "a.example.com"
	var rec *Record
	for _, night := range []struct {
		name string
		v    map[string]Verdict
		old  bool
	}{
		{"two days to the second", map[string]Verdict{h: restored(idA, 48*time.Hour)}, false},
		{"older", map[string]Verdict{h: restored(idA, 48*time.Hour+time.Second)}, true},
		{"not reached", nil, true},
		{"not tested", map[string]Verdict{h: unverified(idA, "storage_unavailable", now)}, true},
		{"failed", map[string]Verdict{h: failed(idA, now)}, true},
		{"passed, and its full copy has no date", map[string]Verdict{h: passed(idA, now)}, true},
		{"a new full copy", map[string]Verdict{h: restored(idA, time.Hour)}, false},
		{"failed, and it was fine", map[string]Verdict{h: failed(idA, now)}, false},
		{"older again", map[string]Verdict{h: restored(idA, 72*time.Hour)}, true},
		{"another instance, not tested", map[string]Verdict{h: unverified(idB, "storage_unavailable", now)}, false},
	} {
		rec = Merge(rec, "box-a", now, []string{h}, night.v)
		if got := rec.Hosts[h].SnapshotOld; got != night.old {
			t.Errorf("%s: old = %v", night.name, got)
		}
	}
}

// A box with 6,400 hosts, every one with an old full copy, still fits the
// agent's copy of the record: over its limit, no rule would hear anything.
func TestTheLocalRecordFitsWithOldSnapshots(t *testing.T) {
	now := at("2026-12-20T03:00:00Z").Add(123456789)
	rec := &Record{V: 2, Box: "box-a", CheckedAt: now, Hosts: map[string]Verdict{}}
	for i := range 6400 {
		v := unverified(idA, "storage_unavailable", now)
		v.Prefix, v.UnverifiedRuns, v.FirstSeen, v.LastDecidedAt, v.SnapshotOld = strings.Repeat("p", 60), 3, now, now, true
		rec.Hosts[fmt.Sprintf("sleeping-%04d.example.org", i)] = v
	}
	raw, err := MarshalFitted(rec, LocalMax)
	if err != nil {
		t.Fatal(err)
	}
	var got Record
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	old := 0
	for _, v := range got.Hosts {
		if v.SnapshotOld && v.UnverifiedRuns == 3 {
			old++
		}
	}
	if len(raw) > LocalMax || len(got.Hosts) != 6400 || old != 6400 {
		t.Errorf("%d bytes, %d hosts, %d old; want 6400 and 6400 within %d", len(raw), len(got.Hosts), old, LocalMax)
	}
}
