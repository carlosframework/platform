//go:build linux

package instancefs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// chain makes depth nested directories named name under dir/top, one
// component at a time from a parent descriptor, with a file at the bottom.
// It returns the number of bytes the bottom file's full path would take.
func chain(t *testing.T, dir string, depth int, name string) int {
	t.Helper()
	if err := os.Mkdir(filepath.Join(dir, "top"), 0o700); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(filepath.Join(dir, "top"), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	length := len(dir) + len("/top")
	for range depth {
		if err := unix.Mkdirat(fd, name, 0o700); err != nil {
			unix.Close(fd)
			t.Fatal(err)
		}
		next, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		unix.Close(fd)
		if err != nil {
			t.Fatal(err)
		}
		fd = next
		length += 1 + len(name)
	}
	defer unix.Close(fd)
	file, err := unix.Openat(fd, "leaf", unix.O_CREAT|unix.O_WRONLY|unix.O_CLOEXEC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	unix.Close(file)
	return length + len("/leaf")
}

// lowNofile caps this process's open descriptors at n for the rest of the
// test, restoring the old limit before the temporary directory's cleanup.
func lowNofile(t *testing.T, n uint64) {
	t.Helper()
	var old unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &old); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: n, Max: old.Max}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Setrlimit(unix.RLIMIT_NOFILE, &old) })
}

func gone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s still there: %v", path, err)
	}
}

// F6: a tree 10,000 directories deep purges with only 16 descriptors
// allowed to the whole process.
func TestRemoveAllBeneathTenThousandDeepLowNofile(t *testing.T) {
	if testing.Short() {
		t.Skip("walks a 10,000-deep tree")
	}
	dir := t.TempDir()
	chain(t, dir, 10000, "d")
	lowNofile(t, 16)
	start := time.Now()
	if err := RemoveAllBeneath(dir, "top"); err != nil {
		t.Fatal(err)
	}
	t.Logf("10,000 deep: %s", time.Since(start))
	gone(t, filepath.Join(dir, "top"))
}

// F6: a tree whose deepest path is longer than 64 KiB (well past PATH_MAX)
// purges: no joined path ever reaches the kernel.
func TestRemoveAllBeneathPathOver64KiBLowNofile(t *testing.T) {
	dir := t.TempDir()
	name := strings.Repeat("n", 255)
	if n := chain(t, dir, 260, name); n <= 64<<10 {
		t.Fatalf("fixture path is only %d bytes", n)
	}
	lowNofile(t, 16)
	if err := RemoveAllBeneath(dir, "top"); err != nil {
		t.Fatal(err)
	}
	gone(t, filepath.Join(dir, "top"))
}

