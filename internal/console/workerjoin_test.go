package console

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// heldGetStore holds every Get until unblock closes, ignoring ctx, the way
// a stuck store call holds the relay's lease loop.
type heldGetStore struct {
	release.Store
	once    sync.Once
	entered chan struct{}
	unblock chan struct{}
}

func (h *heldGetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	h.once.Do(func() { close(h.entered) })
	<-h.unblock
	return nil, "", errors.New("held store")
}

// StartRelay returns only after its writer-lease loop has: cmd/console's
// stop waits for StartRelay, so a lease loop it left behind would run on
// past the stop's join and never be named. In a synctest bubble (the held
// store's channels are made inside it), synctest.Wait returns once every
// goroutine is durably blocked, so after the cancel StartRelay has either
// returned or is parked waiting for the writer, whatever the scheduling.
func TestStartRelayJoinsItsWriterLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := &heldGetStore{Store: release.NewDirStore(t.TempDir()), entered: make(chan struct{}), unblock: make(chan struct{})}
		s := &Server{cfg: Config{Releases: st, RelayRegions: []string{"eu-west-1"}}}
		ctx, cancel := context.WithCancel(context.Background())
		returned := make(chan struct{})
		go func() {
			defer close(returned)
			s.StartRelay(ctx)
		}()
		synctest.Wait()
		select {
		case <-st.entered:
		default:
			t.Fatal("the writer loop never read the lease")
		}
		cancel()
		synctest.Wait()
		select {
		case <-returned:
			close(st.unblock)
			t.Fatal("StartRelay returned while its writer loop was still in a store call")
		default:
		}
		close(st.unblock)
		<-returned // a StartRelay that never returns is a bubble deadlock, which fails the test
	})
}

// StartVerifyReader's channel closes when its tick goroutine ends, and at
// once when it starts none.
func TestStartVerifyReaderReportsItsEnd(t *testing.T) {
	srv, err := NewServer(Config{Releases: release.NewDirStore(t.TempDir())}, openTestStore(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := srv.StartVerifyReader(ctx, nil)
	select {
	case <-done:
		t.Fatal("closed while the tick runs")
	default:
	}
	select {
	case <-srv.StartVerifyReader(ctx, nil):
	default:
		t.Fatal("a second call, which starts nothing, did not close at once")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the tick did not end with its context")
	}
}
