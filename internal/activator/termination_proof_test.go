package activator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/termfence"
)

func TestTerminationProofWiring(t *testing.T) {
	for _, mode := range []string{"visitor", "due", "finalizer"} {
		t.Run(mode, func(t *testing.T) {
			logs := captureLog(t)
			s, req := haAdoptionFixture(t)
			s.b.Cfg.Region = "eu-west-1"
			ctx := context.Background()
			body, _ := json.Marshal(hafresh.Lock{Generation: 5, Owner: heldByB, ExpiresAt: time.Now().Add(-time.Hour)})
			putLockFor(t, s.b, s.rt, body)
			var err error
			req.Observed, err = lease.ReadLock(ctx, s.b.Cfg.Bucket, s.b.Cfg.hibernatePrefix(s.rt.Host), s.b.Cfg.Region)
			if err != nil {
				t.Fatal(err)
			}
			fallbacks, resolves := 0, 0
			s.b.OwnerTerminated = func(context.Context, string) (bool, error) { fallbacks++; return false, nil }
			s.b.TerminationProofs = &lease.TerminationProofAdapter{Cache: &termfence.ProofCache{}, Resolve: func(context.Context, string, string) (termfence.ProofIdentity, error) {
				resolves++
				return termfence.ProofIdentity{}, errors.New("unverified")
			}, Lifetime: func(context.Context, string, string, string) (string, error) { return req.Lifetime, nil }}
			before := len(s.fx.Requests())
			if mode == "finalizer" {
				got, err := s.a.AdoptHost(ctx, s.rt, req)
				if got != Deferred || err == nil {
					t.Fatalf("finalizer=%v %v", got, err)
				}
			} else {
				if mode == "due" {
					ctx = context.WithValue(ctx, dutyContextKey{}, dutyRestriction{allow: func(hafresh.View) error { return nil }})
				}
				held, err := s.b.Acquire(ctx, s.rt)
				if held != nil {
					_ = held.Release(ctx)
				}
				if err == nil {
					t.Fatal("unverified identity granted acquire")
				}
			}
			if fallbacks != 0 || resolves != 1 {
				t.Fatalf("fallbacks=%d resolves=%d", fallbacks, resolves)
			}
			cause := "visitor"
			if mode == "finalizer" {
				cause = "departure-finalize"
			}
			if !strings.Contains(logs.String(), "ALERT") || !strings.Contains(logs.String(), "cause="+cause) {
				t.Fatalf("missing refusal telemetry: %s", logs)
			}
			for _, r := range s.fx.Requests()[before:] {
				if strings.HasPrefix(r, "PUT ") {
					t.Fatal("refusal wrote", r)
				}
			}
		})
	}
}

func TestTerminationProofUnboundTakeover(t *testing.T) {
	for _, mode := range []string{"expired", "unexpired", "lifetime", "adapter"} {
		t.Run(mode, func(t *testing.T) {
			expiry := time.Now().Add(-time.Hour)
			if mode == "unexpired" {
				expiry = time.Now().Add(time.Hour)
			}
			oracle := &terminatedOracle{yes: map[string]bool{"i-b": true}}
			b, rt, _ := takeoverBackend(t, expiry, oracle)
			b.Cfg.Region = "eu-west-1"
			logs := captureLog(t)
			b.TerminationProofs = &lease.TerminationProofAdapter{Cache: &termfence.ProofCache{}, Resolve: func(context.Context, string, string) (termfence.ProofIdentity, error) {
				return termfence.ProofIdentity{}, termfence.ErrProofUnbound
			}, Lifetime: func(context.Context, string, string, string) (string, error) {
				if mode == "lifetime" {
					return "wrong", nil
				}
				return haFixOf(b).lifetime, nil
			}}
			if mode == "adapter" {
				b.TerminationProofs.Cache = nil
			}
			held, err := b.Acquire(t.Context(), rt)
			if held != nil {
				releaseHALease(t, held)
			}
			if (err == nil) != (mode == "expired") {
				t.Fatalf("acquire: %v", err)
			}
			want := 0
			if mode == "expired" {
				want = 1
			}
			if len(oracle.calls()) != want {
				t.Fatalf("calls: %v", oracle.calls())
			}
			if mode == "lifetime" || mode == "adapter" {
				if !strings.Contains(logs.String(), "ALERT") {
					t.Fatalf("silent refusal: %s", logs)
				}
			}
		})
	}
}
