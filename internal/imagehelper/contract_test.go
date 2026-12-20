package imagehelper

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/imagehelper/imagehelpertest"
	"github.com/carlosframework/platform/internal/imagewire"
)

// These tests run the helper as systemd does, one process a job with the
// connection as its stdin and stdout, so what they prove holds for the very
// file they are given.

// worker is one running helper.
type worker struct {
	in     io.WriteCloser
	out    io.Reader
	cmd    *exec.Cmd
	stderr bytes.Buffer
	gone   chan struct{}
}

// start kills the worker at the edge's own limit for a job, from its first
// moment, so no read or write of a test waits longer.
func start(t testing.TB) *worker {
	t.Helper()
	w := &worker{cmd: exec.Command(imagehelpertest.Path(t)), gone: make(chan struct{})}
	w.cmd.Env = []string{}
	w.cmd.Stderr = &w.stderr
	var err error
	if w.in, err = w.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	out, stdout, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	w.cmd.Stdout = stdout
	w.out = out
	if err := w.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stdout.Close()
	go func() { defer close(w.gone); _ = w.cmd.Wait() }()
	limit := time.AfterFunc(imagewire.JobTimeout, func() { _ = w.cmd.Process.Kill() })
	t.Cleanup(func() { limit.Stop(); _ = w.cmd.Process.Kill(); <-w.gone; out.Close() })
	return w
}

// said is what the worker wrote to stderr. It ends the worker first and
// waits for it: os/exec copies stderr into the buffer until Wait returns, so
// reading it sooner races that copy.
func (w *worker) said() string {
	_ = w.cmd.Process.Kill()
	<-w.gone
	return w.stderr.String()
}

// ends fails the test unless the worker is gone within d.
func (w *worker) ends(t testing.TB, d time.Duration) {
	t.Helper()
	select {
	case <-w.gone:
	case <-time.After(d):
		t.Fatalf("still running %v later", d)
	}
}

// transform runs one job and checks that the worker then ends by itself, with
// nothing sent past its reply. The input stays open, as the edge keeps it.
func transform(t testing.TB, options, class string, src []byte) (imagewire.Reply, []byte) {
	t.Helper()
	w := start(t)
	q := imagewire.Request{V: imagewire.Version, Op: imagewire.OpTransform, Options: options, Class: class, SrcLen: int64(len(src))}
	if err := imagewire.WriteRequest(w.in, q, bytes.NewReader(src)); err != nil {
		t.Fatalf("%s %s: write: %v", options, class, err)
	}
	rep, err := imagewire.ReadReply(w.out)
	if err != nil {
		t.Fatalf("%s %s: read: %v; it said %q", options, class, err, w.said())
	}
	body, err := io.ReadAll(w.out)
	if err != nil || int64(len(body)) != rep.Len {
		t.Fatalf("%s %s: %d bytes after a reply of %d, %v", options, class, len(body), rep.Len, err)
	}
	w.ends(t, imagewire.JobTimeout)
	if code := w.cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("%s %s: exit code %d after a reply", options, class, code)
	}
	return rep, body
}

