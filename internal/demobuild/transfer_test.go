//go:build linux

package demobuild

import (
	"bytes"
	"context"
	"debug/elf"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// arm64ELFOfSize is arm64ELF padded to n bytes, its one load segment
// covering the whole file.
func arm64ELFOfSize(n int) []byte {
	b := append(arm64ELF(), make([]byte, n-120)...)
	binary.LittleEndian.PutUint64(b[96:], uint64(n))
	binary.LittleEndian.PutUint64(b[104:], uint64(n))
	return b
}

func finishedBuild(t *testing.T, output []byte) (context.Context, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "out"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "out/app"), output, 0644); err != nil {
		t.Fatal(err)
	}
	i := &runInvocation{dir: dir, startWait: func(context.Context) error { return nil }, stop: func() error { return nil }}
	return context.WithValue(t.Context(), runContextKey{}, i), dir
}

// transferFree reports whether the one-at-a-time output turn is free now.
func transferFree(t *testing.T) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	out, err := AwaitOutputTransfer(ctx)
	if err != nil {
		return false
	}
	out.Release()
	return true
}

// Four builds that finish together read their outputs into memory one at a
// time: each waits until the previous output is released (after its
// response is written), and all four succeed.
func TestDemoBuildOutputTransferSerialises(t *testing.T) {
	type result struct {
		out BuildOutput
		err error
	}
	results := make(chan result, 4)
	for range 4 {
		ctx, dir := finishedBuild(t, arm64ELFOfSize(1<<20))
		go func() {
			out, err := Run(ctx, dir, testLock(t))
			results <- result{out, err}
		}()
	}
	for n := range 4 {
		var r result
		select {
		case r = <-results:
		case <-time.After(5 * time.Second):
			t.Fatalf("build %d never admitted to transfer", n)
		}
		if r.err != nil || len(r.out.Binary) != 1<<20 || !ValidDigest(r.out.SHA256) {
			t.Fatalf("build %d: len=%d err=%v", n, len(r.out.Binary), r.err)
		}
		select {
		case other := <-results:
			other.out.Release()
			t.Fatalf("a second output was admitted while build %d held its turn", n)
		case <-time.After(100 * time.Millisecond):
		}
		r.out.Release()
		r.out.Release() // idempotent
	}
	if !transferFree(t) {
		t.Fatal("turn still held after every release")
	}
}

// A refused output and a failed build return the turn themselves.
func TestDemoBuildOutputTransferReleasedOnFailure(t *testing.T) {
	ctx, dir := finishedBuild(t, []byte("not an executable"))
	if _, err := Run(ctx, dir, testLock(t)); err == nil {
		t.Fatal("accepted invalid output")
	}
	if !transferFree(t) {
		t.Fatal("refused output kept the turn")
	}
	ctx, dir = finishedBuild(t, arm64ELFOfSize(BinaryMaxBytes+1))
	if _, err := Run(ctx, dir, testLock(t)); err == nil {
		t.Fatal("accepted oversized output")
	}
	if !transferFree(t) {
		t.Fatal("oversized output kept the turn")
	}
	// Scratch cleanup failing after a good output discards the output and
	// must hand its turn back.
	w, j, key, src := workerFixture(t)
	w.run = func(ctx context.Context, _ string, _ Lock) (BuildOutput, error) {
		return AwaitOutputTransfer(ctx)
	}
	w.prepare = func(context.Context, string, Source) (func() error, error) {
		return func() error { return errors.New("cleanup") }, nil
	}
	wire, err := SignJob(key, j)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Build(t.Context(), wire, bytes.NewReader(src)); err == nil {
		t.Fatal("cleanup failure ignored")
	}
	if !transferFree(t) {
		t.Fatal("discarded output kept the turn")
	}
}

// The turn waits for the build's own deadline, no longer.
func TestDemoBuildOutputTransferWaitHonoursDeadline(t *testing.T) {
	held, err := AwaitOutputTransfer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	ctx, dir := finishedBuild(t, arm64ELF())
	ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if out, err := Run(ctx, dir, testLock(t)); err == nil || len(out.Binary) != 0 {
		t.Fatal("admitted a second output past its deadline")
	}
}

