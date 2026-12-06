// Package judgediff is the differential harness for S3 polling part 4
// (spec §4): every reader that judges only the records it selects is run
// twice from independently reset copies of one random fixture, once with the
// filter forced off (provision.ForceJudgeAllForTest) and once on, with slot
// read failures placed only on records the filter skips, and the two runs'
// outcomes and log lines are compared. Tests only import it; no binary
// does, and no package provision test file does (provision does not import
// it back; TestJudgediffNotImportedByProduction).
//
// It does not import internal/release, so it adds no release importer (the
// code-health ratchet's release-importers total). It reaches the store only
// through a caller-supplied Backend, which each test package builds from its
// bucket-shaped DirStore adapter.
package judgediff

import (
	"fmt"
	"maps"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
)

// Outcome is one run's result as the reader's test captures it: decisions,
// refusals, errors, coverage, whatever that reader produces. Run calls
// off.Equal(on): the receiver is the filter-off run, the argument the
// filtered one. Equal returns nil when on is what off predicts for the
// records the filtered run judged (each task defines "predicts" for its
// reader; a strict reader's error goes through StrictErrorAllowed or,
// with a reference, StrictErrorAllowedWithReference), and an
// error saying what differs otherwise.
type Outcome interface {
	Equal(other Outcome) error
}

// FactsOutcome is an Outcome that reports its pass's facts for the log
// allowances (PassFacts). Run uses the filtered run's facts; SkippedFailures
// is Run's own.
type FactsOutcome interface {
	Outcome
	PassFacts() PassFacts
}

// DefaultSeeds is how many seeds a differential test runs by default, with
// or without -short: each seed builds whole worlds (a console fixture, a
// box's stores), so CI's shards run this many. JUDGEDIFF_SEEDS=200 runs the
// wider sweep, once, before a branch is handed off.
const DefaultSeeds = 20

// Seeds is the seeds a differential test runs: DefaultSeeds, or
// JUDGEDIFF_SEEDS=<n> of them (an integer of at least 1);
// JUDGEDIFF_SEED=<n> replays that one seed and wins over JUDGEDIFF_SEEDS.
// A value that does not parse fails the test.
func Seeds(t testing.TB) []int64 {
	t.Helper()
	seeds, err := seedsFrom(os.Getenv("JUDGEDIFF_SEED"), os.Getenv("JUDGEDIFF_SEEDS"))
	if err != nil {
		t.Fatalf("judgediff: %v", err)
	}
	return seeds
}

// seedsFrom is Seeds from the two variables' values ("" when unset).
func seedsFrom(one, count string) ([]int64, error) {
	if one != "" {
		n, err := strconv.ParseInt(one, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("JUDGEDIFF_SEED=%q: %v", one, err)
		}
		return []int64{n}, nil
	}
	n := DefaultSeeds
	if count != "" {
		v, err := strconv.Atoi(count)
		if err != nil || v < 1 {
			return nil, fmt.Errorf("JUDGEDIFF_SEEDS=%q: want an integer of at least 1", count)
		}
		n = v
	}
	out := make([]int64, n)
	for i := range out {
		out[i] = int64(i + 1)
	}
	return out, nil
}

// SkippedOnlyFailures picks up to n hosts to fail, from cov.SkippedHosts
// only (spec §4: failures go only on records the filter skips).
func SkippedOnlyFailures(rng *rand.Rand, cov provision.Coverage, n int) map[string]bool {
	hosts := slices.Sorted(maps.Keys(cov.SkippedHosts))
	rng.Shuffle(len(hosts), func(i, j int) { hosts[i], hosts[j] = hosts[j], hosts[i] })
	out := map[string]bool{}
	for _, h := range hosts[:min(n, len(hosts))] {
		out[h] = true
	}
	return out
}

// Run is the differential loop. For each seed it generates a Spec, runs it
// filtered once to learn the Coverage, chooses failures on skipped hosts
// only (up to two), then runs the filter off (under
// provision.ForceJudgeAllForTest) and on, each from a fresh Materialize the
// run func makes, with the same Spec and failures. It fails a seed when
// off.Equal(on) does, when the filtered run's selection differs from the
// probe's, when a filtered Coverage certifies, when the off run's Coverage
// is filtered, or when DiffLogs refuses the logs under
// Allowances[reader]. Every failure names its seed.
//
// run materializes sp itself (a fresh backend and registry each call) and
// returns its Outcome and the Coverage of its judged walk. filtered is false
// only for the off run.
func Run(t *testing.T, reader string, opts Options, run func(t *testing.T, sp Spec, filtered bool) (Outcome, provision.Coverage)) {
	t.Helper()
	for _, seed := range Seeds(t) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			fail := func(format string, args ...any) {
				t.Helper()
				t.Fatalf("seed %d (replay: JUDGEDIFF_SEED=%d): %s", seed, seed, fmt.Sprintf(format, args...))
			}
			sp := Generate(seed, opts)

			probeLogs := CaptureLogs(t)
			_, probe := run(t, sp, true)
			probeLogs.Stop()

			rng := rand.New(rand.NewSource(seed))
			sp.FailSlots = SkippedOnlyFailures(rng, probe, 1+rng.Intn(2))

			// The seam is restored by a defer, so a FailNow inside the
			// off run cannot leave later seeds judging everything.
			offLogs := CaptureLogs(t)
			off, offCov := func() (Outcome, provision.Coverage) {
				defer provision.ForceJudgeAllForTest(true)()
				defer offLogs.Stop()
				return run(t, sp, false)
			}()

			onLogs := CaptureLogs(t)
			on, onCov := run(t, sp, true)
			onLogs.Stop()

			if offCov.Filtered() {
				fail("the filter-off run is filtered: %+v", offCov)
			}
			if !maps.Equal(onCov.Skipped, probe.Skipped) {
				fail("the filtered run skipped %v, the probe %v: selection must not depend on slot reads", onCov.Skipped, probe.Skipped)
			}
			if len(onCov.Skipped) > 0 && (!onCov.Filtered() || onCov.Certifies(true)) {
				fail("a filtered Coverage certifies: %+v", onCov)
			}
			if err := off.Equal(on); err != nil {
				fail("outcomes differ (failures on %v): %v", slices.Sorted(maps.Keys(sp.FailSlots)), err)
			}
			facts := PassFacts{}
			if f, ok := on.(FactsOutcome); ok {
				facts = f.PassFacts()
			}
			facts.SkippedFailures = len(sp.FailSlots)
			skipped := map[string]bool{}
			maps.Copy(skipped, onCov.Skipped)
			maps.Copy(skipped, onCov.SkippedHosts)
			if err := DiffLogs(offLogs, onLogs, skipped, facts, Allowances[reader]); err != nil {
				fail("%v", err)
			}
		})
	}
}