// F6: a directory of 100,000 entries purges in batches: the names are
// never all in memory at once.
func TestRemoveAllBeneathHundredThousandEntriesBoundedMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("creates 100,000 files")
	}
	dir := t.TempDir()
	top := filepath.Join(dir, "top")
	if err := os.Mkdir(top, 0o700); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(top, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	// 100,000 names of 120 bytes: about 13 MiB as Go strings if read whole.
	pad := strings.Repeat("x", 113)
	for i := range 100000 {
		f, err := unix.Openat(fd, fmt.Sprintf("%06d-%s", i, pad), unix.O_CREAT|unix.O_WRONLY|unix.O_CLOEXEC, 0o600)
		if err != nil {
			unix.Close(fd)
			t.Fatal(err)
		}
		unix.Close(f)
	}
	unix.Close(fd)
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	peak := base.HeapAlloc
	stop := make(chan struct{})
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		var m runtime.MemStats
		for {
			runtime.ReadMemStats(&m)
			peak = max(peak, m.HeapAlloc)
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	err = RemoveAllBeneath(dir, "top")
	close(stop)
	<-sampled
	if err != nil {
		t.Fatal(err)
	}
	gone(t, top)
	t.Logf("heap growth during purge: %d KiB", (peak-base.HeapAlloc)>>10)
	if grew := peak - base.HeapAlloc; grew > 6<<20 {
		t.Fatalf("heap grew %d KiB while purging", grew>>10)
	}
}

func files(t *testing.T, dir string, n int) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%04d", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// The walk never holds more than three directory descriptors, dir's
// included, even across its anchors in a deep tree with side branches, and
// gives every one back.
func TestRemoveAllBeneathHoldsAtMostThreeDescriptors(t *testing.T) {
	dir := t.TempDir()
	chain(t, dir, 700, "d")
	p := filepath.Join(dir, "top")
	for depth := range 700 {
		p = filepath.Join(p, "d")
		if depth%97 == 0 {
			files(t, filepath.Join(p, "side", "deeper"), 300)
		}
	}
	lowNofile(t, 16)
	r := treeRemover{dir: dir, top: "top", path: filepath.Join(dir, "top"), maxDepth: removeMaxDepth}
	if err := r.remove(); err != nil {
		t.Fatal(err)
	}
	gone(t, filepath.Join(dir, "top"))
	if r.peak > 3 || r.live != 0 {
		t.Fatalf("peak=%d live=%d directory descriptors", r.peak, r.live)
	}
}

// A directory swapped for a symlink between batches is not followed: the
// walk refuses the link, and the next removal unlinks it and finishes.
func TestRemoveAllBeneathSwappedDirectoryNotFollowed(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	files(t, filepath.Join(outside, "sub"), 1)
	files(t, outside, 1)
	top := filepath.Join(dir, "top")
	files(t, filepath.Join(top, "D"), 600)
	files(t, filepath.Join(top, "D", "sub"), 1)
	swapped := false
	r := treeRemover{dir: dir, top: "top", path: top, maxDepth: removeMaxDepth, afterBatch: func(stack []string) error {
		if !swapped && len(stack) > 0 && stack[0] == "D" {
			swapped = true
			if err := os.Rename(filepath.Join(top, "D"), filepath.Join(top, "D2")); err != nil {
				return err
			}
			return os.Symlink(outside, filepath.Join(top, "D"))
		}
		return nil
	}}
	err := r.remove()
	if !swapped {
		t.Fatal("never swapped")
	}
	if !errors.Is(err, unix.ELOOP) && !errors.Is(err, unix.ENOTDIR) {
		t.Fatalf("walked through the swapped-in symlink: %v", err)
	}
	t.Logf("refused: %v", err)
	for _, f := range []string{"f0000", "sub/f0000"} {
		if _, e := os.Stat(filepath.Join(outside, f)); e != nil {
			t.Fatalf("followed the symlink: %s: %v (removal said %v)", f, e, err)
		}
	}
	if err := RemoveAllBeneath(dir, "top"); err != nil {
		t.Fatal(err)
	}
	gone(t, top)
	for _, f := range []string{"f0000", "sub/f0000"} {
		if _, e := os.Stat(filepath.Join(outside, f)); e != nil {
			t.Fatalf("retry followed the symlink: %s: %v", f, e)
		}
	}
}

// An error mid-walk leaves a smaller tree; the next removal finishes it.
func TestRemoveAllBeneathInterruptedResumes(t *testing.T) {
	dir := t.TempDir()
	top := filepath.Join(dir, "top")
	files(t, top, 300)
	files(t, filepath.Join(top, "a"), 300)
	files(t, filepath.Join(top, "b", "c"), 300)
	injected := errors.New("injected")
	batches := 0
	r := treeRemover{dir: dir, top: "top", path: top, maxDepth: removeMaxDepth, afterBatch: func([]string) error {
		if batches++; batches == 3 {
			return injected
		}
		return nil
	}}
	if err := r.remove(); !errors.Is(err, injected) {
		t.Fatalf("err=%v", err)
	}
	if r.live != 0 {
		t.Fatalf("%d directory descriptors left open", r.live)
	}
	if _, err := os.Lstat(top); err != nil {
		t.Fatal("interrupted removal already finished")
	}
	if err := RemoveAllBeneath(dir, "top"); err != nil {
		t.Fatal(err)
	}
	gone(t, top)
}

// Past the depth bound the walk does not refuse: it moves the directory it
// would have descended into up into top and carries on, so any depth
// purges with the same bounded stack and descriptors. The bound sits at an
// anchor (512) and between anchors (300), and below the first (8).
func TestRemoveAllBeneathPastDepthBoundHoists(t *testing.T) {
	for _, c := range []struct{ bound, depth int }{{8, 40}, {300, 1500}, {512, 1500}} {
		t.Run(fmt.Sprintf("bound=%d", c.bound), func(t *testing.T) {
			dir := t.TempDir()
			chain(t, dir, c.depth, "d")
			files(t, filepath.Join(dir, "top", "d"), 300)
			lowNofile(t, 16)
			r := treeRemover{dir: dir, top: "top", path: filepath.Join(dir, "top"), maxDepth: c.bound}
			if err := r.remove(); err != nil {
				t.Fatal(err)
			}
			if r.live != 0 || r.peak > 3 {
				t.Fatalf("live=%d peak=%d directory descriptors", r.live, r.peak)
			}
			gone(t, filepath.Join(dir, "top"))
		})
	}
}

// A directory on the walk's stack renamed out of the tree mid-walk leaves
// its contents behind under the new name. The walk cannot reach it again,
// and its error must not read as "no such file": callers take that for a
// tree already gone and report the purge done.
func TestRemoveAllBeneathAncestorMovedIsNotGone(t *testing.T) {
	dir := t.TempDir()
	top := filepath.Join(dir, "top")
	files(t, filepath.Join(top, "a", "b", "c"), 300)
	moved := false
	r := treeRemover{dir: dir, top: "top", path: top, maxDepth: removeMaxDepth, afterBatch: func(stack []string) error {
		if len(stack) == 3 && !moved {
			moved = true
			if err := os.Rename(filepath.Join(top, "a"), filepath.Join(dir, "aside")); err != nil {
				t.Fatal(err)
			}
		}
		return nil
	}}
	err := r.remove()
	if !moved {
		t.Fatal("the walk never reached c")
	}
	if err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err=%v: a tree moved mid-walk reads as removed", err)
	}
	if r.live != 0 {
		t.Fatalf("%d directory descriptors left open", r.live)
	}
	// c was emptied through its descriptor but never removed: the walk
	// could not reach its parent again.
	if _, err := os.Lstat(filepath.Join(dir, "aside", "b", "c")); err != nil {
		t.Fatal(err)
	}
}

