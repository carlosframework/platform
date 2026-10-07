package release

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestDirStorePutFromMatchesPutSemantics(t *testing.T) {
	ctx := context.Background()
	d := NewDirStore(t.TempDir())
	var _ PutStreamer = d
	etag, err := d.PutFrom(ctx, "a/b.bin", strings.NewReader("hello"), 5, "")
	if err != nil {
		t.Fatal(err)
	}
	got, getEtag, err := d.Get(ctx, "a/b.bin")
	if err != nil || string(got) != "hello" || getEtag != etag {
		t.Fatalf("Get = (%q, %q, %v), want hello with etag %q", got, getEtag, err, etag)
	}
	if _, err := d.PutFrom(ctx, "a/b.bin", strings.NewReader("again"), 5, ""); !errors.Is(err, ErrCASConflict) {
		t.Fatalf("create-only over an existing key = %v, want ErrCASConflict", err)
	}
	if _, err := d.PutFrom(ctx, "a/b.bin", strings.NewReader("next!"), 5, etag); err != nil {
		t.Fatalf("replace with the right etag: %v", err)
	}
	if _, err := d.PutFrom(ctx, "a/b.bin", strings.NewReader("short"), 9, ""); err == nil {
		t.Fatal("a body shorter than size must fail")
	}
}

func TestPrefixStorePutFromRebases(t *testing.T) {
	ctx := context.Background()
	d := NewDirStore(t.TempDir())
	p := NewPrefixStore(d, "fleets/x/")
	ps, ok := p.(PutStreamer)
	if !ok {
		t.Fatal("prefixStore must forward PutFrom (codex R1-8)")
	}
	if _, err := ps.PutFrom(ctx, "k", strings.NewReader("v"), 1, ""); err != nil {
		t.Fatal(err)
	}
	if b, _, err := d.Get(ctx, "fleets/x/k"); err != nil || string(b) != "v" {
		t.Fatalf("rebased object = (%q, %v)", b, err)
	}
}

type putOnlyStore struct{ Store }

func TestPutObjectFromFallsBackOnlyForSmallBodies(t *testing.T) {
	ctx := context.Background()
	s := putOnlyStore{NewDirStore(t.TempDir())}
	if _, err := PutObjectFrom(ctx, s, "small", bytes.NewReader([]byte("abc")), 3, ""); err != nil {
		t.Fatalf("small fallback: %v", err)
	}
	big := io.NewSectionReader(zeroReaderAt{}, 0, PutFromFallbackMax+1)
	if _, err := PutObjectFrom(ctx, s, "big", big, PutFromFallbackMax+1, ""); !errors.Is(err, ErrTooLargeForPut) {
		t.Fatalf("big fallback = %v, want ErrTooLargeForPut", err)
	}
}

type zeroReaderAt struct{}

func (zeroReaderAt) ReadAt(p []byte, _ int64) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}
