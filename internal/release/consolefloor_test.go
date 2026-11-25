package release

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeBinary(t *testing.T, body []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "console")
	if err := os.WriteFile(p, body, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// The floor (spec 2026-11-25-store-write-credential-design.md §10): once a
// deployment has had a writer, an adopting box refuses a console build
// without the capability marker, and admits one with it.
func TestConsoleStoreWritersFloor(t *testing.T) {
	ctx := context.Background()
	s := NewDirStore(t.TempDir())
	// The marker straddles the scanner's buffer boundary, which a naive
	// chunked search would miss.
	pad := bytes.Repeat([]byte{0}, consoleFloorScanChunk-7)
	aware := writeBinary(t, append(append(pad, ConsoleStoreWritersCapability...), 0))
	old := writeBinary(t, append(pad, "carlos-console-capability:other"...))

	// No floor yet: everything is admitted.
	for _, p := range []string{aware, old} {
		if why, err := consoleFloorRefusal(ctx, s, p, ConsoleProgram); err != nil || why != "" {
			t.Fatalf("no floor: %q, %v", why, err)
		}
	}
	if err := PutConsoleStoreWritersFloor(ctx, s, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Written once; a second write keeps the first.
	first, _, _ := s.Get(ctx, ConsoleStoreWritersFloorKey)
	if err := PutConsoleStoreWritersFloor(ctx, s, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if again, _, _ := s.Get(ctx, ConsoleStoreWritersFloorKey); !bytes.Equal(first, again) {
		t.Fatal("a second floor write replaced the first")
	}

	if why, err := consoleFloorRefusal(ctx, s, aware, ConsoleProgram); err != nil || why != "" {
		t.Fatalf("writer-aware console refused: %q, %v", why, err)
	}
	why, err := consoleFloorRefusal(ctx, s, old, ConsoleProgram)
	if err != nil || !strings.Contains(why, "predates write credentials") {
		t.Fatalf("pre-floor console: %q, %v", why, err)
	}
	// Any other program is none of this gate's business.
	if why, err := consoleFloorRefusal(ctx, s, old, "github.com/example/shop"); err != nil || why != "" {
		t.Fatalf("another program: %q, %v", why, err)
	}
	// A console build that cannot be read is refused for this pass.
	if _, err := consoleFloorRefusal(ctx, s, filepath.Join(t.TempDir(), "missing"), ConsoleProgram); err == nil {
		t.Fatal("an unreadable console build was admitted")
	}
}

// A floor read that fails refuses for this pass rather than admitting.
func TestConsoleStoreWritersFloorReadFailureRefuses(t *testing.T) {
	ctx := context.Background()
	p := writeBinary(t, []byte("no marker"))
	if _, err := consoleFloorRefusal(ctx, floorReadFailStore{NewDirStore(t.TempDir())}, p, ConsoleProgram); err == nil {
		t.Fatal("a failed floor read admitted a console build")
	}
}

type floorReadFailStore struct{ Store }

func (floorReadFailStore) List(context.Context, string) ([]string, error) {
	return nil, os.ErrDeadlineExceeded
}

// floorNoBodyStore fails the test if the floor's body is ever read: any
// region host can write that object, so root must not load it (Astra code
// round 1). Its ListPage is the DirStore's, and look-alike keys beside the
// floor do not change the answer.
type floorNoBodyStore struct {
	*DirStore
	t *testing.T
}

func (f floorNoBodyStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == ConsoleStoreWritersFloorKey {
		f.t.Fatal("the floor's body was read")
	}
	return f.DirStore.Get(ctx, key)
}

func TestConsoleStoreWritersFloorNeverReadsTheBody(t *testing.T) {
	ctx := context.Background()
	ds := NewDirStore(t.TempDir())
	s := floorNoBodyStore{ds, t}
	p := writeBinary(t, []byte("no marker"))
	// Look-alikes only: no floor.
	for _, k := range []string{ConsoleStoreWritersFloorKey + "x", ConsoleStoreWritersFloorKey + ".bak"} {
		if _, err := ds.Put(ctx, k, []byte("{}"), ""); err != nil {
			t.Fatal(err)
		}
	}
	if why, err := consoleFloorRefusal(ctx, s, p, ConsoleProgram); err != nil || why != "" {
		t.Fatalf("look-alike keys made a floor: %q, %v", why, err)
	}
	// A large floor is judged by its key alone.
	if _, err := ds.Put(ctx, ConsoleStoreWritersFloorKey, bytes.Repeat([]byte("x"), 8<<20), ""); err != nil {
		t.Fatal(err)
	}
	if why, err := consoleFloorRefusal(ctx, s, p, ConsoleProgram); err != nil || why == "" {
		t.Fatalf("a floor was not seen: %q, %v", why, err)
	}
}

// The floor at the adopting box: with the floor recorded, a pass refuses to
// point a console route at a console build without the marker, restarts
// nothing, and adopts the next build that carries it.
func TestBoxRefusesAPreFloorConsole(t *testing.T) {
	host := "console.example.com"
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt, bake := t.TempDir(), t.TempDir()
	reg := testRegistry(t)
	plain := tinyProgram(t, ConsoleProgram)
	aware := append(plain[:len(plain):len(plain)], ConsoleStoreWritersCapability...)
	shipRelease(t, s, "bab", "console", "aware1", adoptPlatform, aware)
	shipRelease(t, s, "bab", "console", "old", adoptPlatform, plain)
	aware2 := append(aware[:len(aware):len(aware)], 0)
	shipRelease(t, s, "bab", "console", "aware2", adoptPlatform, aware2)
	if err := StageArtifact(opt, "bab", "aware1", "console", aware); err != nil {
		t.Fatal(err)
	}
	addRoute(t, reg, host, "console", "canary/x", false)
	if err := PointLive(opt, host, "bab", "aware1", "console"); err != nil {
		t.Fatal(err)
	}
	if err := PutConsoleStoreWritersFloor(ctx, s, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := Promote(ctx, s, priv, "bab", "console", "canary/x", "old"); err != nil {
		t.Fatal(err)
	}
	restarted := 0
	restart := func(string) error { restarted++; return nil }
	var out bytes.Buffer
	withCapturedStdout(t, &out, func() {
		if err := Pass(ctx, reg, s, pub, opt, restart, BakeDir(bake)); err != nil {
			t.Fatalf("Pass: %v", err)
		}
	})
	if v, _ := LiveVersion(opt, host); v != "aware1" {
		t.Fatalf("live = %q after a rollback to a pre-floor console, want aware1", v)
	}
	if restarted != 0 || !strings.Contains(out.String(), "old: this console build predates write credentials") ||
		!strings.Contains(out.String(), "not pointed live, will retry") {
		t.Fatalf("restarted %d, printed %q", restarted, out.String())
	}
	if err := Promote(ctx, s, priv, "bab", "console", "canary/x", "aware2"); err != nil {
		t.Fatal(err)
	}
	if err := Pass(ctx, reg, s, pub, opt, restart, BakeDir(bake)); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if v, _ := LiveVersion(opt, host); v != "aware2" {
		t.Fatalf("live = %q, want the writer-aware aware2", v)
	}
}