// A directory that goes between the listing and the walk's descent into
// it is looked for again, not taken for the end of the tree: the rest of
// top is still removed.
func TestRemoveAllBeneathChildVanishedBeforeDescent(t *testing.T) {
	dir := t.TempDir()
	top := filepath.Join(dir, "top")
	files(t, top, 300)
	files(t, filepath.Join(top, "x"), 3)
	files(t, filepath.Join(top, "y"), 3)
	var vanished string
	r := treeRemover{dir: dir, top: "top", path: top, maxDepth: removeMaxDepth, beforeOpen: func(stack []string, child string) {
		if vanished == "" && len(stack) == 0 {
			vanished = child
			if err := os.Rename(filepath.Join(top, child), filepath.Join(dir, "aside")); err != nil {
				t.Fatal(err)
			}
		}
	}}
	if err := r.remove(); err != nil {
		t.Fatalf("err=%v", err)
	}
	if vanished == "" {
		t.Fatal("the walk never descended")
	}
	if r.live != 0 {
		t.Fatalf("%d directory descriptors left open", r.live)
	}
	gone(t, top)
}

// hoistDepth is the reduced depth bound the hoist tests use; deep is a
// chain comfortably past it.
const hoistDepth, deep = 4, "a/b/c/d/e/f/g/h/i/j"

// Names already in top cannot stall a hoist. Here the 64 names the walk
// once used in turn (.carlos-removing-0 to -63) are planted, each holding a
// chain past the bound, beside one more chain: whichever the listing meets
// first, its hoist needs a name, and every retry of a predictable sequence
// would meet the same planted ones.
func TestRemoveAllBeneathHoistPastPlantedNames(t *testing.T) {
	dir := t.TempDir()
	top := filepath.Join(dir, "top")
	for i := range 64 {
		files(t, filepath.Join(top, fmt.Sprintf(".carlos-removing-%d", i), deep), 1)
	}
	files(t, filepath.Join(top, "d", deep), 1)
	lowNofile(t, 16)
	r := treeRemover{dir: dir, top: "top", path: top, maxDepth: hoistDepth}
	if err := r.remove(); err != nil {
		t.Fatal(err)
	}
	gone(t, top)
	if r.hoisted == 0 || r.live != 0 || r.peak > 3 {
		t.Fatalf("hoisted=%d live=%d peak=%d", r.hoisted, r.live, r.peak)
	}
}

// A hoist whose name is taken by the time it renames tries a fresh one;
// RENAME_NOREPLACE still replaces nothing. If every try collides the walk
// stops with an error that is not "no such file", having moved nothing
// over anything, and the next removal finishes.
func TestRemoveAllBeneathHoistCollisionRetries(t *testing.T) {
	collide := func(top string, n *int) func() string {
		return func() string {
			*n++
			name := fmt.Sprintf("taken-%d", *n)
			files(t, filepath.Join(top, name), 1)
			return name
		}
	}
	t.Run("once", func(t *testing.T) {
		dir := t.TempDir()
		top := filepath.Join(dir, "top")
		files(t, filepath.Join(top, "d", deep), 1)
		calls := 0
		taken := collide(top, &calls)
		r := treeRemover{dir: dir, top: "top", path: top, maxDepth: hoistDepth, hoistName: func() string {
			if calls == 0 {
				return taken()
			}
			calls++
			return fmt.Sprintf("fresh-%d", calls)
		}}
		if err := r.remove(); err != nil {
			t.Fatal(err)
		}
		gone(t, top)
		if r.hoisted == 0 || calls != r.hoisted+1 {
			t.Fatalf("hoisted=%d names=%d: the collision was not retried", r.hoisted, calls)
		}
	})
	t.Run("always", func(t *testing.T) {
		dir := t.TempDir()
		top := filepath.Join(dir, "top")
		files(t, filepath.Join(top, "d", deep), 1)
		calls := 0
		r := treeRemover{dir: dir, top: "top", path: top, maxDepth: hoistDepth, hoistName: collide(top, &calls)}
		err := r.remove()
		if !errors.Is(err, unix.EEXIST) || errors.Is(err, os.ErrNotExist) {
			t.Fatalf("err=%v", err)
		}
		if calls != removeHoistTries || r.live != 0 {
			t.Fatalf("names=%d live=%d", calls, r.live)
		}
		if _, err := os.Lstat(filepath.Join(top, "d", deep, "f0000")); err != nil {
			t.Fatal(err)
		}
		r = treeRemover{dir: dir, top: "top", path: top, maxDepth: hoistDepth}
		if err := r.remove(); err != nil {
			t.Fatal(err)
		}
		gone(t, top)
	})
}

