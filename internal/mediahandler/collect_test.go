//go:build linux

package mediahandler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/media"
)

// collectBound is the media file's bound in these tests (the payload's
// output limit), so one byte over it is a small sparse file.
const collectBound = 64 << 10

// writeGoodOutputs writes each of names, a regular file of random bytes
// within its bound, under dir, and answers their contents.
func writeGoodOutputs(t *testing.T, dir string, names []string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for i, name := range names {
		data := randomBytes(t, 1000+i*100)
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
		out[name] = data
	}
	return out
}

// openFDs is how many descriptors the process has open.
func openFDs(t *testing.T) int {
	t.Helper()
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(ents)
}

// hostile makes dir/name hostile in one way; bound is name's bound.
// why is collect's reason for it: each kind is caught by its own check,
// so removing that check changes the reason even where a later one
// still refuses.
type hostile struct {
	name, why string
	make      func(t *testing.T, dir, name string, bound int64)
}

var hostiles = []hostile{
	{"symlink to /etc/passwd", "a symlink", func(t *testing.T, dir, name string, _ int64) {
		replace(t, dir, name, func(path string) error { return os.Symlink("/etc/passwd", path) })
	}},
	{"symlink to a sibling", "a symlink", func(t *testing.T, dir, name string, _ int64) {
		if err := os.WriteFile(filepath.Join(dir, "sibling"), []byte("sibling"), 0o600); err != nil {
			t.Fatal(err)
		}
		replace(t, dir, name, func(path string) error { return os.Symlink("sibling", path) })
	}},
	{"hard link", "has 2 links", func(t *testing.T, dir, name string, _ int64) {
		if err := os.Link(filepath.Join(dir, name), filepath.Join(dir, "second-name")); err != nil {
			t.Fatal(err)
		}
	}},
	{"FIFO", "not a regular file", func(t *testing.T, dir, name string, _ int64) {
		replace(t, dir, name, func(path string) error { return unix.Mkfifo(path, 0o600) })
	}},
	{"directory", "not a regular file", func(t *testing.T, dir, name string, _ int64) {
		replace(t, dir, name, func(path string) error { return os.Mkdir(path, 0o700) })
	}},
	{"socket", "not a regular file", func(t *testing.T, dir, name string, _ int64) {
		// A relative name: a sandbox's TMPDIR can make the absolute path
		// longer than a socket address holds (preflight F34).
		t.Chdir(dir)
		replace(t, dir, name, func(string) error {
			l, err := net.Listen("unix", name)
			if err == nil {
				t.Cleanup(func() { l.Close() })
			}
			return err
		})
	}},
	{"empty file", "empty", func(t *testing.T, dir, name string, _ int64) {
		replace(t, dir, name, func(path string) error { return os.WriteFile(path, nil, 0o600) })
	}},
	{"one byte over its bound", "", func(t *testing.T, dir, name string, bound int64) {
		if err := os.Truncate(filepath.Join(dir, name), bound+1); err != nil {
			t.Fatal(err)
		}
	}},
	{"missing", "cannot be read: no such file or directory", func(t *testing.T, dir, name string, _ int64) {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}},
}

// replace removes dir/name and makes something else there.
func replace(t *testing.T, dir, name string, make func(path string) error) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := make(path); err != nil {
		t.Fatal(err)
	}
}

