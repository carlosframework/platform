package edge_test

import (
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
)

func TestBackhaulConnectFallback(t *testing.T) {
	for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			svc, rt, bucket, _ := backhaulHeldService(t, "betty")
			s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
			s.EchoHolder(t)
			failed := s.FailBackhaulDial(t, false)
			payload := ""
			if method != "GET" {
				payload = "send this once"
			}
			status, _, body := s.Request(t, method, "/", payload)
			if status != 200 || body != method+"|"+payload {
				t.Fatalf("fallback: %d %q, want intact %s body at second box", status, body, method)
			}
			if a, b := s.Counts(); a != 0 || b != 1 || failed.Load() != 1 {
				t.Fatalf("requests=%d/%d failed dials=%d, want 0/1 and 1", a, b, failed.Load())
			}
			status, _, body = s.Request(t, method, "/", payload)
			if status != 200 || body != method+"|"+payload || failed.Load() != 1 {
				t.Fatalf("suspect preference: %d %q failed dials=%d", status, body, failed.Load())
			}
		})
	}
}

func TestBackhaulNoFallbackAfterConnect(t *testing.T) {
	svc, rt, bucket, _ := backhaulHeldService(t, "betty")
	s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
	failed := s.FailBackhaulAfterConnect(t)
	for i := int64(1); i <= 2; i++ {
		status, _, body := s.Request(t, "POST", "/", "once")
		if status != 502 {
			t.Fatalf("after connect: %d %q, want 502", status, body)
		}
		if _, b := s.Counts(); b != 0 || failed.Load() != i {
			t.Fatalf("holder requests=%d dials=%d, want 0 and %d; no retry or suspicion after connect", b, failed.Load(), i)
		}
	}
}

func TestBackhaulFallbackAttemptBound(t *testing.T) {
	t.Run("fallback cannot follow", func(t *testing.T) {
		svc, rt, bucket, second := backhaulHeldService(t, "betty")
		s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
		s.HolderActivator(t, second("annie"), rt)
		failed := s.FailBackhaulDial(t, false)
		status, headers, body := s.Request(t, "GET", "/", "")
		if status != 503 || headers.Get("X-Carlos-Holder") != "annie" {
			t.Fatalf("second answer: %d %v %q", status, headers, body)
		}
		if a, b := s.Counts(); a != 0 || b != 1 || failed.Load() != 1 {
			t.Fatalf("requests=%d/%d failed dials=%d, want two attempts total", a, b, failed.Load())
		}
	})
	t.Run("follow cannot fall back", func(t *testing.T) {
		// Today's 502 with the sender hold off; the hold's twin is below.
		edge.SetBackhaulHoldFor(t, 0)
		svc, rt, bucket, _ := backhaulHeldService(t, "betty")
		s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
		failed := s.FailBackhaulDial(t, true)
		status, _, body := s.Request(t, "GET", "/", "")
		if status != 502 {
			t.Fatalf("second answer: %d %q", status, body)
		}
		if a, b := s.Counts(); a != 1 || b != 0 || failed.Load() != 1 {
			t.Fatalf("requests=%d/%d failed dials=%d, want two attempts total", a, b, failed.Load())
		}
	})
	t.Run("two dial failures", func(t *testing.T) {
		edge.SetBackhaulHoldFor(t, 0)
		svc, rt, bucket, _ := backhaulHeldService(t, "betty")
		s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
		first, second := s.FailBackhaulDial(t, false), s.FailBackhaulDial(t, true)
		status, _, body := s.Request(t, "POST", "/", "once")
		if status != 502 || first.Load() != 1 || second.Load() != 1 {
			t.Fatalf("answer=%d %q dials=%d/%d, want 502 and 1/1", status, body, first.Load(), second.Load())
		}
	})
}

// The hold's twin of TestBackhaulFallbackAttemptBound (hub HA spec §3.5):
// the second and last attempt's destination refuses too, and is held
// (there is no attempt left to fall back with) until the bound, then
// 503 backhaul-unreachable. Its tries are connections, not attempts:
// each box was one attempt, the first box was dialled once, the second
// more than once.
func TestBackhaulFallbackAttemptBoundHeld(t *testing.T) {
	for _, tc := range []struct {
		name, method string
		fallback     bool
	}{
		{"follow cannot fall back", "GET", false},
		{"two dial failures", "POST", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			edge.SetBackhaulHoldFor(t, time.Second)
			svc, rt, bucket, _ := backhaulHeldService(t, "betty")
			s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
			second := s.FailBackhaulDial(t, true)
			var first interface{ Load() int64 }
			if tc.fallback {
				first = s.FailBackhaulDial(t, false)
			}
			body := ""
			if tc.method == "POST" {
				body = "once"
			}
			status, headers, got := s.Request(t, tc.method, "/", body)
			if status != 503 || headers.Get("X-Carlos-Answer") != "backhaul-unreachable" || headers.Get("Retry-After") != "5" {
				t.Fatalf("answer=%d %v %q, want 503 backhaul-unreachable", status, headers, got)
			}
			a, b := s.Counts()
			if tc.fallback && (a != 0 || first.Load() != 1) {
				t.Fatalf("first box requests=%d dials=%d, want one attempt there, not held (it had a fallback)", a, first.Load())
			}
			if !tc.fallback && a != 1 {
				t.Fatalf("first box requests=%d, want the first attempt answered there", a)
			}
			if b != 0 || second.Load() < 2 {
				t.Fatalf("second box requests=%d dials=%d, want the second attempt held through several tries", b, second.Load())
			}
		})
	}
}

