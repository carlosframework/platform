package demobuild

import (
	"context"
	"testing"
)

func TestDemoInitializationRetriesTransientProbe(t *testing.T) {
	w := &Worker{}
	calls := 0
	probe := func(context.Context) error {
		calls++
		if calls == 1 {
			return ErrBuild
		}
		return nil
	}
	if err := w.initialize(t.Context(), probe); err == nil || w.available() {
		t.Fatal("failed probe opened readiness")
	}
	if err := w.initialize(t.Context(), probe); err != nil || !w.available() || calls != 2 {
		t.Fatalf("retry: calls=%d ready=%v err=%v", calls, w.available(), err)
	}
	if err := w.initialize(t.Context(), probe); err != nil || calls != 2 {
		t.Fatal("successful probe repeated")
	}
}
