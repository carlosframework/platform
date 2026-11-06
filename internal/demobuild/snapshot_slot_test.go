package demobuild

import (
	"context"
	"testing"
)

func TestDemoClaimExportBuilderSlot(t *testing.T) {
	w := &Worker{ready: true, slots: make(chan struct{}, 2), proof: func(context.Context) error { return nil }}
	w.buildPurge.RLock()
	if release, e := w.AcquireSnapshot(t.Context()); e == nil {
		release(true)
		t.Fatal("export overlapped build")
	}
	w.buildPurge.RUnlock()
	release, e := w.AcquireSnapshot(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	if w.buildPurge.TryRLock() {
		w.buildPurge.RUnlock()
		t.Fatal("build overlapped export")
	}
	if r, e := w.AcquireSnapshot(t.Context()); e == nil {
		r(true)
		t.Fatal("second export admitted")
	}
	release(true)
	release, e = w.AcquireSnapshot(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	release(false)
	if w.available() {
		t.Fatal("failed snapshot cleanup did not poison builder")
	}
}

func TestDemoClaimSnapshotPoisonSurvivesBuildRecovery(t *testing.T) {
	buildCleanups := 0
	w := &Worker{ready: true, slots: make(chan struct{}, 1), proof: func(context.Context) error { return nil }, retryCleanup: func(context.Context) error { buildCleanups++; return nil }}
	release, err := w.AcquireSnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	release(false)
	if err := w.recoverPurge(t.Context()); err == nil || w.available() {
		t.Fatal("build cleanup cleared poison without proving the snapshot stopped")
	}
	if buildCleanups != 0 {
		t.Fatal("snapshot recovery used build cleanup")
	}
	if err := w.RecoverSnapshots(t.Context(), func(context.Context) error { return ErrBuild }); err == nil || w.available() {
		t.Fatal("failed snapshot reap reopened builds")
	}
	// Independent build poison must survive successful snapshot recovery too.
	w.poisoned = true
	if err := w.RecoverSnapshots(t.Context(), func(ctx context.Context) error {
		if release, err := w.AcquireSnapshot(ctx); err == nil {
			release(true)
			t.Fatal("export overlapped recovery")
		}
		if w.available() {
			t.Fatal("builds admitted before snapshot reap completed")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if w.available() {
		t.Fatal("snapshot recovery cleared independent build poison")
	}
	if err := w.recoverPurge(t.Context()); err != nil || !w.available() || buildCleanups != 1 {
		t.Fatal("recovery did not reopen after both cleanups", err, buildCleanups)
	}
}