func TestBackhaulRememberedConnectFallback(t *testing.T) {
	svc, rt, bucket, _ := backhaulHeldService(t, "betty")
	s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
	if status, _, _ := s.Request(t, "GET", "/", ""); status != 200 {
		t.Fatal(status)
	}
	s.FirstApp(t)
	failed := s.FailBackhaulDial(t, true)
	status, _, body := s.Request(t, "POST", "/", "once")
	if status != 200 || body != "first|"+rt.Host+"|/" {
		t.Fatalf("normal home fallback: %d %q", status, body)
	}
	s.Request(t, "POST", "/", "once")
	if a, b := s.Counts(); a != 3 || b != 1 || failed.Load() != 1 {
		t.Fatalf("requests=%d/%d failed dials=%d, want 3/1 and 1", a, b, failed.Load())
	}
}

func TestBackhaulSuspectExpires(t *testing.T) {
	svc, rt, bucket, _ := backhaulHeldService(t, "betty")
	s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
	failed := s.FailBackhaulDial(t, false)
	for i := 0; i < 2; i++ {
		if status, _, _ := s.Request(t, "GET", "/", ""); status != 200 {
			t.Fatal(status)
		}
	}
	if failed.Load() != 1 {
		t.Fatalf("suspect dialed %d times", failed.Load())
	}
	s.ExpireBackhaulSuspects()
	if status, _, _ := s.Request(t, "GET", "/", ""); status != 200 {
		t.Fatal(status)
	}
	if failed.Load() != 2 {
		t.Fatalf("expired suspect dialed %d times, want 2", failed.Load())
	}
}

func TestBackhaulTLSConnectFallback(t *testing.T) {
	svc, rt, bucket, _ := backhaulHeldService(t, "betty")
	s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
	s.EchoHolder(t)
	s.FirstTLSFailure()
	status, _, body := s.Request(t, "POST", "/", "once")
	if status != 200 || body != "POST|once" {
		t.Fatalf("TLS fallback: %d %q", status, body)
	}
	if a, b := s.Counts(); a != 0 || b != 1 {
		t.Fatalf("requests=%d/%d", a, b)
	}
	// A certificate that does not verify is the box's verdict on this
	// name, not a failure to reach it: the box is not held suspect.
	if s.BackhaulSuspect("annie") {
		t.Fatal("a TLS verification failure marked the box backhaul-suspect")
	}
}

func TestBackhaulFallbackViewRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		value       any
		claim       bool
	}{
		{"region", "region", "other", false}, {"placement", "placement", "elsewhere", false},
		{"null placement", "placement", nil, false}, {"bucket", "data_bucket", "other", false},
		{"key", "secrets_key_fp", "other", false}, {"booting", "box_role", "booting", false},
		{"unadmitted", "admitted", false, false}, {"drained", "drained", true, false},
		{"stale", "generation", time.Now().Add(-16 * time.Minute).Format(time.RFC3339), false},
		{"future", "generation", time.Now().Add(2 * time.Minute).Format(time.RFC3339), false},
		{"no dial", "eip", "", false}, {"no claim", "hosts", map[string]any{}, false},
		{"other account", "account", "other", true}, {"other app", "app", "other", true},
		{"other class", "alias", true, true}, {"other target", "target_host", "other.test", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// No alternative, so the sender would hold: off here, for
			// today's 502 at once (TestBackhaulHold* cover the hold).
			edge.SetBackhaulHoldFor(t, 0)
			svc, rt, bucket, _ := backhaulHeldService(t, "betty")
			s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
			if tc.claim {
				s.RetryHolderClaim(t, tc.field, tc.value)
			} else {
				s.HolderFile(t, tc.field, tc.value)
			}
			failed := s.FailBackhaulDial(t, false)
			for i := int64(1); i <= 2; i++ {
				status, _, body := s.Request(t, "POST", "/", "once")
				if status != 502 {
					t.Fatalf("no eligible fallback: %d %q", status, body)
				}
				if a, b := s.Counts(); a != 0 || b != 0 || failed.Load() != i {
					t.Fatalf("requests=%d/%d failed dials=%d, want only remaining claim on request %d", a, b, failed.Load(), i)
				}
			}
		})
	}
}

func TestBackhaulConnectFallbackUpgrade(t *testing.T) {
	svc, rt, bucket, _ := backhaulHeldService(t, "betty")
	s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
	failed := s.FailBackhaulDial(t, false)
	s.Upgrade(t)
	if a, b := s.Counts(); a != 0 || b != 1 || failed.Load() != 1 {
		t.Fatalf("requests=%d/%d failed dials=%d", a, b, failed.Load())
	}
}

func TestBackhaulNoFallbackAfterWrite(t *testing.T) {
	for _, method := range []string{"GET", "POST"} {
		t.Run(method, func(t *testing.T) {
			svc, rt, bucket, _ := backhaulHeldService(t, "betty")
			s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
			s.FirstApp(t)
			calls, written := s.FailBackhaulAfterWrite(t)
			status, _, body := s.Request(t, method, "/", "")
			if status != 502 || calls.Load() != 1 || written.Load() == 0 {
				t.Fatalf("answer=%d %q dials=%d bytes=%d", status, body, calls.Load(), written.Load())
			}
			if _, b := s.Counts(); b != 0 {
				t.Fatalf("holder requests=%d after request bytes sent", b)
			}
		})
	}
}
