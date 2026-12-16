package console

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// Turning a gate on, against the clock (#852, Paul's rulings R16 and R17):
// one deadline from the door's call to its answer, no write that outlives
// its call, and a guard at the S3 client's own transport.

// signinWire sees every request the fixture's S3 client sends, with its
// context, from before any reader is built. While armed, a request must
// carry the wrapper's mark and end no later than the call that made it.
type signinWire struct {
	armed atomic.Bool
	mu    sync.Mutex
	seen  int
	bad   []string
	index []string // the change-index requests seen while armed
}

type signinWireDoer struct {
	w *signinWire
	d awss3.HTTPClient
}

func (d signinWireDoer) Do(req *http.Request) (*http.Response, error) {
	if d.w.armed.Load() {
		d.w.check(req)
	}
	return d.d.Do(req)
}

func (w *signinWire) wrap(d awss3.HTTPClient) awss3.HTTPClient { return signinWireDoer{w, d} }

func (w *signinWire) check(req *http.Request) {
	ctx, what := req.Context(), req.Method+" "+req.URL.Path
	mark, marked := ctx.Value(signinCallKey{}).(time.Time)
	deadline, has := ctx.Deadline()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen++
	if strings.Contains(what, release.ChangeIndexKey) {
		w.index = append(w.index, what)
	}
	switch {
	case !marked:
		w.bad = append(w.bad, "no wrapper: "+what)
	case !has || deadline.After(mark):
		w.bad = append(w.bad, fmt.Sprintf("outlives its call by %v: %s", deadline.Sub(mark), what))
	}
}

func (w *signinWire) report() (seen int, bad, index []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seen, append([]string(nil), w.bad...), append([]string(nil), w.index...)
}

// newSigninWireFx is newSigninSetFx with the wire on the S3 client.
func newSigninWireFx(t *testing.T) (*signinSetFx, *signinWire) {
	t.Helper()
	w := &signinWire{}
	return newSigninSetFxWith(t, signinFxOpts{TLS: true, S3Wrap: w.wrap}), w
}

// TestSigninSetWireMarked: a set that touches and is told to wait, then one
// that commits. Every request their reads and writes send, the touch's
// automatic change-index bumps included, carries the wrapper's mark and ends
// within its call.
func TestSigninSetWireMarked(t *testing.T) {
	fx, w := newSigninWireFx(t)
	ctx := context.Background()
	acct := &Account{ID: fx.acctID, Sqid: fx.acct}
	sfOtherApp(t, fx.signinFx, 100, "", true) // so step 2 reads the cap's records too
	fx.rawRecord(t, func(m map[string]any) { delete(m, "gate_since"); delete(m, "gate_index_gen") })
	w.armed.Store(true)
	_, ref := fx.srv.signinSet(ctx, acct, fx.app, fx.owner)
	w.armed.Store(false)
	if ref == nil || !strings.HasPrefix(ref.Msg, "the app needs its password gate on for 65 minutes first.") {
		t.Fatalf("the first set = %+v", ref)
	}
	fx.advance(t, 66*time.Minute)
	w.armed.Store(true)
	gate, ref := fx.srv.signinSet(ctx, acct, fx.app, fx.owner)
	w.armed.Store(false)
	if ref != nil || gate.State != signinOn {
		t.Fatalf("the second set = %+v %+v", gate, ref)
	}
	seen, bad, index := w.report()
	for _, b := range bad {
		t.Error(b)
	}
	if seen < 20 || len(index) == 0 {
		t.Fatalf("the wire saw %d requests, %d of the change index", seen, len(index))
	}
}

// TestSigninWireCatchesARetainedReader: the record view, built from the
// store before set ran, reads through it while set is turning a gate on.
// The wire catches it, where a check that swapped the console's store would
// not: the view never asked the console for its store.
func TestSigninWireCatchesARetainedReader(t *testing.T) {
	fx, w := newSigninWireFx(t)
	view := provision.NewRecordView(fx.srv.cfg.Releases, release.NewChangeWatch(fx.srv.cfg.Releases))
	useSetStage(t, func(stage string) {
		if stage == "judged" {
			_ = view.Rebuild(context.Background())
		}
	})
	w.armed.Store(true)
	fx.srv.signinSet(context.Background(), &Account{ID: fx.acctID, Sqid: fx.acct}, fx.app, fx.owner)
	w.armed.Store(false)
	_, bad, _ := w.report()
	if len(bad) == 0 || !strings.HasPrefix(bad[0], "no wrapper: ") {
		t.Fatalf("the retained reader's requests passed the wire: %v", bad)
	}
}

// TestSigninWriteBumpEndsWithItsCall: a turn-on write through the real
// deployment S3 store, which bumps the change index after every record
// write. With little of the call's time left, the bump's requests end when
// the call does, not at the bump's own two seconds.
func TestSigninWriteBumpEndsWithItsCall(t *testing.T) {
	fx, w := newSigninWireFx(t)
	st := fx.srv.signinReads()
	key := provision.RecordKey(fx.acct, fx.app, fx.host)
	body, etag, err := st.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	w.armed.Store(true)
	_, err = st.Put(ctx, key, body, etag)
	w.armed.Store(false)
	if err != nil {
		t.Fatal(err)
	}
	_, bad, index := w.report()
	if len(index) == 0 {
		t.Fatal("the write made no change-index bump: is the store's index on?")
	}
	for _, b := range bad {
		t.Error(b)
	}
}
