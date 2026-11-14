package appconfig

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// ackReadSpy is a DirStore whose Open counts the body bytes a caller reads
// and can hand back a fixed ETag (the door's and S3's shape: an ETag with
// the stream), and whose Get counts calls for one key.
type ackReadSpy struct {
	*release.DirStore
	key       string
	openETag  string // "" = DirStore's own Open (no ETag)
	bodyBytes atomic.Int64
	gets      atomic.Int64
	opens     atomic.Int64
}

type countingBody struct {
	io.ReadCloser
	n *atomic.Int64
}

func (c countingBody) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func (s *ackReadSpy) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	s.opens.Add(1)
	rc, etag, err := s.DirStore.Open(ctx, key)
	if err != nil {
		return nil, "", err
	}
	if s.openETag != "" {
		etag = s.openETag
	}
	return countingBody{rc, &s.bodyBytes}, etag, nil
}

func (s *ackReadSpy) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		s.gets.Add(1)
	}
	return s.DirStore.Get(ctx, key)
}

// TestWriteConfigAckDoesNotBufferTheExistingObject (#966 fix round 1): on a
// door box the ack key sits in the fleet corner, which any box of the fleet
// can write, and the root adopt pass writes acks too. WriteConfigAck needs
// only the existing object's ETag, so it must never buffer or parse the
// body: with an ETag on the stream it reads none of it, and without one it
// reads at most configAckReadMax+1 bytes and refuses a larger object.
func TestWriteConfigAckDoesNotBufferTheExistingObject(t *testing.T) {
	ctx := context.Background()
	ack := ConfigAck{Box: "box-1", Host: "a.example.com", Shape: "unit"}
	key := ConfigAckKey(ack.Box, ack.Host)
	planted := bytes.Repeat([]byte("x"), 4<<20)

	t.Run("an ETag on the stream: no body read, no Get", func(t *testing.T) {
		dir := release.NewDirStore(t.TempDir())
		etag, err := dir.Put(ctx, key, planted, "")
		if err != nil {
			t.Fatal(err)
		}
		s := &ackReadSpy{DirStore: dir, key: key, openETag: etag}
		if err := WriteConfigAck(ctx, s, ack); err != nil {
			t.Fatalf("WriteConfigAck: %v", err)
		}
		if n := s.bodyBytes.Load(); n != 0 {
			t.Fatalf("read %d body bytes of the existing ack, want 0", n)
		}
		if n := s.gets.Load(); n != 0 {
			t.Fatalf("Get called %d times on the ack key, want 0", n)
		}
		if body, _, _ := dir.Get(ctx, key); !strings.Contains(string(body), `"host":"a.example.com"`) {
			t.Fatalf("ack not rewritten: %.60q", body)
		}
	})

	t.Run("no ETag on the stream: a capped read refuses a large object", func(t *testing.T) {
		dir := release.NewDirStore(t.TempDir())
		if _, err := dir.Put(ctx, key, planted, ""); err != nil {
			t.Fatal(err)
		}
		s := &ackReadSpy{DirStore: dir, key: key}
		if err := WriteConfigAck(ctx, s, ack); err == nil {
			t.Fatal("WriteConfigAck over a 4 MiB object succeeded, want a refusal")
		}
		if n := s.bodyBytes.Load(); n > configAckReadMax+1 {
			t.Fatalf("read %d body bytes, want at most %d", n, configAckReadMax+1)
		}
		if n := s.gets.Load(); n != 0 {
			t.Fatalf("Get called %d times on an oversized ack, want 0", n)
		}
	})

	t.Run("bucket box: an existing small ack is rewritten", func(t *testing.T) {
		dir := release.NewDirStore(t.TempDir())
		if err := WriteConfigAck(ctx, dir, ack); err != nil {
			t.Fatal(err)
		}
		again := ack
		again.Restarted = true
		if err := WriteConfigAck(ctx, dir, again); err != nil {
			t.Fatalf("rewrite: %v", err)
		}
		if body, _, _ := dir.Get(ctx, key); !strings.Contains(string(body), `"restarted":true`) {
			t.Fatalf("ack not rewritten: %s", body)
		}
	})
}

// TestReplaceConfigAckBlindReadsNothing (#966 census): the root adopt pass
// on a door box writes its ack into the fleet corner, a key any box of the
// fleet can write, so it must not read that key at all: no Get, no Open,
// only a Delete and a create-only Put. An existing ack is replaced.
func TestReplaceConfigAckBlindReadsNothing(t *testing.T) {
	ctx := context.Background()
	ack := ConfigAck{Box: "box-1", Host: "a.example.com", Shape: "unit"}
	key := ConfigAckKey(ack.Box, ack.Host)
	dir := release.NewDirStore(t.TempDir())
	if _, err := dir.Put(ctx, key, []byte("planted"), ""); err != nil {
		t.Fatal(err)
	}
	s := &ackReadSpy{DirStore: dir, key: key}
	if err := ReplaceConfigAckBlind(ctx, s, ack); err != nil {
		t.Fatalf("ReplaceConfigAckBlind: %v", err)
	}
	if n := s.gets.Load(); n != 0 {
		t.Fatalf("Get called %d times, want 0", n)
	}
	if s.opens.Load() != 0 {
		t.Fatalf("Open called %d times, want 0", s.opens.Load())
	}
	if body, _, _ := dir.Get(ctx, key); !strings.Contains(string(body), `"host":"a.example.com"`) {
		t.Fatalf("ack not replaced: %q", body)
	}
}
