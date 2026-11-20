package activator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- replicate before start (#1290) ------------------------------------------
//
// Nothing that can write the database starts before the lease protects it
// (spec 2026-11-19-replicate-before-start.md): protect comes after the
// restore and before the seed and the process.

// fakeProtectErrs is what each backend's leases answer to ProtectStart.
var fakeProtectErrs sync.Map // *fakeBackend -> error

// ProtectStart is startProtector: it records "protect" in the order log
// and answers the backend's fakeProtectErrs entry.
func (l *fakeLease) ProtectStart(string) error {
	if l.b == nil {
		return nil
	}
	l.b.record("protect")
	if err, ok := fakeProtectErrs.Load(l.b); ok {
		return err.(error)
	}
	return nil
}

func TestWakeProtectsTheDatabaseBeforeAnythingStarts(t *testing.T) {
	a, b, _, _ := testActivator(t, time.Minute)
	b.restoreFresh = true
	// Each Replicate goes into the order log too.
	b.repWrap = func(r *fakeRep) Rep {
		b.record("replicate")
		return r
	}
	rt := testRoute("protect.example.com")
	rt.Seed = `["seed"]`
	release, err := a.beginRequest(context.Background(), rt)
	if err != nil {
		t.Fatalf("beginRequest: %v", err)
	}
	release()
	ev := b.events()
	r, p, s, st, rep := indexOf(ev, "restore"), indexOf(ev, "protect"), indexOf(ev, "seed"), indexOf(ev, "start:instance"), indexOf(ev, "replicate")
	if r == -1 || p == -1 || s == -1 || st == -1 || rep == -1 || !(r < p && p < s && s < st && st < rep) {
		t.Fatalf("order %v, want restore < protect < seed < start:instance < replicate", ev)
	}
}

func TestWakeThatCannotProtectStartsNothing(t *testing.T) {
	a, b, _, _ := testActivator(t, time.Minute)
	fakeProtectErrs.Store(b, errors.New("pin refused"))
	t.Cleanup(func() { fakeProtectErrs.Delete(b) })
	rt := testRoute("unprotected.example.com")
	if _, err := a.beginRequest(context.Background(), rt); err == nil || !strings.Contains(err.Error(), "pin refused") {
		t.Fatalf("beginRequest: %v, want the protection's refusal", err)
	}
	b.mu.Lock()
	starts, releases := b.starts, b.releases
	b.mu.Unlock()
	if starts != 0 {
		t.Fatalf("%d starts after a refused protection, want 0", starts)
	}
	if releases != 1 {
		t.Fatalf("%d lease releases, want 1", releases)
	}
}