// sparseOutput is a finished build whose out/app is a valid 32 MiB
// executable written sparse, so the fixture costs no memory of its own.
func sparseOutput(t *testing.T) (context.Context, string) {
	t.Helper()
	ctx, dir := finishedBuild(t, arm64ELF())
	header := arm64ELF()
	binary.LittleEndian.PutUint64(header[96:], BinaryMaxBytes)
	binary.LittleEndian.PutUint64(header[104:], BinaryMaxBytes)
	f, err := os.Create(filepath.Join(dir, "out/app"))
	if err == nil {
		_, err = f.Write(header)
	}
	if err == nil {
		err = f.Truncate(BinaryMaxBytes)
	}
	if err == nil {
		err = f.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	return ctx, dir
}

// outputTransferHeapBudget is what output transfers may take the control
// service's Go heap to at its high water. One transfer holds about 118 MiB
// live at once: the raw output (32 MiB), its base64 encoding (~43 MiB) and
// the encoder's copy of it (~43 MiB). At GOGC=100 the collector lets the
// heap reach twice what was live at its last cycle, and one 43 MiB
// allocation can overshoot that, so the bound for transfers taken one at a
// time is about 2 x 118 + 43 = 279 MiB; measured on docs-t1 (amd64,
// go1.26.10) 181 to 277 MiB. Four admitted together measured 426 to 469
// MiB. 320 MiB keeps 40 MiB over the bound and fails the second case.
//
// It does not fit the base control unit's MemoryMax=256M (#1291), so the
// build worker's control service keeps its own 1 GiB cap with
// GOMEMLIMIT=768MiB (claimUnitContent; pinned by TestDemoBuildInstallation):
// about 700 MiB of room over this budget for the service's baseline.
const outputTransferHeapBudget = 320 << 20

// F3's heap high-water gate. Four builds finish together, each with a
// 32 MiB output, under the build worker's GOMEMLIMIT. Each goes through
// Run's read and validation and the control response's JSON encoding, as
// handleDemoBuild does, and gives its turn back after. The Go heap's
// sampled high water above the starting heap stays inside one transfer's
// budget. The authority for the cap remains the service cgroup's
// memory.peak on a demo box (plan slice 1.1); this test is what the
// branch can show without one. Process RSS is logged as a diagnostic.
func TestDemoBuildOutputTransferHeapHighWater(t *testing.T) {
	if testing.Short() {
		t.Skip("reads four 32 MiB outputs")
	}
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(768 << 20))
	type build struct {
		ctx context.Context
		dir string
	}
	var builds []build
	for range 4 {
		ctx, dir := sparseOutput(t)
		builds = append(builds, build{ctx, dir})
	}
	maxRSS := func() int64 {
		var ru syscall.Rusage
		_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
		return ru.Maxrss << 10
	}
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	base := m.HeapAlloc
	beforeRSS := maxRSS()
	var peak atomic.Uint64
	stop := make(chan struct{})
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		var m runtime.MemStats
		for {
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > peak.Load() {
				peak.Store(m.HeapAlloc)
			}
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	errs := make(chan error, len(builds))
	for _, b := range builds {
		go func() {
			out, err := Run(b.ctx, b.dir, testLock(t))
			defer out.Release()
			if err == nil && len(out.Binary) != BinaryMaxBytes {
				err = ErrBuild
			}
			if err == nil {
				err = json.NewEncoder(io.Discard).Encode(out)
			}
			errs <- err
		}()
	}
	for range builds {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	<-sampled
	grew := peak.Load() - min(base, peak.Load())
	t.Logf("heap high water %d MiB above a %d MiB start (budget %d MiB); maxrss %d -> %d MiB",
		grew>>20, base>>20, outputTransferHeapBudget>>20, beforeRSS>>20, maxRSS()>>20)
	if grew > outputTransferHeapBudget {
		t.Fatalf("four finished builds took the heap %d MiB above its start, past one transfer's %d MiB", grew>>20, outputTransferHeapBudget>>20)
	}
}

// shstrndxPanicELF is an AArch64 executable header whose section table
// makes debug/elf (Go 1.26.10, file.go:596) index past its sections: e_shnum
// 0 and e_shstrndx SHN_XINDEX send the parser to section 0, whose sh_size
// (0xff00 sections) and sh_link (string table 0xffff) it accepts without
// checking one against the other. The table itself is zeros.
func shstrndxPanicELF() []byte {
	const shoff, sections = 4096, 0xff00
	b := arm64ELFOfSize(shoff + sections*64)
	binary.LittleEndian.PutUint64(b[40:], shoff)  // e_shoff
	binary.LittleEndian.PutUint16(b[58:], 64)     // e_shentsize
	binary.LittleEndian.PutUint16(b[60:], 0)      // e_shnum: see section 0
	binary.LittleEndian.PutUint16(b[62:], 0xffff) // e_shstrndx: SHN_XINDEX
	binary.LittleEndian.PutUint64(b[shoff+32:], sections)
	binary.LittleEndian.PutUint32(b[shoff+40:], 0xffff)
	return b
}

// panicked runs f and returns what it panicked with, or nil.
func panicked(f func()) (p any) {
	defer func() { p = recover() }()
	f()
	return nil
}

// A hostile output that panics debug/elf (a real panic, from the build's
// own bytes) is a failed build like any other: Run answers ErrBuild and
// hands the turn back, and nothing unwinds into net/http to write a stack
// trace per anonymous build into root's log.
func TestDemoBuildOutputPanickingELFIsErrBuild(t *testing.T) {
	if panicked(func() { elf.NewFile(bytes.NewReader(shstrndxPanicELF())) }) == nil {
		t.Fatal("the fixture no longer panics debug/elf; this test needs another panic source")
	}
	if _, err := ValidateOutput(bytes.NewReader(shstrndxPanicELF())); !errors.Is(err, ErrBuild) {
		t.Fatalf("ValidateOutput: err=%v", err)
	}
	ctx, dir := finishedBuild(t, shstrndxPanicELF())
	var err error
	if p := panicked(func() {
		var out BuildOutput
		out, err = Run(ctx, dir, testLock(t))
		out.Release()
	}); p != nil {
		t.Fatalf("validation panicked out of Run: %v", p)
	}
	if !errors.Is(err, ErrBuild) {
		t.Fatalf("Run: err=%v", err)
	}
	if !transferFree(t) {
		t.Fatal("a refused output kept the output turn")
	}
}

// A panic in Worker.Build's scratch cleanup, after Run handed it an output
// holding the turn, must give the turn back, and a later output can take
// it. The worker is poisoned: its scratch was not proven removed.
func TestDemoBuildOutputTransferCleanupPanicReleases(t *testing.T) {
	w, j, key, src := workerFixture(t)
	bctx, bdir := finishedBuild(t, arm64ELF())
	i := bctx.Value(runContextKey{}).(*runInvocation)
	w.run = func(ctx context.Context, _ string, lock Lock) (BuildOutput, error) {
		return Run(context.WithValue(ctx, runContextKey{}, i), bdir, lock)
	}
	w.prepare = func(context.Context, string, Source) (func() error, error) {
		return func() error { panic("cleanup") }, nil
	}
	wire, err := SignJob(key, j)
	if err != nil {
		t.Fatal(err)
	}
	if p := panicked(func() { w.Build(t.Context(), wire, bytes.NewReader(src)) }); p != "cleanup" {
		t.Fatalf("panic=%v", p)
	}
	if !transferFree(t) {
		t.Fatal("a cleanup panic kept the output turn")
	}
	w.mu.Lock()
	poisoned := w.poisoned
	w.mu.Unlock()
	if !poisoned {
		t.Fatal("cleanup panicked and the worker was not poisoned")
	}
}
