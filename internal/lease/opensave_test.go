package lease

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// useOpenSaveDir turns the marks on, as the agent does on a managed box.
func useOpenSaveDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := SetOpenSaveDir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { openSaveDir.set("") })
	return dir
}

func (g *gapRig) wantOpen(when string, want bool) {
	g.t.Helper()
	open, on, err := OpenSaves()
	if err != nil || !on {
		g.t.Fatalf("%s: OpenSaves: on %v, %v", when, on, err)
	}
	if want && (len(open) != 1 || open[0].DBPath != g.path || open[0].Since.IsZero()) || !want && len(open) != 0 {
		g.t.Fatalf("%s: open saves %+v, want open %v", when, open, want)
	}
}

// settled waits until the database was written long enough ago for a new
// write to show (changeTick). Off linux nothing ever shows.
func (g *gapRig) settled() {
	g.t.Helper()
	if runtime.GOOS != "linux" {
		return
	}
	late := time.After(30 * time.Second)
	for {
		if _, ok := filesNow(g.path); ok {
			return
		}
		select {
		case <-late:
			g.t.Fatal("the database never settled")
		case <-time.After(changeTick / 5):
		}
	}
}

// A database is marked before anything can write it and until a close has
// proven its last changes uploaded (#457).
func TestOpenSaveFromTheStartToTheProvenClose(t *testing.T) {
	g := newGapRig(t)
	useOpenSaveDir(t)
	g.wantOpen("before", false)
	h := g.held(nil)
	if _, err := ProtectStart(g.path); err != nil {
		t.Fatal(err)
	}
	g.wantOpen("protected", true)
	r, err := h.Replicate(context.Background(), g.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	g.wantOpen("replicating", true)
	if err := r.CloseProven(context.Background()); err != nil {
		t.Fatal(err)
	}
	g.wantOpen("closed", false)
	g.wake("a start with no ProtectStart")
	g.wantOpen("closed again", false)
}

// A crash, or a lease lost with the last upload failing, leaves the mark for
// the next agent to read. A later wake here that closes cleanly clears it.
func TestOpenSaveOutlivesAnAbandonedReplica(t *testing.T) {
	g := newGapRig(t)
	useOpenSaveDir(t)
	r, err := g.held(nil).Replicate(context.Background(), g.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	r.Abandon(context.Background())
	g.wantOpen("abandoned", true)
	first, _, _ := OpenSaves()
	if _, err := ProtectStart(g.path); err != nil {
		t.Fatal(err)
	}
	ReleaseStart(g.path)
	if again, _, _ := OpenSaves(); len(again) != 1 || !again[0].Since.Equal(first[0].Since) {
		t.Fatalf("a wake that did nothing changed the mark: %+v, was %+v", again, first)
	}
	g.backend = &lockStore{} // the abandoned lock has expired
	g.wake("a clean wake")
	g.wantOpen("after a clean wake", false)
}

// A final sync that fails proves nothing, whatever the teardown answers.
func TestOpenSaveStaysOverAFailedFinalSync(t *testing.T) {
	g := newGapRig(t)
	useOpenSaveDir(t)
	r, err := g.held(nil).Replicate(context.Background(), g.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	LoseLeaseForTest(r, ErrLost)
	_ = r.Close(context.Background())
	g.wantOpen("closed over a lost lease", true)
}

// A start given back before anything wrote leaves no mark; one whose process
// wrote before replication began does.
func TestOpenSaveOfAStartGivenBack(t *testing.T) {
	for _, write := range []bool{false, true} {
		g := newGapRig(t)
		useOpenSaveDir(t)
		g.settled()
		p, err := ProtectStart(g.path)
		if err != nil {
			t.Fatal(err)
		}
		if write {
			app := openWakeApp(t, g.path)
			wakeExec(t, app, `INSERT INTO t (body) VALUES ('a migration at boot')`)
			app.Close()
		}
		p.Drop()
		// Off linux a changed file cannot be told, so the mark stays.
		g.wantOpen("given back", write || runtime.GOOS != "linux")
	}
}

// A write that leaves the size and the modification time as they were is
// still a write.
func TestOpenSaveOfAHiddenWrite(t *testing.T) {
	g := newGapRig(t)
	useOpenSaveDir(t)
	g.settled()
	fi, err := os.Stat(g.path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := ProtectStart(g.path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(g.path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{0xff}, fi.Size()-1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := os.Chtimes(g.path, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	g.settled() // or the mark stays for being asked too soon
	p.Drop()
	g.wantOpen("given back", true)
}

// The marks' directory cannot be made when the agent starts: nothing starts
// unmarked, and starts work again once it can be.
func TestOpenSaveDirThatCannotBeMade(t *testing.T) {
	g := newGapRig(t)
	t.Cleanup(SetOpenSaveDirForTest(""))
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SetOpenSaveDir(filepath.Join(blocked, "marks")); err == nil {
		t.Fatal("no error")
	}
	if _, err := ProtectStart(g.path); err == nil {
		t.Fatal("ProtectStart went on with no mark")
	}
	if _, _, err := OpenSaves(); err == nil {
		t.Fatal("no marks was read as none open")
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if _, err := ProtectStart(g.path); err != nil {
		t.Fatal(err)
	}
	defer ReleaseStart(g.path)
	g.wantOpen("protected", true)
}

// A database made by the start counts as a write.
func TestOpenSaveOfADatabaseMadeByTheStart(t *testing.T) {
	useContinuityDir(t)
	useOpenSaveDir(t)
	path := filepath.Join(t.TempDir(), "new.db")
	p, err := ProtectStart(path)
	if err != nil {
		t.Fatal(err)
	}
	seedDB(t, path)
	p.Drop()
	if open, _, err := OpenSaves(); err != nil || len(open) != 1 {
		t.Fatalf("open saves %+v, %v", open, err)
	}
}

// A mark that cannot be written stops the start, and one that cannot be read
// is an error, never "none".
func TestOpenSaveFailuresAreNotSilence(t *testing.T) {
	g := newGapRig(t)
	dir := useOpenSaveDir(t)
	if err := os.WriteFile(filepath.Join(dir, "torn.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := OpenSaves(); err == nil {
		t.Fatal("a mark that does not parse was passed over")
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	openSaveDir.set(filepath.Join(dir, "file"))
	if _, err := ProtectStart(g.path); err == nil {
		t.Fatal("ProtectStart went on with no mark")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if r, err := g.held(nil).Replicate(ctx, g.path, 0); err == nil {
		_ = r.Close(ctx)
		t.Fatal("Replicate went on with no mark")
	}
	if _, _, err := OpenSaves(); err == nil {
		t.Fatal("a directory that is none was read")
	}
}

// Off, as on every box that is not managed, nothing is written or known.
func TestOpenSavesOff(t *testing.T) {
	g := newGapRig(t)
	if _, err := ProtectStart(g.path); err != nil {
		t.Fatal(err)
	}
	defer ReleaseStart(g.path)
	if open, on, err := OpenSaves(); on || err != nil || len(open) != 0 {
		t.Fatalf("off: %v %v %v", open, on, err)
	}
}
