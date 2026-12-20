// Package imagehelpertest runs the real image helper for tests: the file
// CARLOS_IMAGE_HELPER names, behind a socket as systemd serves it, with the
// corpus it is tested on and checks of what it makes. Only test files may
// import it.
package imagehelpertest

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/imagewire"
)

// Path is the helper under test: CARLOS_IMAGE_HELPER, or the test is
// skipped.
func Path(t testing.TB) string {
	t.Helper()
	p := os.Getenv("CARLOS_IMAGE_HELPER")
	if p == "" {
		t.Skip("CARLOS_IMAGE_HELPER names no helper (image-helper/build.sh)")
	}
	return p
}

// Corpus is a file of internal/imagehelper/testdata/corpus, whichever
// package's test asks for it.
func Corpus(t testing.TB, name string) []byte {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(here), "..", "testdata", "corpus", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Socket is the helper as carlos-image.socket serves it (Accept=yes): one
// process a connection, with the connection as its standard input and
// output and an empty environment, killed at the worker unit's run limit.
type Socket struct {
	// Path is the socket.
	Path string
	// Engine is the helper's answer to imagewire.OpInfo.
	Engine imagewire.Reply

	jobs, live atomic.Int64
}

// Jobs counts the connections served since Serve asked for Engine.
func (s *Socket) Jobs() int64 { return s.jobs.Load() }

// Units counts the workers running now, as the edge counts carlos-image@
// units: a slot is free once its process is gone, not when it replies.
func (s *Socket) Units(context.Context) (int, error) { return int(s.live.Load()), nil }

// Serve runs the helper behind dir/img.sock until the test ends; dir must
// be short (sockaddr_un). It asks the helper what it is first, as the agent
// does before it arms.
func Serve(t testing.TB, dir string) *Socket {
	t.Helper()
	program := Path(t)
	s := &Socket{Path: filepath.Join(dir, "img.sock")}
	ln, err := net.Listen("unix", s.Path)
	if err != nil {
		t.Fatalf("image helper socket: %v", err)
	}
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		running = map[*exec.Cmd]bool{}
		ended   bool
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			s.jobs.Add(1)
			f, err := conn.(*net.UnixConn).File()
			conn.Close()
			if err != nil {
				t.Errorf("image helper socket: %v", err)
				continue
			}
			cmd := exec.Command(program)
			cmd.Env = []string{}
			cmd.Stdin, cmd.Stdout = f, f
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			mu.Lock()
			if ended {
				mu.Unlock()
				f.Close()
				return
			}
			err = cmd.Start()
			f.Close()
			if err != nil {
				mu.Unlock()
				t.Errorf("image helper: %v", err)
				continue
			}
			running[cmd] = true
			s.live.Add(1)
			mu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				limit := time.AfterFunc(imagewire.JobTimeout, func() { _ = cmd.Process.Kill() })
				_ = cmd.Wait()
				limit.Stop()
				mu.Lock()
				delete(running, cmd)
				mu.Unlock()
				s.live.Add(-1)
				if stderr.Len() > 0 {
					t.Logf("image helper said: %s", stderr.Bytes())
				}
			}()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		ended = true
		for cmd := range running {
			_ = cmd.Process.Kill()
		}
		mu.Unlock()
		wg.Wait()
	})

	conn, err := net.Dial("unix", s.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(imagewire.JobTimeout))
	if err := imagewire.WriteRequest(conn, imagewire.Request{V: imagewire.Version, Op: imagewire.OpInfo}, nil); err != nil {
		t.Fatalf("image helper info: %v", err)
	}
	if s.Engine, err = imagewire.ReadReply(conn); err != nil || s.Engine.Status != imagewire.StatusInfo {
		t.Fatalf("image helper info: %+v, %v", s.Engine, err)
	}
	s.jobs.Store(0) // the question above was accepted before its answer
	return s
}
