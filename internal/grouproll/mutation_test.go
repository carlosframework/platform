//go:build linux || darwin

package grouproll

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestRequiredMutations ports the script's test_ten_required_mutations
// (scripts/region_group_roll_test.py:2622): each source mutation becomes an
// executor hook (the engine's unexported seams), an injected decider, the
// adapter's phase mapping or the lock seam, and each must fail the
// scenario the script names.
func TestRequiredMutations(t *testing.T) {
	// call journals and sends an extra provider operation, as the
	// mutants' inserted self.call lines do.
	call := func(ctx context.Context, e *Engine, op string, args map[string]any, send func() (any, error)) {
		e.call(ctx, op, args, time.Time{}, func(context.Context, func(string)) (any, error) { return send() })
	}
	complete := func(h *harness, result string) func(ctx context.Context, e *Engine) {
		return func(ctx context.Context, e *Engine) {
			args := map[string]any{"iid": fakeIID, "hook": h.c.Hook, "result": result}
			call(ctx, e, "complete", args, func() (any, error) { return h.f.complete(fakeIID, result) })
		}
	}
	cases := []struct {
		name     string
		mutate   func(h *harness)
		scenario func(h *harness) error
	}{
		{"decrement=false", func(h *harness) { h.seams.noDecrement = true }, scenarioStandbyRollOrder},
		{"permit-before-Standby", func(h *harness) {
			h.seams.beforeEnter = func(ctx context.Context, e *Engine) {
				e.box(ctx, fakeIID, "permit", BoxArgs{Permit: map[string]any{}})
			}
		}, scenarioStandbyRollOrder},
		{"blind desired reset", func(h *harness) {
			h.seams.afterExit = func(ctx context.Context, e *Engine) {
				n := e.hInt("n")
				call(ctx, e, "desired", map[string]any{"value": n}, func() (any, error) {
					w, err := h.f.RaiseDesired(ctx, n)
					return writeMap(w), err
				})
			}
		}, scenarioStandbyRollOrder},
		{"exit-on-timeout", func(h *harness) {
			h.seams.beforeAlert = func(ctx context.Context, e *Engine) {
				call(ctx, e, "exit", map[string]any{"iid": fakeIID}, func() (any, error) {
					w, err := h.f.Unpark(ctx, fakeIID)
					return writeMap(w), err
				})
			}
		}, scenarioStandbySharedOutage},
		{"ignored transaction lock", func(h *harness) {
			old := flockGroup
			flockGroup = func(*os.File) error { return nil }
			h.t.Cleanup(func() { flockGroup = old })
		}, scenarioLockRefusesSecondWriter},
		{"tool sends CONTINUE on Pending:Wait", func(h *harness) { h.seams.onDiverged = complete(h, "CONTINUE") },
			func(h *harness) error { return scenarioHookDivergence(h, true) }},
		{"tool sends ABANDON", func(h *harness) { h.seams.onDiverged = complete(h, "ABANDON") },
			func(h *harness) error { return scenarioHookDivergence(h, true) }},
		{"divergence not flagged", func(h *harness) { h.seams.skipDivergence = true },
			func(h *harness) error { return scenarioHookDivergence(h, true) }},
		{"terminated member recorded as pass", func(h *harness) {
			h.classify = func(f Facts) Decision {
				if d := Classify(f); d.Action == "failed" && d.Reason == "lost_member" {
					return Decision{Action: "finish-return"}
				}
				return Classify(f)
			}
		}, scenarioDefaultAbandon},
		{"PreInService as InService", func(h *harness) {
			h.f.phase = func(raw string) Phase {
				if raw == "PreInService" {
					return Serving
				}
				return fakePhase(raw)
			}
		}, scenarioPreInService},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The unmutated scenario passes.
			clean := newHarness(t, 2)
			clean.f.collect = true
			if err := c.scenario(clean); err != nil {
				t.Fatalf("scenario fails without the mutation: %v", err)
			}
			h := newHarness(t, 2)
			h.f.collect = true
			c.mutate(h)
			err := func() (err error) {
				defer func() {
					if r := recover(); r != nil {
						err = fmt.Errorf("panicked: %v", r)
					}
				}()
				return c.scenario(h)
			}()
			if err == nil {
				t.Fatalf("%s survived", c.name)
			}
			t.Logf("mutation caught: %s: %v", c.name, err)
		})
	}
}