// TestCollectRefusesHostileOutputs: under each expected name of each
// preset in turn, a symlink (out of the scratch, or to a sibling), a
// hard link, a FIFO, a directory, a socket, an empty file, a file one
// byte over its bound, or nothing: collect refuses it, engine_failed
// (output_too_large for an oversized video.mp4 or audio.mp4), naming
// it; leaves no descriptor open; never opens a name after it; and,
// through deliver, the store receives no request at all.
func TestCollectRefusesHostileOutputs(t *testing.T) {
	h := newHarness(t) // one server for every case: none may reach it
	t.Cleanup(func() { collectBetween = nil })
	for _, preset := range []string{media.PresetVideo720p, media.PresetAudioAAC} {
		p := h.s.payload(t, preset, nil, mib)
		p.Limits.OutputBytes = collectBound
		bounds := outputBounds(p)
		names := media.OutputNames(preset)
		for i, name := range names {
			for _, k := range hostiles {
				t.Run(preset+"/"+name+"/"+k.name, func(t *testing.T) {
					cfg := h.cfg.withDefaults()
					cfg.Scratch = t.TempDir()
					if err := prepareScratch(cfg.Scratch); err != nil {
						t.Fatal(err)
					}
					out := filepath.Join(cfg.Scratch, "out")
					writeGoodOutputs(t, out, names)
					k.make(t, out, name, bounds[name])
					want := media.CodeEngineFailed
					if k.name == "one byte over its bound" && mediaOutput(name) {
						want = media.CodeOutputTooLarge
					}

					var opened []string
					collectBetween = func(n string) { opened = append(opened, n) }
					before := openFDs(t)
					cs, err := collect(out, names, bounds)
					after := openFDs(t)
					collectBetween = nil
					if cs != nil || codeOf(err) != want {
						t.Fatalf("collect = %d files, %s; want %s", len(cs), codeOf(err), want)
					}
					why := k.why
					if k.name == "one byte over its bound" {
						why = fmt.Sprintf("over its %d-byte bound", bounds[name])
					}
					if want := "output " + name + " refused: " + why; err.Error() != want {
						t.Fatalf("collect's refusal %q, want exactly %q", err, want)
					}
					if after != before {
						t.Fatalf("%d descriptors open after the refusal, %d before", after, before)
					}
					for _, n := range opened {
						if slices.Index(names, n) > i {
							t.Fatalf("collect opened %s, after the refused %s", n, name)
						}
					}

					f, _ := parseProbe(fixture(t, "ok-av"), media.PresetVideo720p)
					if _, err := deliver(context.Background(), cfg, p, f); codeOf(err) != want {
						t.Fatalf("deliver = %s, want %s", codeOf(err), want)
					}
					if rs := h.s.Requests(); len(rs) != 0 {
						t.Fatalf("the store received %d requests", len(rs))
					}
				})
			}
		}
	}
}

