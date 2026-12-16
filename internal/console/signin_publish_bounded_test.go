package console

import (
	"bytes"
	"context"
	"io"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/signin"
)

// signinServedStore counts the bytes the console takes from the store: a
// Get's whole body, or what is read from an Open's stream.
type signinServedStore struct {
	release.Store
	mu sync.Mutex
	n  int64
}

func (s *signinServedStore) AtomicConditionalPut() {}

func (s *signinServedStore) add(n int) {
	s.mu.Lock()
	s.n += int64(n)
	s.mu.Unlock()
}

func (s *signinServedStore) served() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

func (s *signinServedStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	b, etag, err := s.Store.Get(ctx, key)
	s.add(len(b))
	return b, etag, err
}

func (s *signinServedStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	rc, etag, err := release.OpenObject(ctx, s.Store, key)
	if err != nil {
		return nil, "", err
	}
	return struct {
		io.Reader
		io.Closer
	}{readFunc(func(p []byte) (int, error) { n, err := rc.Read(p); s.add(n); return n, err }), rc}, etag, nil
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

// TestSigninPublishOversizedObjectUnbuffered: an existing list object over
// signin.MaxListBytes is unverifiable, so step 1 reads it as revision 0 and
// step 3 overwrites it against its etag (spec 6.1), having taken at most
// MaxListBytes+1 bytes of it from the store, never the whole object.
func TestSigninPublishOversizedObjectUnbuffered(t *testing.T) {
	ctx := context.Background()
	fx := newSigninFx(t, signinFxOpts{})
	insertSigninGate(t, fx.st, fx.acctID, fx.app)
	key := signin.ListKey(fx.acct)
	big := bytes.Repeat([]byte("x"), 3*signin.MaxListBytes)
	if _, err := fx.rel.Put(ctx, key, big, ""); err != nil {
		t.Fatal(err)
	}
	cs := &signinServedStore{Store: fx.srv.cfg.Releases}
	fx.srv.cfg.Releases = cs
	res, err := fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, signinByRenewal)
	if err != nil || res.Revision != 1 {
		t.Fatalf("publish over an oversized object = %+v %v, want revision 1", res, err)
	}
	if l, ok := signinObject(t, fx.rel, fx.pub, fx.acct); !ok || l.Revision != 1 {
		t.Fatalf("the oversized object was not overwritten: %+v", l)
	}
	if n := cs.served(); n > signin.MaxListBytes+1 {
		t.Fatalf("the publisher took %d bytes of a %d-byte object; at most %d", n, len(big), signin.MaxListBytes+1)
	}
}