// TestDR4LockMutation: a DR-4 roll that never sweeps the locks (the
// script's behaviour, V13) restarts a lease-holding member, and the roll
// simulation's apply audit catches it within 100 seeds.
func TestDR4LockMutation(t *testing.T) {
	base := stateRoot(t)
	for seed := int64(0); seed < 100; seed++ {
		_, err := runSeedWith(t, base, seed, nil, func(h *harness) { h.seams.skipDR4Locks = true })
		if err == nil {
			continue
		}
		first := strings.SplitN(strings.TrimPrefix(err.Error(), fmt.Sprintf("seed=%d: ", seed)), "\n", 2)[0]
		if first != "apply while a lock names the member under DR-4" {
			t.Fatalf("mutant failed on another audit: %v", err)
		}
		t.Logf("DR-4 lock mutation caught: seed %d: %s", seed, first)
		return
	}
	t.Fatal("skipping the DR-4 lock sweeps survived the simulation")
}

// TestDepartMutations: the planned handovers' required mutants, each an
// executor seam, must fail the depart simulation's audits within 100
// seeds, on the audit that names it.
func TestDepartMutations(t *testing.T) {
	base := stateRoot(t)
	mutants := []struct {
		name   string
		mutate func(s *departSim)
		audit  string
	}{
		{"terminate with decrement", func(s *departSim) {
			s.h.seams.terminateDecrement = func(_ context.Context, iid string) (WriteResult, error) {
				return s.f.terminateDecrement(iid)
			}
		}, "terminate with decrement|desired lowered other than by Park|H4 violated"},
		{"provider lowers desired on terminate (audit control)", func(s *departSim) { s.lowersOnTerminate = true },
			"desired lowered other than by Park"},
		{"fence removed before terminate (audit control)", func(s *departSim) {
			none := ""
			s.fenceBeforeTerminate = &none
		}, "terminate without this transaction's fence"},
		{"fence swapped before terminate (audit control)", func(s *departSim) {
			other := "other-tx"
			s.fenceBeforeTerminate = &other
		}, "terminate without this transaction's fence"},
		{"terminate before edge stop", func(s *departSim) { s.h.seams.terminateFirst = true },
			"terminate before edge stop"},
		{"skip the second sweep", func(s *departSim) { s.h.seams.skipSecondSweep = true },
			"terminate without an empty second sweep"},
		{"unpark on unknown drain status", func(s *departSim) { s.h.seams.unparkUnknownDrain = true },
			"unpark while the drain may be moving|unpark while the move runs"},
		{"restore desired before the terminate check", func(s *departSim) { s.h.seams.restoreDesiredEarly = true },
			"desired raised before the terminate check"},
		{"accept a drain whose result is not ok", func(s *departSim) { s.h.seams.acceptDrainResult = true },
			"terminate without the agent's finished drain"},
	}
	for _, m := range mutants {
		t.Run(m.name, func(t *testing.T) {
			for seed := int64(0); seed < 100; seed++ {
				_, err := runDepartSeed(t, base, seed, m.mutate)
				if err == nil {
					continue
				}
				first := strings.SplitN(strings.TrimPrefix(err.Error(), fmt.Sprintf("seed=%d: ", seed)), "\n", 2)[0]
				if !regexp.MustCompile(m.audit).MatchString(first) {
					t.Fatalf("mutant failed on another audit: %v", err)
				}
				t.Logf("depart mutation caught: %s: seed %d: %s", m.name, seed, first)
				return
			}
			t.Fatalf("%s survived the depart simulation", m.name)
		})
	}
}
