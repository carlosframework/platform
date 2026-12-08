package release

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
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

// serialCancelStore cancels a context at a chosen point and is otherwise the
// DirStore beneath it, whose Put ignores its context.
type serialCancelStore struct {
	Store
	onGet, onPut func()
	puts         int
}

func (s *serialCancelStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.onGet != nil {
		s.onGet()
	}
	return s.Store.Get(ctx, key)
}

func (s *serialCancelStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	s.puts++
	if s.onPut != nil {
		s.onPut()
		return "", ErrCASConflict // a race lost, so BumpSerial retries
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

// A caller whose context ended while BumpSerial read the serial gets no
// write, even from a store that ignores its context (db region forward,
// Astra round 1, P2).
func TestSerialBumpDoesNotWriteAfterItsContextEnds(t *testing.T) {
	dir := NewDirStore(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	s := &serialCancelStore{Store: dir, onGet: cancel}
	if err := BumpSerial(ctx, s, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want the context's", err)
	}
	if doc, etag, _ := ReadSerial(context.Background(), dir); doc.Serial != 0 || etag != "" || s.puts != 0 {
		t.Fatalf("the serial was written after its context ended: %+v, %d puts", doc, s.puts)
	}
}

// The same check holds before a retry's write.
func TestSerialBumpRetryDoesNotWriteAfterItsContextEnds(t *testing.T) {
	dir := NewDirStore(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	s := &serialCancelStore{Store: dir}
	s.onPut = func() { cancel(); s.onPut = nil }
	if err := BumpSerial(ctx, s, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want the context's", err)
	}
	if doc, _, _ := ReadSerial(context.Background(), dir); doc.Serial != 0 || s.puts != 1 {
		t.Fatalf("a retry wrote the serial after its context ended: %+v, %d puts", doc, s.puts)
	}
}

// An ordinary bump carries the app-policy token forward: an unrelated
// console edit must never hide a policy change from a box that missed it.
func TestSerialBumpKeepsAppPolicyRev(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	if _, err := s.Put(ctx, SerialKey, []byte(`{"schema":1,"serial":5,"bumped_at":"x","app_policy_rev":"abc123"}`), ""); err != nil {
		t.Fatal(err)
	}
	if err := BumpSerial(ctx, s, time.Unix(1754640000, 0).UTC()); err != nil {
		t.Fatal(err)
	}
	doc, _, err := ReadSerial(ctx, s)
	if err != nil || doc.Serial != 6 || doc.AppPolicyRev != "abc123" {
		t.Fatalf("bump over a token: %+v %v", doc, err)
	}
}

func TestSerialBumpAppPolicySetsFreshToken(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	now := time.Unix(1754640000, 0).UTC()
	if err := BumpSerialAppPolicy(ctx, s, now); err != nil {
		t.Fatal(err)
	}
	first, _, err := ReadSerial(ctx, s)
	if err != nil || first.Serial != 1 || first.Schema != 1 || first.BumpedAt == "" {
		t.Fatalf("first policy bump: %+v %v", first, err)
	}
	if err := BumpSerialAppPolicy(ctx, s, now); err != nil {
		t.Fatal(err)
	}
	second, _, err := ReadSerial(ctx, s)
	if err != nil || second.Serial != 2 {
		t.Fatalf("second policy bump: %+v %v", second, err)
	}
	for _, rev := range []string{first.AppPolicyRev, second.AppPolicyRev} {
		if b, err := hex.DecodeString(rev); err != nil || len(b) != 16 || hex.EncodeToString(b) != rev {
			t.Fatalf("token %q is not 32 lowercase hex characters", rev)
		}
	}
	if first.AppPolicyRev == second.AppPolicyRev {
		t.Fatalf("two policy bumps wrote the same token %q", first.AppPolicyRev)
	}
}

// A doc from a binary that predates the field reads with an empty token, and
// an ordinary bump over it writes no app_policy_rev key at all.
func TestSerialOldShapeHasNoAppPolicyRev(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	if _, err := s.Put(ctx, SerialKey, []byte(`{"schema":1,"serial":2,"bumped_at":"x"}`), ""); err != nil {
		t.Fatal(err)
	}
	doc, _, err := ReadSerial(ctx, s)
	if err != nil || doc.Serial != 2 || doc.AppPolicyRev != "" {
		t.Fatalf("old shape: %+v %v", doc, err)
	}
	if err := BumpSerial(ctx, s, time.Unix(1754640000, 0).UTC()); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(ctx, SerialKey)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(body, []byte("app_policy_rev")) {
		t.Fatalf("a bump with no token wrote the key: %s", body)
	}
}

// A lost CAS race on the first attempt retries, and the retry still sets a
// token.
func TestSerialBumpAppPolicyRetriesAfterConflict(t *testing.T) {
	dir := NewDirStore(t.TempDir())
	ctx := context.Background()
	s := &serialCancelStore{Store: dir}
	s.onPut = func() { s.onPut = nil }
	if err := BumpSerialAppPolicy(ctx, s, time.Unix(1754640000, 0).UTC()); err != nil {
		t.Fatal(err)
	}
	doc, _, err := ReadSerial(ctx, dir)
	if err != nil || s.puts != 2 || doc.Serial != 1 || len(doc.AppPolicyRev) != 32 {
		t.Fatalf("after a conflict: %+v, %d puts, %v", doc, s.puts, err)
	}
}