func corpusFile(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/corpus/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestHelperInfo(t *testing.T) {
	t.Parallel()
	w := start(t)
	if err := imagewire.WriteRequest(w.in, imagewire.Request{V: imagewire.Version, Op: imagewire.OpInfo}, nil); err != nil {
		t.Fatal(err)
	}
	rep, err := imagewire.ReadReply(w.out) // checks the engine's name
	if err != nil || rep.Status != imagewire.StatusInfo || !strings.HasPrefix(rep.Engine, "carlos-image-") || strings.Join(rep.Inputs, " ") != "jpeg png webp" {
		t.Fatalf("%+v, %v", rep, err)
	}
	w.ends(t, imagewire.JobTimeout)
}

// A resized reply names the engine that made it, the one info names, so the
// edge stores it only under that engine (Paul's ruling of 2026-12-18). A
// pinned file names its pin's engine, or no box would arm on it.
func TestHelperNamesItsEngineOnEveryPicture(t *testing.T) {
	t.Parallel()
	w := start(t)
	if err := imagewire.WriteRequest(w.in, imagewire.Request{V: imagewire.Version, Op: imagewire.OpInfo}, nil); err != nil {
		t.Fatal(err)
	}
	info, err := imagewire.ReadReply(w.out)
	if err != nil {
		t.Fatal(err)
	}
	CheckPinned(t, imagehelpertest.Path(t), info.Engine)
	for _, class := range []string{"avif", "webp", "legacy"} {
		if rep, _ := transform(t, "w=80", class, corpusFile(t, "orient-1.jpg")); rep.Engine != info.Engine {
			t.Errorf("%s: made by %q, and info says %q", class, rep.Engine, info.Engine)
		}
	}
}

// The edge writes to a worker that may have refused the request already, so
// these are sent by hand and only the answer counts.
func TestHelperRefusesBadRequests(t *testing.T) {
	t.Parallel()
	for name, head := range map[string]string{
		"not JSON":        `{`,
		"no fields":       `{}`,
		"another version": `{"v":2,"op":"info"}`,
		"another op":      `{"v":1,"op":"delete"}`,
		"too long":        `{"v":1,"op":"transform","options":"w=80","class":"webp","src_len":33554433}`,
		"no source":       `{"v":1,"op":"transform","options":"w=80","class":"webp","src_len":0}`,
		"bad options":     `{"v":1,"op":"transform","options":"h=80,w=80","class":"webp","src_len":4}`,
		"a signature":     `{"v":1,"op":"transform","options":"w=80,s=abcdefgh.AAAAAAAAAAAAAAAAAAAAAA","class":"webp","src_len":4}`,
		"another class":   `{"v":1,"op":"transform","options":"w=80","class":"gif","src_len":4}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := start(t)
			fmt.Fprintf(w.in, "\x00\x00\x00%c%s", len(head), head)
			if rep, err := imagewire.ReadReply(w.out); err != nil || rep.Status != imagewire.StatusInvalid {
				t.Errorf("%+v, %v, want invalid", rep, err)
			}
			w.ends(t, imagewire.JobTimeout)
		})
	}
}

// TestHelperLeavesWithTheEdge: the edge ends its side to give a job up, and
// the worker goes at once, in the middle of the largest job there is. So it
// does on a byte past the request.
func TestHelperLeavesWithTheEdge(t *testing.T) {
	t.Parallel()
	src := bigPNG(7300, 5400)
	for name, leave := range map[string]func(io.WriteCloser) error{
		"the end of the input": func(w io.WriteCloser) error { return w.Close() },
		"a byte too many":      func(w io.WriteCloser) error { _, err := w.Write([]byte{0}); return err },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := start(t)
			q := imagewire.Request{V: imagewire.Version, Op: imagewire.OpTransform, Options: "w=4096", Class: "avif", SrcLen: int64(len(src))}
			if err := imagewire.WriteRequest(w.in, q, bytes.NewReader(src)); err != nil {
				t.Fatal(err)
			}
			if err := leave(w.in); err != nil {
				t.Fatal(err)
			}
			w.ends(t, imagewire.WorkerExitGrace)
			if _, err := imagewire.ReadReply(w.out); !errors.Is(err, io.EOF) {
				t.Errorf("answered a job given up: %v", err)
			}
		})
	}
}

// An edge that goes before the whole source has come leaves no worker.
func TestHelperLeavesOnAShortSource(t *testing.T) {
	t.Parallel()
	w := start(t)
	q := imagewire.Request{V: imagewire.Version, Op: imagewire.OpTransform, Options: "w=80", Class: "webp", SrcLen: 1000}
	if err := imagewire.WriteRequest(w.in, q, strings.NewReader("\xff\xd8\xff")); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	w.in.Close()
	w.ends(t, imagewire.WorkerExitGrace)
}

// CheckPinned is imagehelpertest.CheckPinned over this build's pins.
func CheckPinned(t testing.TB, path, engine string) {
	t.Helper()
	var pins []imagehelpertest.Pinned
	for _, p := range All() {
		pins = append(pins, imagehelpertest.Pinned{Platform: p.Platform, SHA256: p.SHA256, Engine: p.Engine()})
	}
	imagehelpertest.CheckPinned(t, path, engine, pins)
}
