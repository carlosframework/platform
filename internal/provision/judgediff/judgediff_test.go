package judgediff

import (
	"regexp"
	"slices"
	"testing"
)

// The seed ruling: 20 seeds by default, -short or not; JUDGEDIFF_SEEDS
// sets the count (an integer of at least 1, else the test fails);
// JUDGEDIFF_SEED replays one seed and wins over JUDGEDIFF_SEEDS.
func TestSeedsFrom(t *testing.T) {
	upTo := func(n int) []int64 {
		out := make([]int64, n)
		for i := range out {
			out[i] = int64(i + 1)
		}
		return out
	}
	for _, c := range []struct {
		one, count string
		want       []int64
		bad        bool
	}{
		{want: upTo(DefaultSeeds)},
		{count: "200", want: upTo(200)},
		{count: "1", want: upTo(1)},
		{one: "7", want: []int64{7}},
		{one: "7", count: "200", want: []int64{7}},
		{one: "7", count: "junk", want: []int64{7}},
		{one: "x", bad: true},
		{count: "0", bad: true},
		{count: "-3", bad: true},
		{count: "2.5", bad: true},
		{count: "many", bad: true},
	} {
		got, err := seedsFrom(c.one, c.count)
		if (err != nil) != c.bad || !slices.Equal(got, c.want) {
			t.Errorf("seedsFrom(%q, %q) = %v, %v; want %v (error %v)", c.one, c.count, got, err, c.want, c.bad)
		}
	}
	if DefaultSeeds != 20 {
		t.Fatalf("DefaultSeeds = %d, want 20", DefaultSeeds)
	}
}

// Seeds reads the variables; -short does not change the count.
func TestSeedsDefaultIgnoresShort(t *testing.T) {
	t.Setenv("JUDGEDIFF_SEED", "")
	t.Setenv("JUDGEDIFF_SEEDS", "")
	if got := Seeds(t); len(got) != DefaultSeeds {
		t.Fatalf("Seeds = %d seeds (short %v), want %d", len(got), testing.Short(), DefaultSeeds)
	}
	t.Setenv("JUDGEDIFF_SEEDS", "3")
	if got := Seeds(t); !slices.Equal(got, []int64{1, 2, 3}) {
		t.Fatalf("Seeds with JUDGEDIFF_SEEDS=3 = %v", got)
	}
	t.Setenv("JUDGEDIFF_SEED", "9")
	if got := Seeds(t); !slices.Equal(got, []int64{9}) {
		t.Fatalf("Seeds with JUDGEDIFF_SEED=9 = %v", got)
	}
}

// A per-app entry (Allowed.App) judges each line with the facts of the app
// it names: one pass's line for an app with an empty prunable set may go,
// another app's may not, and a line naming no app is refused.
func TestDiffLogsPerAppAllowance(t *testing.T) {
	line := regexp.MustCompile(`^retention (\S+): pruning nothing$`)
	allow := []Allowed{{
		Pattern: line,
		App: func(l string) string {
			if m := line.FindStringSubmatch(l); m != nil && m[1] != "none" {
				return m[1]
			}
			return ""
		},
		When: func(f PassFacts) bool { return f.EmptyPrunable[f.App] },
		Why:  "test",
	}}
	facts := PassFacts{EmptyPrunable: map[string]bool{"a/x": true}}
	off := []string{"retention a/x: pruning nothing", "retention b/y: pruning nothing", "retention none: pruning nothing"}
	if err := DiffLogs(LogsOf(off...), LogsOf(off[1:]...), nil, facts, allow); err != nil {
		t.Fatalf("a/x's line, empty prunable set, refused: %v", err)
	}
	if err := DiffLogs(LogsOf(off...), LogsOf(off[0], off[2]), nil, facts, allow); err == nil {
		t.Fatal("b/y's line went with a non-empty prunable set and was allowed")
	}
	if err := DiffLogs(LogsOf(off...), LogsOf(off[:2]...), nil, PassFacts{EmptyPrunable: map[string]bool{"": true}}, allow); err == nil {
		t.Fatal("a line naming no app was allowed")
	}
}
