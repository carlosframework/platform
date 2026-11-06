package demobuild

import "context"

// AcquireSnapshot excludes builds and purges for the entire export, including
// response delivery and cleanup. A failed reap poisons build admission too.
func (w *Worker) AcquireSnapshot(ctx context.Context) (func(bool), error) {
	if w == nil || !w.buildPurge.TryLock() {
		return nil, ErrBuild
	}
	if !w.available() || ctx.Err() != nil || w.proof == nil || w.proof(ctx) != nil {
		w.buildPurge.Unlock()
		return nil, ErrBuild
	}
	select {
	case w.slots <- struct{}{}:
	default:
		w.buildPurge.Unlock()
		return nil, ErrBuild
	}
	return func(clean bool) {
		if !clean {
			w.mu.Lock()
			w.snapshotPoisoned = true
			w.mu.Unlock()
		}
		<-w.slots
		w.buildPurge.Unlock()
	}, nil
}

// RecoverSnapshots keeps build admission closed until snapshot-specific recovery
// proves the helper stopped and removes its scratch. Build cleanup cannot do so.
func (w *Worker) RecoverSnapshots(ctx context.Context, reap func(context.Context) error) error {
	if !w.buildPurge.TryLock() {
		return ErrBuild
	}
	defer w.buildPurge.Unlock()
	err := reap(ctx)
	w.mu.Lock()
	w.snapshotPoisoned = err != nil
	w.mu.Unlock()
	return err
}
