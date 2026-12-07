package edge

import (
	"context"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// heldStore holds every call until release, ignoring the call's context the
// way a DirStore does (CARLOS_DEPLOYMENT_DIR: List and Get do not watch
// their context, #1734 Must-answer 1). With no inner store every released
// call answers as an empty bucket. calls counts every call made, held or
// not; first is closed by the first.
type heldStore struct {
	inner release.Store

	once     sync.Once
	gate     chan struct{} // closed by release
	firstOne sync.Once
	firstCh  chan struct{}
	calls    atomic.Int64
	// onCall, when set, sees every held call as it is made, before the
	// hold. pass, when set, names the calls that are not held at all.
	onCall func(op, key string)
	pass   func(op, key string) bool
	// seen, when set, is handed each held call's context.
	seen func(ctx context.Context)
}

func newHeldStore(inner release.Store) *heldStore {
	return &heldStore{inner: inner, gate: make(chan struct{}), firstCh: make(chan struct{})}
}

func (h *heldStore) init() {
	h.once.Do(func() {
		if h.gate == nil {
			h.gate = make(chan struct{})
		}
		if h.firstCh == nil {
			h.firstCh = make(chan struct{})
		}
	})
}

// hold is every call's entry: counted, then held until release.
func (h *heldStore) hold(ctx context.Context, op, key string) {
	h.init()
	if h.pass != nil && h.pass(op, key) {
		return
	}
	if h.onCall != nil {
		h.onCall(op, key)
	}
	if h.seen != nil {
		h.seen(ctx)
	}
	h.calls.Add(1)
	h.firstOne.Do(func() { close(h.firstCh) })
	<-h.gate
}

// release lets every held call and every later one through.
func (h *heldStore) release() {
	h.init()
	select {
	case <-h.gate:
	default:
		close(h.gate)
	}
}

// first is closed once any call has been made.
func (h *heldStore) first() <-chan struct{} { h.init(); return h.firstCh }

func (h *heldStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	h.hold(ctx, "get", key)
	if h.inner == nil {
		return nil, "", os.ErrNotExist
	}
	return h.inner.Get(ctx, key)
}

func (h *heldStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	h.hold(ctx, "put", key)
	if h.inner == nil {
		return "", nil
	}
	return h.inner.Put(ctx, key, body, ifMatch)
}

func (h *heldStore) List(ctx context.Context, prefix string) ([]string, error) {
	h.hold(ctx, "list", prefix)
	if h.inner == nil {
		return nil, nil
	}
	return h.inner.List(ctx, prefix)
}

func (h *heldStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	h.hold(ctx, "listdirs", prefix)
	if h.inner == nil {
		return nil, nil
	}
	return h.inner.ListDirs(ctx, prefix)
}

func (h *heldStore) Delete(ctx context.Context, key string) error {
	h.hold(ctx, "delete", key)
	if h.inner == nil {
		return nil
	}
	return h.inner.Delete(ctx, key)
}

// meshTestStoreOf is s as a release.Store (the test helpers take either a
// store or a wrapper).
func meshTestStoreOf(s interface{}) release.Store { return s.(release.Store) }

// unixNow is the current Unix time as JSON number text.
func unixNow() string { return strconv.FormatInt(time.Now().Unix(), 10) }
