//go:build unix

package activator

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Round 2 of the H2 flat-tier review (Astra P1-1): the flat ensure read was
// a plain os.ReadFile under adminTokenMu, so a FIFO a tenant planted at its
// own <host>.env parked the read with the process-wide mutex held, and
// every other host's mint (the scheduler's ticks, flat wakes) queued behind
// it. The read is refused at once now, and the mutex is free for the next
// host.
func TestEnsureAdminTokenRefusesAFIFOWithoutHoldingTheMutex(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "f.example.com.env")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	t.Cleanup(func() {
		if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
	})
	done := make(chan error, 2)
	go func() { done <- EnsureAdminToken(fifo) }()
	go func() { done <- EnsureAdminToken(filepath.Join(dir, "g.example.com.env")) }()
	var errs []error
	for len(errs) < 2 {
		select {
		case err := <-done:
			errs = append(errs, err)
		case <-time.After(3 * time.Second):
			t.Fatalf("EnsureAdminToken blocked for 3s with a FIFO at %s (answered %d of 2)", fifo, len(errs))
		}
	}
	if errs[0] == nil && errs[1] == nil {
		t.Fatal("a FIFO at the env file was accepted")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "g.example.com.env"))
	if err != nil || len(parseEnvBytes(raw)["CARLOS_ADMIN_TOKEN"]) != 64 {
		t.Fatalf("the other host was not minted: %q, %v", raw, err)
	}
}

// The append half: a symlink at a flat env file is refused, never written
// through, and the link's target is left as it was.
func TestEnsureAdminTokenNeverAppendsThroughASymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "someone-elses-file")
	if err := os.WriteFile(target, []byte("A=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "h.env")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := EnsureAdminToken(link); err == nil {
		t.Fatal("EnsureAdminToken accepted a symlinked env file")
	}
	if raw, _ := os.ReadFile(target); string(raw) != "A=1\n" {
		t.Fatalf("the link's target was written: %q", raw)
	}
}

// Fable R2 P2: with a token already present and the file looser than 0600,
// the tightening must act on the file that was read, never on whatever the
// name points at by then. A tenant that swaps its env file for a link
// between the read and the chmod must not get the agent to chmod the link's
// target (another tenant's file, or /data/instances itself).
func TestEnsureAdminTokenTightensTheFileItReadNotTheName(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("V=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "h.env")
	if err := os.WriteFile(p, []byte("CARLOS_ADMIN_TOKEN="+strings.Repeat("ab", 32)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	swapped := false
	var swapErr error
	setKnob(t, &adminTokenBeforeChmod, func(path string) {
		swapped = true
		swapErr = errors.Join(os.Remove(path), os.Symlink(victim, path))
	})
	if err := EnsureAdminToken(p); err != nil {
		t.Fatalf("EnsureAdminToken with a token present = %v, want nil (the swap must not turn into a refusal that hides the chmod)", err)
	}
	if !swapped || swapErr != nil {
		t.Fatalf("the swap between the read and the chmod did not happen (ran %v, %v): the witness proves nothing", swapped, swapErr)
	}
	if fi, err := os.Lstat(p); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("after the swap the env file name is %v, %v; want the planted link", fi, err)
	}
	if st, err := os.Stat(victim); err != nil || st.Mode().Perm() != 0o644 {
		t.Fatalf("victim mode = %v, %v; want the untouched 0644: the chmod followed a link swapped in after the read", st.Mode().Perm(), err)
	}
}
