package activator

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/registry"
)

// rawReport is one OnRawSecret call.
type rawReport struct {
	host  string
	seq   int64
	items []string
}

// rawRecorder is an OnRawSecret that keeps every call; safe for the
// sweep's workers.
type rawRecorder struct {
	mu   sync.Mutex
	seen []rawReport
}

func (r *rawRecorder) on(host string, seq int64, items []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, rawReport{host: host, seq: seq, items: append([]string(nil), items...)})
}

func (r *rawRecorder) calls() []rawReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]rawReport(nil), r.seen...)
}

// publishRawEnv is the shape a box on an older release commits over the
// host's manifest: the env as the raw EnvItem, every other item as it
// decoded it. It returns the committed sequence.
func publishRawEnv(t *testing.T, b *ExecBackend, rt registry.Route, env string) int64 {
	t.Helper()
	ctx := context.Background()
	old, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	if err := old.StagePlatform(ctx, hostfiles.EnvItem, []byte(env)); err != nil {
		t.Fatal(err)
	}
	seq, err := old.Commit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

// An HA host's manifest is sealed, then a box on an older release
// publishes the env raw over it. The next open of the host's publisher
// (the entry's openHostFiles, one GET) reports it once, with no request
// of its own; a second open of the same revision reports nothing more.
func TestARawItemAfterSealingIsReported(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	rec := &rawRecorder{}
	b.OnRawSecret = rec.on
	const env = "CARLOS_ADMIN_TOKEN=tok-5f2e9c\n"
	writeEnv(t, b, rt, env)
	f, err := b.openHostFiles(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.PublishPlatformNow(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadManifest(t, b, rt).Platform[hostfiles.CutoverItem]; !ok {
		t.Fatal("the sealed commit carries no cutover marker")
	}
	if got := rec.calls(); len(got) != 0 {
		t.Fatalf("a sealed manifest was reported: %+v", got)
	}
	seq := publishRawEnv(t, b, rt, env)

	counted := &escrowCountingStore{Store: b.FilesStore}
	b.FilesStore = counted
	if _, err := b.openHostFiles(ctx, rt); err != nil {
		t.Fatal(err)
	}
	got := rec.calls()
	if len(got) != 1 || got[0].host != rt.Host || got[0].seq != seq || !slices.Equal(got[0].items, []string{hostfiles.EnvItem}) {
		t.Fatalf("OnRawSecret calls %+v, want one for %s at %d with [host.env]", got, rt.Host, seq)
	}
	if g, p, o := counted.gets.Load(), counted.puts.Load(), counted.others.Load(); g != 1 || p != 0 || o != 0 {
		t.Fatalf("requests: %d gets, %d puts, %d others; want the open's one read only", g, p, o)
	}
	if _, err := b.openHostFiles(ctx, rt); err != nil {
		t.Fatal(err)
	}
	if got := rec.calls(); len(got) != 1 {
		t.Fatalf("the same revision was reported again: %+v", got)
	}
}

// A non-HA host's escrow is sealed, then a box on an older release
// publishes the env raw over it. The next sweep's commit meets that
// revision, reads it (the read it makes anyway, escrowReread), reports it
// once, and its commit drops the raw item. A later sweep reports nothing.
func TestARawItemInAnEscrowIsReported(t *testing.T) {
	ctx := context.Background()
	b, rt := escrowBackend(t, escrowHost)
	rec := &rawRecorder{}
	b.OnRawSecret = rec.on
	writeEnv(t, b, rt, envA)
	mustPublish(t, b, rt)
	seq := publishRawEnv(t, b, rt, envA)
	if got := rec.calls(); len(got) != 0 {
		t.Fatalf("reported before any read of the raw revision: %+v", got)
	}

	writeEnv(t, b, rt, envB)
	if rep := b.EscrowSweep(ctx, []registry.Route{rt}); rep.Published != 1 {
		t.Fatalf("sweep: %+v", rep)
	}
	got := rec.calls()
	if len(got) != 1 || got[0].host != rt.Host || got[0].seq != seq || !slices.Equal(got[0].items, []string{hostfiles.EnvItem}) {
		t.Fatalf("OnRawSecret calls %+v, want one for %s at %d with [host.env]", got, rt.Host, seq)
	}
	m := loadManifest(t, b, rt)
	if _, ok := m.Platform[hostfiles.EnvItem]; ok {
		t.Fatal("the sweep's commit kept the raw env item")
	}
	if items := hostfiles.RawAfterSealed(m); items != nil {
		t.Fatalf("after the sweep's commit: %q", items)
	}

	writeEnv(t, b, rt, envB+"MORE=1\n")
	if rep := b.EscrowSweep(ctx, []registry.Route{rt}); rep.Published != 1 {
		t.Fatalf("second sweep: %+v", rep)
	}
	if got := rec.calls(); len(got) != 1 {
		t.Fatalf("reported again after the raw item was dropped: %+v", got)
	}
}

// The sweep looks at every escrowed host's held baseline, with no
// request: a publisher holding a revision with a raw item after the
// cutover is reported, once, even for a host the sweep then publishes
// nothing for (its conflict marker refuses the publish), and the sweeps
// ask the store nothing at all.
func TestTheSweepReportsAHeldRawBaseline(t *testing.T) {
	ctx := context.Background()
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	mustPublish(t, b, rt)
	seq := publishRawEnv(t, b, rt, envA)
	// The host's publisher holds the raw revision, as one opened on it
	// would; nothing has looked at it yet.
	st := b.escrow.state(rt.Host)
	pub, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	b.escrow.with(func() { st.pub = pub })
	if err := b.writeEscrowConflict(rt.Host, []string{"CARLOS_ADMIN_TOKEN"}); err != nil {
		t.Fatal(err)
	}
	counted := &escrowCountingStore{Store: b.FilesStore}
	b.FilesStore = counted
	rec := &rawRecorder{}
	b.OnRawSecret = rec.on
	for range 2 {
		if rep := b.EscrowSweep(ctx, []registry.Route{rt}); rep.Published != 0 || !slices.Equal(rep.Failing, []string{rt.Host}) {
			t.Fatalf("sweep: %+v, want the host failing on its conflict", rep)
		}
	}
	got := rec.calls()
	if len(got) != 1 || got[0].seq != seq || !slices.Equal(got[0].items, []string{hostfiles.EnvItem}) {
		t.Fatalf("OnRawSecret calls %+v, want one at %d with [host.env]", got, seq)
	}
	if g, p, o := counted.gets.Load(), counted.puts.Load(), counted.others.Load(); g != 0 || p != 0 || o != 0 {
		t.Fatalf("the sweeps made requests: %d gets, %d puts, %d others", g, p, o)
	}
}

// Each raw revision is told once, whatever order it is seen in: a held
// baseline at R, then a read of R+1, then R again reports R and R+1 once
// each; sixteen concurrent observers of R+2 report it once.
func TestEachRawRevisionIsReportedOnce(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	rec := &rawRecorder{}
	b.OnRawSecret = rec.on
	writeEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=t1\n")
	f, err := b.openHostFiles(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.PublishPlatformNow(ctx); err != nil {
		t.Fatal(err)
	}
	openAt := func() *hostfiles.Publisher {
		p, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	r := publishRawEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=r\n")
	heldAtR := openAt()
	b.noteRawBaseline(rt.Host, heldAtR) // R
	r1 := publishRawEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=r1\n")
	if _, err := b.openHostFiles(ctx, rt); err != nil { // R+1, read anyway
		t.Fatal(err)
	}
	b.noteRawBaseline(rt.Host, heldAtR) // R again
	var seqs []int64
	for _, c := range rec.calls() {
		seqs = append(seqs, c.seq)
	}
	if !slices.Equal(seqs, []int64{r, r1}) {
		t.Fatalf("reports at revisions %v, want [%d %d] once each", seqs, r, r1)
	}

	r2 := publishRawEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=r2\n")
	var wg sync.WaitGroup
	for range 16 {
		p := openAt()
		wg.Add(1)
		goTracked(func() {
			defer wg.Done()
			b.noteRawBaseline(rt.Host, p)
		})
	}
	wg.Wait()
	n := 0
	for _, c := range rec.calls() {
		if c.seq == r2 {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("revision %d reported %d times by concurrent observers, want 1", r2, n)
	}
}

// A restore that fails still shows the detector the manifest it read: a
// raw revision whose app file's object is missing fails the restore and is
// reported, with no request beyond the restore's own.
func TestARawItemIsReportedWhenTheRestoreFails(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	writeEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=t1\n")
	f, err := b.openHostFiles(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.PublishPlatformNow(ctx); err != nil {
		t.Fatal(err)
	}
	// A box on an older release publishes an app file and the env raw.
	old, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Stage(ctx, "a.txt", []byte("app"), 0o600, false); err != nil {
		t.Fatal(err)
	}
	if err := old.StagePlatform(ctx, hostfiles.EnvItem, []byte("CARLOS_ADMIN_TOKEN=t1\n")); err != nil {
		t.Fatal(err)
	}
	seq, err := old.Commit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := loadManifest(t, b, rt)
	if err := b.FilesStore.Delete(ctx, m.Entries["a.txt"].Object); err != nil {
		t.Fatal(err)
	}
	clearLocal(t, b, rt)
	rec := &rawRecorder{}
	b.OnRawSecret = rec.on
	counted := &escrowCountingStore{Store: b.FilesStore}
	b.FilesStore = counted
	if err := b.restoreFilesClean(ctx, rt); err == nil {
		t.Fatal("the restore succeeded without the app file's object")
	}
	got := rec.calls()
	if len(got) != 1 || got[0].seq != seq || !slices.Equal(got[0].items, []string{hostfiles.EnvItem}) {
		t.Fatalf("OnRawSecret calls %+v, want one at %d with [host.env]", got, seq)
	}
	if g, p := counted.gets.Load(), counted.puts.Load(); g != 2 || p != 0 {
		t.Fatalf("requests: %d gets, %d puts; want the manifest and the missing object's read only", g, p)
	}
}