// A walk stopped just after a hoist leaves the hoisted directory in top
// under its random name; the next walk removes it like any other entry.
func TestRemoveAllBeneathResumesAfterInterruptedHoist(t *testing.T) {
	dir := t.TempDir()
	top := filepath.Join(dir, "top")
	chain(t, dir, 30, "d")
	injected := errors.New("injected")
	r := &treeRemover{dir: dir, top: "top", path: top, maxDepth: hoistDepth}
	r.afterBatch = func([]string) error {
		if r.hoisted > 0 {
			return injected
		}
		return nil
	}
	if err := r.remove(); !errors.Is(err, injected) {
		t.Fatalf("err=%v", err)
	}
	left := 0
	for _, n := range entries(t, top) {
		if strings.HasPrefix(n, ".carlos-removing-") {
			left++
		}
	}
	if left == 0 || r.live != 0 {
		t.Fatalf("hoisted names left=%d live=%d", left, r.live)
	}
	r = &treeRemover{dir: dir, top: "top", path: top, maxDepth: hoistDepth}
	if err := r.remove(); err != nil {
		t.Fatal(err)
	}
	gone(t, top)
}

// dir itself going at the moment of a hoist (the walk must reopen it to
// reach top) is a tree moved mid-walk, not a tree already gone.
func TestRemoveAllBeneathParentGoneAtHoistIsNotGone(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "p")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	chain(t, dir, 30, "d")
	moved := false
	r := treeRemover{dir: dir, top: "top", path: filepath.Join(dir, "top"), maxDepth: hoistDepth, beforeHoist: func([]string, string) {
		if !moved {
			moved = true
			if err := os.Rename(dir, filepath.Join(base, "q")); err != nil {
				t.Fatal(err)
			}
		}
	}}
	err := r.remove()
	if !moved {
		t.Fatal("the walk never hoisted")
	}
	if err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err=%v: a parent gone at the hoist reads as removed", err)
	}
	if r.live != 0 {
		t.Fatalf("%d directory descriptors left open", r.live)
	}
	if _, err := os.Lstat(filepath.Join(base, "q", "top", "d")); err != nil {
		t.Fatal(err)
	}
}

// hoistBound makes every RemoveAllBeneath and removeAllAt walk in this
// test use the hoist tests' depth bound, and returns them.
func hoistBound(t *testing.T) *[]*treeRemover {
	t.Helper()
	var walks []*treeRemover
	configureRemover = func(r *treeRemover) {
		r.maxDepth = hoistDepth
		walks = append(walks, r)
	}
	t.Cleanup(func() { configureRemover = nil })
	return &walks
}

// The production entry points hoist too: RemoveAllBeneath by path, and
// removeAllAt from the descriptor PurgeProven holds.
func TestRemoveAllBeneathEntryPointsHoist(t *testing.T) {
	t.Run("RemoveAllBeneath", func(t *testing.T) {
		walks := hoistBound(t)
		dir := t.TempDir()
		chain(t, dir, 30, "d")
		if err := RemoveAllBeneath(dir, "top"); err != nil {
			t.Fatal(err)
		}
		gone(t, filepath.Join(dir, "top"))
		if len(*walks) != 1 || (*walks)[0].hoisted == 0 {
			t.Fatal("the walk never hoisted")
		}
	})
	t.Run("PurgeProven", func(t *testing.T) {
		walks := hoistBound(t)
		_, root, inst := purgeRig(t)
		chain(t, inst, 30, "d")
		files(t, filepath.Join(inst, "top", ".carlos-removing-0", deep), 1)
		if err := PurgeProven(root, "instances/abc", func(n string) bool { return n == "top" || seedish(n) }); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(entries(t, inst), ","); got != "uploads" {
			t.Fatalf("left %s", got)
		}
		hoisted := 0
		for _, w := range *walks {
			if !w.holdsDir {
				t.Fatal("PurgeProven walked by path")
			}
			hoisted += w.hoisted
		}
		if hoisted == 0 {
			t.Fatal("no walk hoisted")
		}
	})
}
