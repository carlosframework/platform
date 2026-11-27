package instancectl

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
)

// transferBuilder stands in for the worker: each build "finishes" by taking
// the process's output turn, exactly as demobuild.Run does before it reads
// the output, and returns an output still holding it.
type transferBuilder struct {
	binary []byte
	turns  atomic.Int32
	// took, when set, hears once from each build that takes the turn.
	took chan struct{}
	// grant is how long the signed job has left; zero means a minute.
	grant time.Duration
}

func (b *transferBuilder) Initialize(context.Context) error { return nil }
func (b *transferBuilder) Readiness(context.Context) (demobuild.WorkerReady, error) {
	return demobuild.WorkerReady{Capability: "anonymous-demo-v1", GOARCH: "arm64", BundleSHA256: strings.Repeat("b", 64), Slots: 4}, nil
}
func (b *transferBuilder) GrantDeadline([]byte) (time.Time, error) {
	if b.grant != 0 {
		return time.Now().Add(b.grant), nil
	}
	return time.Now().Add(time.Minute), nil
}
func (b *transferBuilder) Build(ctx context.Context, _ []byte, source io.Reader) (demobuild.BuildOutput, error) {
	if _, err := io.Copy(io.Discard, source); err != nil {
		return demobuild.BuildOutput{}, err
	}
	out, err := demobuild.AwaitOutputTransfer(ctx)
	if err != nil {
		return demobuild.BuildOutput{}, err
	}
	b.turns.Add(1)
	if b.took != nil {
		b.took <- struct{}{}
	}
	sum := sha256.Sum256(b.binary)
	out.Binary, out.SHA256 = b.binary, hex.EncodeToString(sum[:])
	return out, nil
}

func transferELF(n int) []byte {
	b := make([]byte, n)
	copy(b, "\x7fELF\x02\x01\x01")
	binary.LittleEndian.PutUint16(b[16:], 2)
	binary.LittleEndian.PutUint16(b[18:], 183)
	binary.LittleEndian.PutUint32(b[20:], 1)
	binary.LittleEndian.PutUint64(b[24:], 0x400000)
	binary.LittleEndian.PutUint64(b[32:], 64)
	binary.LittleEndian.PutUint16(b[52:], 64)
	binary.LittleEndian.PutUint16(b[54:], 56)
	binary.LittleEndian.PutUint16(b[56:], 1)
	binary.LittleEndian.PutUint32(b[64:], 1)
	binary.LittleEndian.PutUint32(b[68:], 5)
	binary.LittleEndian.PutUint64(b[80:], 0x400000)
	binary.LittleEndian.PutUint64(b[96:], uint64(n))
	binary.LittleEndian.PutUint64(b[104:], uint64(n))
	return b
}

// Four builds that finish together each get the output turn in turn: the
// handler hands it back once the response is written, so all four
// responses arrive whole. A handler that kept the turn would leave the
// other three waiting until their deadlines.
func TestDemoBuildFourFinishedBuildsTakeTurns(t *testing.T) {
	b := &transferBuilder{binary: transferELF(4 << 20)}
	s := &Server{DemoBox: true, DemoBuilder: b}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	c := &Client{Path: "control", Dial: func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}}
	errs := make(chan error, 4)
	for range 4 {
		go func() {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			out, err := c.BuildDemo(ctx, []byte("grant"), strings.NewReader("source"))
			if err == nil && len(out.Binary) != 4<<20 {
				err = demobuild.ErrBuild
			}
			errs <- err
		}()
	}
	for range 4 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if b.turns.Load() != 4 {
		t.Fatalf("turns=%d", b.turns.Load())
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	free, err := demobuild.AwaitOutputTransfer(ctx)
	if err != nil {
		t.Fatal("the output turn was not handed back after the last response")
	}
	free.Release()
}

// stalledConn passes writes through and blocks every read until stall
// closes: a client that sends its build and never reads the answer.
type stalledConn struct {
	net.Conn
	stall chan struct{}
}

func (c stalledConn) Read([]byte) (int, error) {
	<-c.stall
	return 0, net.ErrClosed
}

// unixControl serves s on a unix socket, as root's control service is
// served, so the kernel buffers little of a response nobody reads.
func unixControl(t *testing.T, s *Server) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "c")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(s.Handler())
	srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)
	return sock
}

// turnTaken waits until b's build holds the output turn. b.took must be
// set, with room for the one build.
func turnTaken(t *testing.T, b *transferBuilder) {
	t.Helper()
	select {
	case <-b.took:
	case <-time.After(5 * time.Second):
		t.Fatal("the build never took the output turn")
	}
}

// A client that never reads its response holds the turn only until the
// signed job's own deadline plus five seconds, not the 180 s window: a job
// with little time left cannot keep every other finished build waiting.
func TestDemoBuildStalledReaderReturnsTurnByGrantDeadline(t *testing.T) {
	b := &transferBuilder{binary: transferELF(4 << 20), grant: 300 * time.Millisecond, took: make(chan struct{}, 1)}
	sock := unixControl(t, &Server{DemoBox: true, DemoBuilder: b})
	stall := make(chan struct{})
	done := make(chan struct{})
	t.Cleanup(func() { close(stall); <-done })
	c := &Client{Path: sock, Dial: func(ctx context.Context, path string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
		return stalledConn{conn, stall}, err
	}}
	go func() {
		defer close(done)
		c.BuildDemo(context.Background(), []byte("grant"), strings.NewReader("source"))
	}()
	turnTaken(t, b)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	free, err := demobuild.AwaitOutputTransfer(ctx)
	if err != nil {
		t.Fatal("a stalled reader kept the output turn past its grant deadline plus five seconds")
	}
	free.Release()
}

// A client that hangs up before reading gives the turn back at once.
func TestDemoBuildDisconnectedReaderReturnsTurn(t *testing.T) {
	b := &transferBuilder{binary: transferELF(4 << 20), took: make(chan struct{}, 1)}
	sock := unixControl(t, &Server{DemoBox: true, DemoBuilder: b})
	stall := make(chan struct{})
	conns := make(chan net.Conn, 1)
	done := make(chan struct{})
	t.Cleanup(func() { close(stall); <-done })
	c := &Client{Path: sock, Dial: func(ctx context.Context, path string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
		if err == nil {
			conns <- conn
		}
		return stalledConn{conn, stall}, err
	}}
	go func() {
		defer close(done)
		c.BuildDemo(context.Background(), []byte("grant"), strings.NewReader("source"))
	}()
	turnTaken(t, b)
	(<-conns).Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	free, err := demobuild.AwaitOutputTransfer(ctx)
	if err != nil {
		t.Fatal("the turn was still held after the client hung up")
	}
	free.Release()
}
