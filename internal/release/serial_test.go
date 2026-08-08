package release

import (
	"context"
	"testing"
	"time"
)

func TestSerialBumpFromMissing(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	doc, etag, err := ReadSerial(ctx, s)
	if err != nil || doc.Serial != 0 || etag != "" {
		t.Fatalf("missing serial should read as zero: %+v %q %v", doc, etag, err)
	}
	if err := BumpSerial(ctx, s, time.Unix(1754640000, 0).UTC()); err != nil {
		t.Fatal(err)
	}
	doc, etag, err = ReadSerial(ctx, s)
	if err != nil || doc.Serial != 1 || doc.Schema != 1 || etag == "" {
		t.Fatalf("first bump: %+v %q %v", doc, etag, err)
	}
	if doc.BumpedAt == "" {
		t.Fatal("bumped_at not stamped")
	}
}

func TestSerialBumpIncrements(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if err := BumpSerial(ctx, s, time.Unix(1754640000, 0).UTC()); err != nil {
			t.Fatal(err)
		}
	}
	doc, _, _ := ReadSerial(ctx, s)
	if doc.Serial != 3 {
		t.Fatalf("serial = %d, want 3", doc.Serial)
	}
}

func TestSerialGarbageObjectStillBumps(t *testing.T) {
	// A bucket-writer can corrupt the object; a bump must recover, not wedge.
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	if _, err := s.Put(ctx, SerialKey, []byte("not json"), ""); err != nil {
		t.Fatal(err)
	}
	if err := BumpSerial(ctx, s, time.Unix(1754640000, 0).UTC()); err != nil {
		t.Fatal(err)
	}
	doc, _, err := ReadSerial(ctx, s)
	if err != nil || doc.Serial != 1 {
		t.Fatalf("recovery bump: %+v %v", doc, err)
	}
}
