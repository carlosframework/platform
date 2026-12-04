package host

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Fix round 2 of the release chain, finding 1 (Astra round 2): an admission
// that is cut off part way through writing the replay floor must leave the
// box able to admit the same pointer when it is asked again. With the stamp
// and the identity in two files written in turn, a cut between them left the
// new stamp beside the old identity, and every retry of the pointer just
// admitted was refused as a replay, before anything was staged.
//
// The box is on v2 and follows two promotes of it (no-ops, so each run
// writes only the floor and its result). The second admission is watched
// with inotify: every file root renames into its state directory, in order.
// Then, for every cut between those writes, the state directory is put back
// to how the first admission left it with only the writes before the cut
// on disk, and the request is answered again: it must be noted, never
// refused.
func TestApplyFloorWriteCutAnywhereStillAdmitsTheRetry(t *testing.T) {
	f := newApplyFixture(t, "stable", "v2")
	body := []byte("#!/bin/sh\necho carlos v2\n")
	ctx := context.Background()
	f.promote("v2", body, true)
	if err := f.a.Run(ctx, false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeNoted {
		t.Fatalf("first promote: %+v", r)
	}
	dir := systemRootDir(f.a.optDir)
	admitted := snapshotDir(t, dir)
	req := f.promote("v2", body, true)
	writes := watchRenames(t, dir, func() {
		if err := f.a.Run(ctx, false); err != nil {
			t.Fatal(err)
		}
	})
	if r := f.result(); r == nil || r.Outcome != systemOutcomeNoted || !r.PromotedAt.Equal(req.PromotedAt) {
		t.Fatalf("second promote: %+v", r)
	}
	final := snapshotDir(t, dir)
	// The floor's writes are every rename before the result's.
	var floor []string
	for _, name := range writes {
		if name == "result.json" {
			break
		}
		floor = append(floor, name)
	}
	if len(floor) == 0 {
		t.Fatalf("control: no floor write seen before the result (%v)", writes)
	}
	t.Logf("the admission's floor writes, in order: %v", floor)
	for cut := 0; cut < len(floor); cut++ {
		restoreDir(t, dir, admitted)
		for _, name := range floor[:cut] {
			if err := os.WriteFile(filepath.Join(dir, name), final[name], 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := writeJSONDurable(systemRequestPath(f.a.dataDir), req, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := f.a.Run(ctx, false); err != nil {
			t.Fatal(err)
		}
		r := f.result()
		if r == nil || r.Outcome != systemOutcomeNoted || !r.PromotedAt.Equal(req.PromotedAt) {
			t.Fatalf("cut after %v: the retry of the admitted pointer was answered %+v", floor[:cut], r)
		}
	}
}

// P1-1 (partly): a box upgraded from a release that kept only seen.json has
// a stamp and no identity. At that stamp it cannot tell the pointer it
// followed from a saved one signed in the same second, so it admits only a
// strictly later stamp there.
func TestApplyEqualStampWithNoRecordedPointerIsRefused(t *testing.T) {
	f := newApplyFixture(t, "stable", "v2")
	req := f.promote("v2", []byte("x"), true)
	if err := writeJSONDurable(filepath.Join(systemRootDir(f.a.optDir), "seen.json"), map[string]time.Time{"stable": req.PromotedAt}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeRefused || !strings.Contains(r.Reason, "replay") {
		t.Fatalf("result = %+v, want a replay refusal", r)
	}
}

func snapshotDir(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if !e.Type().IsRegular() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = b
	}
	return out
}

func restoreDir(t *testing.T, dir string, snap map[string][]byte) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.Type().IsRegular() {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, b := range snap {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// watchRenames runs fn and returns the names renamed into dir meanwhile, in
// the order the kernel reported them: the order the durable writes landed.
func watchRenames(t *testing.T, dir string, fn func()) []string {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if _, err := unix.InotifyAddWatch(fd, dir, unix.IN_MOVED_TO); err != nil {
		t.Fatal(err)
	}
	fn()
	var names []string
	buf := make([]byte, 64<<10)
	for {
		n, err := unix.Read(fd, buf)
		if err == unix.EAGAIN || n <= 0 {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		for off := 0; off+unix.SizeofInotifyEvent <= n; {
			ev := (*unix.InotifyEvent)(unsafe.Pointer(&buf[off]))
			name := buf[off+unix.SizeofInotifyEvent : off+unix.SizeofInotifyEvent+int(ev.Len)]
			names = append(names, strings.TrimRight(string(name), "\x00"))
			off += unix.SizeofInotifyEvent + int(ev.Len)
		}
	}
	return names
}
