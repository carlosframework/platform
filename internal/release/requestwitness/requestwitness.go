// Package requestwitness is the measurement half of the request witnesses
// (S3 polling part 3 spec §3.3): what a witness reads off a counting
// DirStore, and how it compares that with its pins. Tests only import it;
// no binary does.
//
// It does not import internal/release, so it adds no release importer
// (the code-health ratchet's release-importers total). The one piece that
// must name release.DirStore, the bucket-shaped adapter that embeds it, stays
// in each test package as a few lines calling Witness.NoteDirs.
package requestwitness

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/s3meter"
)

// Counter is the request count a witness reads: release.RequestCounter.
type Counter interface {
	Get(op string, class s3meter.Class) int
	Reset()
}

// Ops is every operation a DirStore counts, and Classes every key class, so
// Counts misses nothing a Counter holds.
var (
	Ops     = []string{"GetObject", "PutObject", "ListObjectsV2", "DeleteObject", "DeleteObjects"}
	Classes = []s3meter.Class{s3meter.ClassSlots, s3meter.ClassApps, s3meter.ClassAccounts, s3meter.ClassMetrics, s3meter.ClassControl, s3meter.ClassOther}
)

// Witness reads one store's request counts and the prefixes its ListDirs
// was asked for. The store's adapter calls NoteDirs from its ListDirs.
// Safe for concurrent use.
type Witness struct {
	counter Counter

	mu   sync.Mutex
	dirs map[string]int
}

// New is a witness over c, the store's own counter.
func New(c Counter) *Witness { return &Witness{counter: c, dirs: map[string]int{}} }

// NoteDirs records one ListDirs of prefix.
func (w *Witness) NoteDirs(prefix string) {
	w.mu.Lock()
	w.dirs[prefix]++
	w.mu.Unlock()
}

// Reset zeroes the request counts and the ListDirs notes.
func (w *Witness) Reset() {
	w.counter.Reset()
	w.mu.Lock()
	w.dirs = map[string]int{}
	w.mu.Unlock()
}

// Counts is every non-zero request count since the last Reset, keyed
// "<op> <class>".
func (w *Witness) Counts() map[string]int {
	out := map[string]int{}
	for _, op := range Ops {
		for _, c := range Classes {
			if n := w.counter.Get(op, c); n > 0 {
				out[op+" "+string(c)] = n
			}
		}
	}
	return out
}

// RequireBucketWalk fails unless every account in accts had its app
// directories listed on their own (ListDirs of apps/<account>/) exactly
// want times since the last Reset, or at least once when want is 0: the
// walk took the bucket-shaped path.
func (w *Witness) RequireBucketWalk(t testing.TB, accts []string, want int) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, a := range accts {
		n := w.dirs["apps/"+a+"/"]
		if (want == 0 && n == 0) || (want > 0 && n != want) {
			t.Fatalf("listed the app directories of %s %d time(s) on their own: not the bucket-shaped walk (ListDirs %v)", a, n, w.dirs)
		}
	}
}

// Require fails unless got is want exactly, naming every row that differs.
func Require(t testing.TB, reader string, got, want map[string]int) {
	t.Helper()
	if maps.Equal(got, want) {
		return
	}
	keys := map[string]bool{}
	for k := range got {
		keys[k] = true
	}
	for k := range want {
		keys[k] = true
	}
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		fmt.Fprintf(&b, "\n  %-28s got %5d want %5d", k, got[k], want[k])
	}
	t.Fatalf("%s: requests differ from the pins:%s", reader, b.String())
}
