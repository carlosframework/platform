package hostbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/hostguard"
)

type cleanupAuthority struct{ calls int }

func (a *cleanupAuthority) WithCleanup(_ context.Context, _ hostguard.FenceTarget, fn func() error) error {
	a.calls++
	return fn()
}

// rootParker uses descriptor-relative operations and link-before-remove. Link
// is the no-replace claim: an existing destination refuses without touching
// the source. Retirement directories are provisioned before the run.
type rootParker struct {
	root       *os.Root
	calls      int
	crashAfter int
}

func (p *rootParker) Park(_ context.Context, id string, a Artifact) error {
	p.calls++
	dst := filepath.Join("parked", id, a.Root, a.Name)
	src := filepath.Join(a.Root, a.Name)
	if err := p.root.Link(src, dst); err != nil {
		srcInfo, srcErr := p.root.Lstat(src)
		dstInfo, dstErr := p.root.Lstat(dst)
		if srcErr != nil || dstErr != nil || !os.SameFile(srcInfo, dstInfo) {
			return err
		}
	}
	if p.crashAfter == p.calls {
		return errors.New("crash after durable destination")
	}
	return p.root.Remove(src)
}

type rowRetirer struct {
	calls int
	rows  map[string]bool
}

func (r *rowRetirer) RetireRows(_ context.Context, owner string, a []Artifact) error {
	r.calls++
	for _, x := range a {
		key := string(x.Kind) + ":" + x.RowID
		if r.rows[key] != true {
			return errors.New("conditional row identity changed")
		}
		delete(r.rows, key)
	}
	return nil
}

func TestTypedRetirementJournalsBeforeEffectsAndRetriesWithoutTouchingSuccessor(t *testing.T) {
	rootPath := t.TempDir()
	mustMkdir(t, filepath.Join(rootPath, "data"))
	mustMkdir(t, filepath.Join(rootPath, "live"))
	mustMkdir(t, filepath.Join(rootPath, "parked", "ret-1", "data"))
	mustMkdir(t, filepath.Join(rootPath, "parked", "ret-1", "live"))
	mustWrite(t, filepath.Join(rootPath, "data", "app.db"), "old-db")
	mustWrite(t, filepath.Join(rootPath, "live", "app"), "old-link")
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	p := &rootParker{root: root, crashAfter: 1}
	rows := &rowRetirer{rows: map[string]bool{"route:route-7": true, "timer:timer-9": true}}
	auth := &cleanupAuthority{}
	acks := 0
	in := RetirementInventory{Host: "shop.example", Captured: hostguard.Captured{Incarnation: "inc", Stamp: 7}, Ownership: "install-7", Artifacts: []Artifact{{Kind: ArtifactPath, Root: "data", Name: "app.db", Owner: "install-7", Dev: 1, Ino: 1, Type: 1}, {Kind: ArtifactLiveLink, Root: "live", Name: "app", Owner: "install-7", Dev: 1, Ino: 2, Type: 1}, {Kind: ArtifactRoute, Root: "registry", Name: "shop.example", Owner: "install-7", RowID: "route-7"}, {Kind: ArtifactTimer, Root: "registry", Name: "shop.example/daily", Owner: "install-7", RowID: "timer-9"}}}
	j, err := NewRetirementJournal("ret-1", in)
	if err != nil {
		t.Fatal(err)
	}
	target := hostguard.FenceTarget{Host: in.Host, Incarnation: "inc", Stamp: 7}
	r := TypedRetirement{JournalDir: filepath.Join(rootPath, "journals"), Authority: auth, Filesystem: p, Rows: rows, Ack: func(context.Context, RetirementJournal) error { acks++; return nil }}
	if err := r.Run(context.Background(), target, j); err == nil {
		t.Fatal("first run survived injected crash")
	}
	if _, err := os.Stat(filepath.Join(rootPath, "journals", "ret-1.json")); err != nil {
		t.Fatalf("intent was not durable before effect: %v", err)
	}
	// Retry sees the no-replace destination. The parker accepts it only when it
	// is the same inode, removes the old source name, then continues the journal.
	p.crashAfter = 0
	if err := r.Run(context.Background(), target, j); err != nil {
		t.Fatal(err)
	}
	if acks != 1 || rows.calls != 1 {
		t.Fatalf("acks=%d row txns=%d", acks, rows.calls)
	}
	// A successor at the old path appears after completion. Ack retry performs
	// no filesystem or SQL effect and therefore preserves it.
	mustWrite(t, filepath.Join(rootPath, "data", "app.db"), "successor")
	calls := p.calls
	if err := r.Run(context.Background(), target, j); err != nil {
		t.Fatal(err)
	}
	if p.calls != calls || string(mustReadTyped(t, filepath.Join(rootPath, "data", "app.db"))) != "successor" {
		t.Fatal("completed retry touched successor")
	}
}

func TestTypedRetirementRefusesIncompleteOrUntypedInventory(t *testing.T) {
	bad := RetirementInventory{Host: "shop.example", Captured: hostguard.Captured{Incarnation: "inc", Stamp: 1}, Ownership: "own", Artifacts: []Artifact{{Kind: ArtifactRoute, Root: "registry", Name: "shop.example", Owner: "own"}}}
	if _, err := NewRetirementJournal("r", bad); !errors.Is(err, ErrTypedInventory) {
		t.Fatalf("error=%v", err)
	}
}

func TestTypedRetirementRejectsForgedCallerProgress(t *testing.T) {
	dir := t.TempDir()
	in := RetirementInventory{Host: "shop.example", Captured: hostguard.Captured{Incarnation: "inc", Stamp: 1}, Ownership: "own", Artifacts: []Artifact{{Kind: ArtifactPath, Root: "data", Name: "db", Owner: "own", Dev: 1, Ino: 2, Type: 3}}}
	canonical, err := NewRetirementJournal("ret", in)
	if err != nil {
		t.Fatal(err)
	}
	acks := 0
	r := TypedRetirement{JournalDir: dir, Authority: &cleanupAuthority{}, Filesystem: &rootParker{}, Rows: &rowRetirer{}, Ack: func(context.Context, RetirementJournal) error { acks++; return nil }}
	for name, forged := range map[string]RetirementJournal{"complete": canonical, "empty-steps": canonical, "done": canonical} {
		switch name {
		case "complete":
			forged.Complete = true
			for i := range forged.Steps {
				forged.Steps[i].Done = true
			}
		case "empty-steps":
			forged.Steps = nil
		case "done":
			forged.Steps[0].Done = true
		}
		if err := r.Run(context.Background(), hostguard.FenceTarget{Host: in.Host, Incarnation: "inc", Stamp: 1}, forged); !errors.Is(err, ErrTypedJournal) {
			t.Fatalf("%s error=%v", name, err)
		}
	}
	if acks != 0 {
		t.Fatalf("forged progress acked %d times", acks)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("forgery poisoned journal dir: entries=%v err=%v", entries, err)
	}
}

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
}
func mustWrite(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}
func mustReadTyped(t *testing.T, p string) []byte {
	t.Helper()
	b, e := os.ReadFile(p)
	if e != nil {
		t.Fatal(e)
	}
	return b
}
