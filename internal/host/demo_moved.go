package host

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

var armedDemoMovedReader atomic.Bool

// The existing tick owns this reader. Unchanged generations never age into
// another bucket read. Only transport failures retry, at the shared backstop.
type demoMovedReader struct {
	watch      *release.ChangeWatch
	generation uint64
	loaded     bool
	retryAt    time.Time
}

func newDemoMovedReader(w *release.ChangeWatch) *demoMovedReader {
	if w == nil {
		return nil
	}
	return &demoMovedReader{watch: w}
}
func (d *demoMovedReader) pass(ctx context.Context, s release.Store, reg *registry.Registry, pub ed25519.PublicKey, now time.Time) error {
	if d == nil {
		return nil
	}
	gen, known := d.watch.Gen(democlaim.MovedKey)
	if !known || d.loaded && d.generation == gen {
		return nil
	}
	if now.Before(d.retryAt) {
		return nil
	}
	wire, _, err := s.Get(ctx, democlaim.MovedKey)
	if errors.Is(err, os.ErrNotExist) {
		d.generation, d.loaded = gen, true
		return nil
	}
	if err != nil {
		d.retryAt = now.Add(release.ChangeIndexBackstop)
		return err
	}
	d.retryAt = time.Time{}
	// Verification, monotonicity and local CAS failures cannot be repaired by
	// fetching the same object again. Preserve the mapping and consume this view.
	d.generation, d.loaded = gen, true
	return installDemoMoved(reg, pub, wire, now)
}
func installDemoMoved(reg *registry.Registry, pub ed25519.PublicKey, wire []byte, now time.Time) error {
	if reg == nil {
		return democlaim.ErrMoved
	}
	next, err := democlaim.VerifyMoved(pub, wire)
	if err != nil {
		return err
	}
	previous, err := reg.DemoMoved()
	if err != nil {
		return err
	}
	if bytes.Equal(previous, wire) {
		return nil
	}
	if len(previous) > 0 {
		old, err := democlaim.VerifyMoved(pub, previous)
		if err != nil {
			return err
		}
		if !democlaim.MovedMonotonic(old, next, now.Unix()) {
			return democlaim.ErrMoved
		}
	}
	return reg.CompareDemoMoved(previous, wire)
}
