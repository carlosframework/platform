package lease

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"
)

// gateInner is the client behind a gate under test: WriteLTXFile blocks
// until its context ends (and says it entered), and it counts the calls
// that reach it.
type gateInner struct {
	litestream.ReplicaClient // nil: only the methods below are called
	entered                  chan struct{}
	calls                    atomic.Int32
}

func (c *gateInner) Type() string { return "gate-inner" }

func (c *gateInner) WriteLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	c.calls.Add(1)
	if finalizing(ctx) {
		return &ltx.FileInfo{Level: level, MinTXID: minTXID, MaxTXID: maxTXID}, nil
	}
	c.entered <- struct{}{}
	<-ctx.Done()
	return nil, ctx.Err()
}

func (c *gateInner) DeleteAll(ctx context.Context) error {
	c.calls.Add(1)
	return nil
}

func (c *gateInner) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	c.calls.Add(1)
	return io.NopCloser(strings.NewReader("ltx")), nil
}

func (c *gateInner) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	c.calls.Add(1)
	return ltx.NewFileInfoSliceIterator(nil), nil
}

func TestFenceGateRefusesAndCancels(t *testing.T) {
	inner := &gateInner{entered: make(chan struct{}, 2)}
	g := newFenceGate(inner)
	if g.Type() != "gate-inner" {
		t.Fatalf("Type = %q", g.Type())
	}

	// A reader and an iterator hold their registration until Close.
	rd, err := g.OpenLTXFile(context.Background(), 0, 1, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	itr, err := g.LTXFiles(context.Background(), 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if n := g.live.Load(); n != 2 {
		t.Fatalf("%d registrations with a reader and an iterator open, want 2", n)
	}
	if err := rd.Close(); err != nil {
		t.Fatal(err)
	}
	if err := itr.Close(); err != nil {
		t.Fatal(err)
	}
	if n := g.live.Load(); n != 0 {
		t.Fatalf("%d registrations after Close, want 0", n)
	}

	// Two untagged writes in flight are cancelled at close.
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, err := g.WriteLTXFile(context.Background(), 0, 1, 1, strings.NewReader(""))
			done <- err
		}()
		<-inner.entered
	}
	g.close()
	for i := 0; i < 2; i++ {
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) && !errors.Is(err, ErrReplicaStale) {
				t.Fatalf("in-flight write ended with %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("an in-flight write was not cancelled at close")
		}
	}
	if n := g.live.Load(); n != 0 {
		t.Fatalf("%d registrations after the in-flight calls returned", n)
	}

	// After close every untagged call is refused before the inner client.
	before := inner.calls.Load()
	if _, err := g.WriteLTXFile(context.Background(), 0, 1, 1, strings.NewReader("")); !errors.Is(err, ErrReplicaStale) {
		t.Fatalf("write after close: %v", err)
	}
	if _, err := g.OpenLTXFile(context.Background(), 0, 1, 1, 0, 0); !errors.Is(err, ErrReplicaStale) {
		t.Fatalf("open after close: %v", err)
	}
	if _, err := g.LTXFiles(context.Background(), 0, 0, false); !errors.Is(err, ErrReplicaStale) {
		t.Fatalf("list after close: %v", err)
	}
	if err := g.DeleteLTXFiles(context.Background(), nil); !errors.Is(err, ErrReplicaStale) {
		t.Fatalf("delete after close: %v", err)
	}
	if err := g.DeleteAll(context.Background()); !errors.Is(err, ErrReplicaStale) {
		t.Fatalf("delete all after close: %v", err)
	}
	if err := g.Init(context.Background()); !errors.Is(err, ErrReplicaStale) {
		t.Fatalf("init after close: %v", err)
	}
	if got := inner.calls.Load(); got != before {
		t.Fatalf("%d refused calls reached the inner client", got-before)
	}

	// The finalization's calls pass.
	fin := withFinalization(context.Background())
	if _, err := g.WriteLTXFile(fin, 0, 1, 1, strings.NewReader("")); err != nil {
		t.Fatalf("finalization write after close: %v", err)
	}
	if err := g.DeleteAll(fin); err != nil {
		t.Fatalf("finalization delete after close: %v", err)
	}
	if got := inner.calls.Load(); got != before+2 {
		t.Fatalf("%d finalization calls reached the inner client, want 2", got-before)
	}
	if finalizing(context.Background()) || !finalizing(fin) {
		t.Fatal("finalizing does not read the tag")
	}
}

// A write the gate refuses, or cancels at its close, releases a pipe
// body it never read: litestream's DB.Snapshot leaves that reader open,
// and its encoder, blocked on the pipe, would hold the WAL open for good
// (#811, #1193).
func TestFenceGateReleasesAnUnreadPipeBody(t *testing.T) {
	inner := &gateInner{entered: make(chan struct{}, 1)}
	g := newFenceGate(inner)
	write := func() <-chan error {
		pr, pw := io.Pipe()
		encoder := make(chan error, 1)
		go func() { _, err := pw.Write([]byte("ltx")); encoder <- err }()
		go func() { _, _ = g.WriteLTXFile(context.Background(), litestream.SnapshotLevel, 1, 1, pr) }()
		return encoder
	}
	released := func(what string, encoder <-chan error) {
		t.Helper()
		select {
		case err := <-encoder:
			if !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("%s: the encoder's write ended with %v, want io.ErrClosedPipe", what, err)
			}
		case <-time.After(30 * time.Second): // fires only on a leak
			t.Fatalf("%s: the encoder is still blocked on the pipe", what)
		}
	}
	inFlight := write()
	<-inner.entered
	g.close()
	released("cancelled at close", inFlight)
	released("refused after close", write())
}
