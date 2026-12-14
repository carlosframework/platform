package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// heldAppsList holds the apps/ listing until let is closed: a big bucket's
// listing, longer than any start should wait.
type heldAppsList struct {
	release.Store
	listing chan struct{}
	let     chan struct{}
}

func (h *heldAppsList) List(ctx context.Context, prefix string) ([]string, error) {
	if prefix == "apps/" {
		close(h.listing)
		select {
		case <-h.let:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return h.Store.List(ctx, prefix)
}

// TestStartDoesNotWaitOutASlowHostsCheck (#1948): the console listens only
// once startHostsCheck has returned, so a check that outlasts the start
// must not hold it for longer than a few seconds. The check goes on, as a
// worker a stop joins. That creates are refused (S5) until it passes is
// TestStartupCheckSlowListingResumesCreatesAtOnce in internal/console.
func TestStartDoesNotWaitOutASlowHostsCheck(t *testing.T) {
	root := t.TempDir()
	store := &heldAppsList{Store: release.NewDirStore(root), listing: make(chan struct{}), let: make(chan struct{})}
	if _, err := provision.WriteHostsState(context.Background(), store, provision.HostsState{Mode: provision.HostsModeActive}, ""); err != nil {
		t.Fatal(err)
	}
	st, err := console.Open(filepath.Join(root, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv, err := console.NewServer(console.Config{Releases: store}, st)
	if err != nil {
		t.Fatal(err)
	}
	work := newWorkers(context.Background(), time.Now)
	defer work.cancel()

	began := time.Now()
	startHostsCheck(work, srv)
	if took := time.Since(began); took > 12*time.Second {
		t.Fatalf("the start waited %s for the check, want about %s", took, hostsCheckStartWait)
	}
	select {
	case <-store.listing:
	case <-time.After(30 * time.Second):
		t.Fatal("the check never reached the apps/ listing: nothing was tested")
	}
	done := work.run.done()
	select {
	case <-done:
		t.Fatal("the check ended, or was never a worker, while its listing was held")
	default:
	}

	close(store.let)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the check did not finish once its listing answered")
	}
}
