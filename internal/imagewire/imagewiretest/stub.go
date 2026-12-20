// Package imagewiretest is a stub image helper for tests: it speaks
// imagewire over a real unix socket, behaving and misbehaving as it is told.
// Only test files may import it.
package imagewiretest

import (
	"bytes"
	"io"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/imagewire"
)

// Behaviour is how the stub's worker answers one transform.
type Behaviour int

const (
	// Resize answers Output and exits.
	Resize Behaviour = iota
	// Passthrough, TooLarge and Invalid answer that status and exit.
	Passthrough
	TooLarge
	Invalid
	// Overstate declares more than it sends, then exits.
	Overstate
	// Overrun sends one byte past Len, then exits.
	Overrun
	// TrailingPassthrough answers passthrough with a byte after it, then exits.
	TrailingPassthrough
	// OverCap declares more than imagewire.MaxOutput, then waits for the edge
	// to give up.
	OverCap
	// Stall never answers. Like a real worker it exits when its input ends.
	Stall
	// SlowExit never answers, and exits SlowExitDelay after its input ends.
	SlowExit
	// IgnoreEOF never answers and never exits until the test ends.
	IgnoreEOF
	// Linger answers as Resize and does not exit until the test ends.
	Linger
	// ExitEarly exits after reading the request, without a reply.
	ExitEarly
	// Garbage answers bytes that are not a frame, then exits.
	Garbage
	// WrongType answers a body of a type the class does not allow.
	WrongType
	// OtherEngine answers as Resize, made by OtherEngineName.
	OtherEngine
)

// Engine is the stub's engine, in its info and its resized replies;
// OtherEngineName is another one's.
const (
	Engine          = "stub-1"
	OtherEngineName = "stub-0"
)

// SlowExitDelay is how long a SlowExit worker outlives its input, well
// inside imagewire.WorkerExitGrace.
const SlowExitDelay = 300 * time.Millisecond

// pngMagic starts every PNG.
var pngMagic = []byte("\x89PNG\r\n\x1a\n")

// Output is the body and media type a Resize answers for q over src.
func Output(q imagewire.Request, src []byte) (body, mediaType string) {
	mediaType = "image/" + q.Class
	if q.Class == "legacy" {
		mediaType = "image/jpeg"
		if bytes.HasPrefix(src, pngMagic) {
			mediaType = "image/png"
		}
	}
	return "stub:" + q.Options + ":" + q.Class, mediaType
}

// Serve runs a stub helper on dir/img.sock until the test ends; dir must be
// short (sockaddr_un). behave says how to answer each transform, from its
// request and source; nil resizes everything. An info request is always
// answered. jobs counts the transforms read whole.
func Serve(t testing.TB, dir string, behave func(imagewire.Request, []byte) Behaviour) (sock string, jobs *atomic.Int64) {
	t.Helper()
	jobs = &atomic.Int64{}
	sock = listen(t, dir, func(conn net.Conn, stop <-chan struct{}) {
		worker(conn, stop, behave, jobs)
	})
	return sock, jobs
}

// ServeRefusing runs a helper that closes every connection before reading
// from it, as systemd does for a socket at its MaxConnections.
func ServeRefusing(t testing.TB, dir string) (sock string) {
	t.Helper()
	return listen(t, dir, func(net.Conn, <-chan struct{}) {})
}

// listen serves each connection on its own goroutine; the connection closes
// when serve returns, as a worker's does when it exits. At the end of the
// test it closes stop and every connection, and waits.
func listen(t testing.TB, dir string, serve func(conn net.Conn, stop <-chan struct{})) string {
	t.Helper()
	sock := filepath.Join(dir, "img.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("stub helper: %v", err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(2)
			done := make(chan struct{})
			go func() {
				defer wg.Done()
				defer close(done)
				defer conn.Close()
				serve(conn, stop)
			}()
			go func() {
				defer wg.Done()
				select {
				case <-stop:
					conn.Close()
				case <-done:
				}
			}()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		close(stop)
		wg.Wait()
	})
	return sock
}

// worker is one job. A write error means the edge gave up; there is nothing
// to answer then.
func worker(conn net.Conn, stop <-chan struct{}, behave func(imagewire.Request, []byte) Behaviour, jobs *atomic.Int64) {
	q, err := imagewire.ReadRequest(conn)
	if err != nil {
		return
	}
	if q.Op == imagewire.OpInfo {
		_ = imagewire.WriteReply(conn, imagewire.Reply{Status: imagewire.StatusInfo, Engine: Engine, AVIF: true,
			Inputs: []string{"jpeg", "png", "webp"}}, nil)
		return
	}
	src := make([]byte, q.SrcLen)
	if _, err := io.ReadFull(conn, src); err != nil {
		return
	}
	jobs.Add(1)
	b := Resize
	if behave != nil {
		b = behave(q, src)
	}
	body, mediaType := Output(q, src)
	resized := imagewire.Reply{Status: imagewire.StatusResized, Type: mediaType, Len: int64(len(body)), Engine: Engine}
	switch b {
	case OtherEngine:
		resized.Engine = OtherEngineName
		_ = imagewire.WriteReply(conn, resized, bytes.NewReader([]byte(body)))
	case Resize, Linger:
		_ = imagewire.WriteReply(conn, resized, bytes.NewReader([]byte(body)))
		if b == Linger {
			<-stop
		}
	case Passthrough:
		_ = imagewire.WriteReply(conn, imagewire.Reply{Status: imagewire.StatusPassthrough}, nil)
	case TrailingPassthrough:
		_ = imagewire.WriteReply(conn, imagewire.Reply{Status: imagewire.StatusPassthrough}, nil)
		_, _ = conn.Write([]byte("!"))
	case TooLarge:
		_ = imagewire.WriteReply(conn, imagewire.Reply{Status: imagewire.StatusTooLarge}, nil)
	case Invalid:
		_ = imagewire.WriteReply(conn, imagewire.Reply{Status: imagewire.StatusInvalid}, nil)
	case Overstate:
		resized.Len += 10
		_ = imagewire.WriteReply(conn, resized, bytes.NewReader([]byte(body)))
	case Overrun:
		_ = imagewire.WriteReply(conn, resized, bytes.NewReader([]byte(body)))
		_, _ = conn.Write([]byte("!"))
	case OverCap:
		resized.Len = imagewire.MaxOutput + 1
		_ = imagewire.WriteReply(conn, resized, bytes.NewReader([]byte(body))) // the header, then a short body
		awaitInputEnd(conn)
	case WrongType:
		resized.Type = "text/html"
		_ = imagewire.WriteReply(conn, resized, bytes.NewReader([]byte(body)))
	case Garbage:
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
	case Stall:
		awaitInputEnd(conn)
	case SlowExit:
		awaitInputEnd(conn)
		select {
		case <-time.After(SlowExitDelay):
		case <-stop:
		}
	case IgnoreEOF:
		<-stop
	case ExitEarly:
	}
}

// awaitInputEnd blocks until the edge half-closes, or sends anything more.
func awaitInputEnd(conn net.Conn) {
	var one [1]byte
	_, _ = conn.Read(one[:])
}