// TestCollectAcceptsRegularFiles: regular files of one link, 1 byte or
// exactly their bound, are answered in order, open read-only, with
// their sizes; each reads its own bytes from the descriptor, even after
// its path is given to another file.
func TestCollectAcceptsRegularFiles(t *testing.T) {
	dir := t.TempDir()
	names := media.OutputNames(media.PresetVideo720p)
	p := media.Payload{Limits: media.JobLimits{OutputBytes: collectBound}}
	want := writeGoodOutputs(t, dir, names)
	want["video.mp4"] = randomBytes(t, collectBound) // at its bound
	want["poster.jpg"] = []byte{0xff}                // one byte
	for _, n := range []string{"video.mp4", "poster.jpg"} {
		if err := os.WriteFile(filepath.Join(dir, n), want[n], 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cs, err := collect(dir, names, outputBounds(p))
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	defer closeCollected(cs)
	if len(cs) != 3 {
		t.Fatalf("%d files, want 3", len(cs))
	}
	// Every path now names other bytes.
	for _, n := range names {
		tmp := filepath.Join(dir, "new")
		if err := os.WriteFile(tmp, []byte("replaced"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(dir, n)); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range cs {
		if c.Name != names[i] || c.Size != int64(len(want[c.Name])) {
			t.Fatalf("file %d: %s of %d bytes", i, c.Name, c.Size)
		}
		got, err := io.ReadAll(io.NewSectionReader(c.File, 0, c.Size))
		if err != nil || !bytes.Equal(got, want[c.Name]) {
			t.Fatalf("%s: read %d bytes, %v", c.Name, len(got), err)
		}
		if _, err := c.File.Write([]byte("x")); err == nil {
			t.Fatalf("%s is open for writing", c.Name)
		}
	}
}

// TestCollectRefusesASwapAfterTheLstat: what is opened must be what the
// Lstat checked. Swapped in between (collectBetween): a symlink to a
// regular sibling inside the directory (os.Root follows it even with
// O_NOFOLLOW; the inode check refuses it), another regular file (the
// inode check), or a FIFO (opened without blocking, O_NONBLOCK, then
// refused as not regular). Each fails if its guard is removed; the FIFO
// case by blocking, which the 10 s bound turns into a failure.
func TestCollectRefusesASwapAfterTheLstat(t *testing.T) {
	t.Cleanup(func() { collectBetween = nil })
	names := media.OutputNames(media.PresetAudioAAC)
	bounds := outputBounds(media.Payload{})
	for _, c := range []struct {
		name string
		swap func(dir, path string) error
		why  string
	}{
		{"symlink to a sibling", func(dir, path string) error {
			if err := os.WriteFile(filepath.Join(dir, "sibling"), []byte("sibling"), 0o600); err != nil {
				return err
			}
			if err := os.Remove(path); err != nil {
				return err
			}
			return os.Symlink("sibling", path)
		}, "not the file checked before the open"},
		{"another file", func(dir, path string) error {
			tmp := filepath.Join(dir, "other")
			if err := os.WriteFile(tmp, []byte("other"), 0o600); err != nil {
				return err
			}
			return os.Rename(tmp, path)
		}, "not the file checked before the open"},
		{"FIFO", func(dir, path string) error {
			if err := os.Remove(path); err != nil {
				return err
			}
			return unix.Mkfifo(path, 0o600)
		}, "not a regular file when opened"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			writeGoodOutputs(t, dir, names)
			var swapErr error
			collectBetween = func(n string) {
				if n == "audio.m3u8" {
					swapErr = c.swap(dir, filepath.Join(dir, n))
				}
			}
			done := make(chan error, 1)
			go func() {
				cs, err := collect(dir, names, bounds)
				closeCollected(cs)
				done <- err
			}()
			var err error
			select {
			case err = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("collect blocked")
			}
			collectBetween = nil
			if swapErr != nil {
				t.Fatal(swapErr)
			}
			if codeOf(err) != media.CodeEngineFailed || err.Error() != "output audio.m3u8 refused: "+c.why {
				t.Fatalf("collect = %v, want audio.m3u8 refused: %s", err, c.why)
			}
		})
	}
}

// TestCollectNeedsItsDirectory: an output directory that is a symlink
// (to a directory of good outputs), or absent, is refused before
// anything in it is opened.
func TestCollectNeedsItsDirectory(t *testing.T) {
	names := media.OutputNames(media.PresetVideo720p)
	bounds := outputBounds(media.Payload{})
	if _, err := collect(filepath.Join(t.TempDir(), "absent"), names, bounds); codeOf(err) != media.CodeEngineFailed {
		t.Fatalf("absent directory: %s", codeOf(err))
	}
	elsewhere := t.TempDir()
	writeGoodOutputs(t, elsewhere, names)
	link := filepath.Join(t.TempDir(), "out")
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Fatal(err)
	}
	if cs, err := collect(link, names, bounds); cs != nil || codeOf(err) != media.CodeEngineFailed || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("a linked directory: %d files, %v", len(cs), err)
	}
	// A name that is not a plain file name is never looked up.
	dir := t.TempDir()
	writeGoodOutputs(t, dir, names)
	if _, err := collect(dir, []string{"../" + filepath.Base(dir) + "/video.mp4"}, map[string]int64{"../" + filepath.Base(dir) + "/video.mp4": 1 << 20}); codeOf(err) != media.CodeEngineFailed {
		t.Fatalf("a path for a name: %s", codeOf(err))
	}
}

// TestCollectRefusesADirectorySwap: the output directory swapped for a
// link to another directory of good outputs, after its Lstat and
// before its open, is refused: the root opened is not the directory
// checked.
func TestCollectRefusesADirectorySwap(t *testing.T) {
	t.Cleanup(func() { collectBetween = nil })
	names := media.OutputNames(media.PresetVideo720p)
	parent := t.TempDir()
	out := filepath.Join(parent, "out")
	elsewhere := filepath.Join(parent, "elsewhere")
	for _, d := range []string{out, elsewhere} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
		writeGoodOutputs(t, d, names)
	}
	var swapErr error
	collectBetween = func(n string) {
		if n == "." {
			swapErr = errors.Join(os.Rename(out, filepath.Join(parent, "moved")), os.Symlink("elsewhere", out))
		}
	}
	cs, err := collect(out, names, outputBounds(media.Payload{}))
	collectBetween = nil
	if swapErr != nil {
		t.Fatal(swapErr)
	}
	if cs != nil || codeOf(err) != media.CodeEngineFailed || !strings.Contains(err.Error(), "not the directory checked") {
		t.Fatalf("collect = %d files, %v", len(cs), err)
	}
}

// TestChildrenDeadKillsStrays: a child of the handler still alive when
// the outputs are to be read (none should be: runChild reaps each run's
// tree) is killed and reaped by childrenDead.
func TestChildrenDeadKillsStrays(t *testing.T) {
	needChildren(t)
	cmd := exec.Command(fakeBinary(t))
	cmd.Env = []string{fakeEnv + "=block"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	cfg, _ := fakeConfig(t, "block")
	if err := childrenDead(cfg); err != nil {
		t.Fatalf("childrenDead: %v", err)
	}
	wantGone(t, pid)
}

// TestScratchFullOnARealDirectory: a test's temporary directory is not
// full, and statfs failing (no such directory) is not full either.
func TestScratchFullOnARealDirectory(t *testing.T) {
	if scratchFull(t.TempDir()) {
		t.Fatal("a temporary directory reads as full")
	}
	if scratchFull(filepath.Join(t.TempDir(), "absent")) {
		t.Fatal("an absent directory reads as full")
	}
}
