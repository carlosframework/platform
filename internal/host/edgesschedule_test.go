package host

import (
	"errors"
	"github.com/carlosframework/platform/internal/release"
	"testing"
	"time"
)

// Moved from edgesclaims_test.go (Astra plan R2-1), now on the loop's one
// remaining extra pass: an assets pass is a publication. While the bucket
// refuses every write, assets passes wait out the schedule's backoff and
// their own failures move it; once writes succeed they run again on every
// tick that has one due.
func TestEdgesScheduleAssetPassesObeyTheRetryBackoff(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC)
	state := &edgesLoopState{sched: newEdgesFileSchedule(start, func() time.Duration { return 5*time.Minute + 30*time.Second })}
	failUntil := start.Add(20 * time.Minute)
	var during, after []time.Time
	for clock := start; clock.Before(failUntil.Add(8 * time.Minute)); clock = clock.Add(edgesFileWatchInterval) {
		// An assets rewrite is due on every tick; the registry never moves.
		if !state.dueWith(clock, "fp", true, true) {
			continue
		}
		if state.timed() && state.assetDue && !state.schedDue {
			t.Fatalf("%s: an assets-only pass counted as the timer's", clock)
		}
		ok := !clock.Before(failUntil)
		if ok {
			after = append(after, clock)
		} else {
			during = append(during, clock)
		}
		state.done(clock, ok)
	}
	// Unthrottled, an assets pass every tick would be 600 attempts in 20
	// minutes. The backoff (2 s doubling to 5 min) plus the timer allows
	// about a dozen.
	t.Logf("%d attempts while failing, %d after", len(during), len(after))
	if len(during) > 16 {
		t.Fatalf("%d publication attempts while every write failed, want at most 16 (first: %v)", len(during), during[:min(len(during), 5)])
	}
	// Recovery waits out the backoff (at most five minutes), then the
	// assets passes resume on every tick.
	if len(after) < 3 || after[len(after)-1].Sub(after[len(after)-2]) != edgesFileWatchInterval {
		t.Fatalf("passes after writes recovered = %v, want an assets pass on every tick within eight minutes", after)
	}
}

func TestGroupReaderRefusalRetryBound(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		group, refuseReaders bool
	}{
		{"group-reader-refusal", true, true},
		{"group-store-failure", true, false},
		{"fixed-store-failure", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := readyGroupAdmission(t)
			a.group = tc.group
			a.knownReaders = []string{"missing"}
			s := &readerStore{Store: release.NewDirStore(t.TempDir())}
			reg := edgesTestRegistry(t)
			ident := edgesFile{Box: "self", RoleSource: a, RolePublishRequired: true}
			var last []byte
			pubErr := edgesFileWriteClaims(t.Context(), s, reg, ident, "192.0.2.1", &last, true, nil, false, nil, nil)
			if tc.group && (!errors.Is(pubErr, errGroupReadersNotReady) || s.puts != 0) {
				t.Fatalf("group reader refusal = %v, puts=%d", pubErr, s.puts)
			}
			if !tc.group && pubErr != nil {
				t.Fatalf("fixed publication refused: %v", pubErr)
			}
			if !tc.refuseReaders {
				pubErr = errors.New("store unavailable")
			}
			start := time.Unix(1000, 0)
			state := &edgesLoopState{sched: newEdgesFileSchedule(start, func() time.Duration { return 5 * time.Minute })}
			var previous time.Time
			var longest time.Duration
			for now := start; now.Before(start.Add(20 * time.Minute)); now = now.Add(edgesFileWatchInterval) {
				if !state.dueWithRole(now, "unchanged", true, false, ident) {
					continue
				}
				if !previous.IsZero() {
					longest = max(longest, now.Sub(previous))
				}
				previous = now
				state.donePublication(now, pubErr)
			}
			if tc.refuseReaders && longest > 30*time.Second {
				t.Fatalf("reader refusal delayed retry %s, want <=30s", longest)
			}
			if !tc.refuseReaders && longest != 5*time.Minute {
				t.Fatalf("ordinary failure cadence changed: %s", longest)
			}
			if !state.dueWithRole(start.Add(time.Hour), "unchanged", true, false, ident) {
				t.Fatal("recovery pass not due")
			}
			state.donePublication(start.Add(time.Hour), nil)
			if !state.sched.retryAt.IsZero() || state.sched.backoff != 0 {
				t.Fatal("success did not reset retry")
			}
		})
	}
}
