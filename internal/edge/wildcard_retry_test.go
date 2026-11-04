package edge

import (
	"context"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"
)

func TestWildcardRetrySurvivesRefresh(t *testing.T) {
	for _, standDown := range []bool{false, true} {
		t.Run(map[bool]string{false: "issuer", true: "another-parent-stands-down"}[standDown], func(t *testing.T) {
			ca, requests := countingCA(t)
			w := newWildcardManager([]string{"demo.example.com"}, "", func() []string { return nil }, nil, "", autocert.DirCache(t.TempDir()), &fakeDNS{})
			w.directory = ca.URL
			now := time.Now()
			clock := func() time.Time { return now }
			w.refresh()
			if got := w.passWithClock(clock); got != time.Hour {
				t.Fatalf("failure delay = %s", got)
			}
			first := requests.Load()
			if first == 0 {
				t.Fatal("first order was not attempted")
			}
			// Startup refresh leaves a wake queued; later route refreshes do the same.
			<-w.wake
			if got := w.passWithClock(clock); got != time.Hour {
				t.Fatalf("queued refresh lost retry: %s", got)
			}
			now = now.Add(15 * time.Minute)
			if standDown {
				w.staticDomains = append(w.staticDomains, "other.example.com")
				w.issuer = func() (context.Context, bool) { return context.Background(), false }
			}
			w.refresh()
			<-w.wake
			delay := w.passWithClock(clock)
			if delay != 45*time.Minute {
				t.Fatalf("refresh delay = %s, want 45m", delay)
			}
			if got := requests.Load(); got != first {
				t.Fatalf("retried early: %d -> %d", first, got)
			}
			now = now.Add(delay)
			w.issuer = nil
			w.passWithClock(clock)
			if requests.Load() <= first {
				t.Fatal("no retry at the deadline without another refresh")
			}
		})
	}
}

type wildcardRetryDNS struct {
	fakeDNS
	check func(string) error
}

func (d *wildcardRetryDNS) checkZone(_ context.Context, name string) error { return d.check(name) }

func TestWildcardRetryDeadlines(t *testing.T) {
	t.Run("missing-zone", func(t *testing.T) {
		dns := &zoneCheckingDNS{}
		w := newWildcardManager([]string{"demo.example.com"}, "", func() []string { return nil }, nil, "", autocert.DirCache(t.TempDir()), dns)
		now := time.Now()
		clock := func() time.Time { return now }
		w.refresh()
		if got := w.passWithClock(clock); got != noZoneRetry {
			t.Fatalf("first delay: %s", got)
		}
		now = now.Add(time.Hour)
		w.refresh()
		if got := w.passWithClock(clock); got != noZoneRetry-time.Hour {
			t.Fatalf("refresh delay: %s", got)
		}
		if len(dns.checked) != 1 {
			t.Fatal("retried missing zone early")
		}
		now = now.Add(noZoneRetry - time.Hour)
		w.passWithClock(clock)
		if len(dns.checked) != 2 {
			t.Fatal("did not retry missing zone")
		}
		w.staticDomains = nil
		w.refresh()
		if got := w.passWithClock(clock); got != 12*time.Hour {
			t.Fatalf("removed parent still scheduled: %s", got)
		}
	})
	t.Run("other-order-overruns-deadline", func(t *testing.T) {
		now := time.Now()
		dns := &wildcardRetryDNS{check: func(name string) error {
			if name == "_acme-challenge.b.example.com" {
				now = now.Add(2 * time.Hour)
			}
			return context.DeadlineExceeded
		}}
		w := newWildcardManager([]string{"a.example.com", "b.example.com"}, "", func() []string { return nil }, nil, "", autocert.DirCache(t.TempDir()), dns)
		w.refresh()
		if got := w.passWithClock(func() time.Time { return now }); got != 0 {
			t.Fatalf("overdue parent must retry immediately: %s", got)
		}
	})
}

func TestWildcardRetryAfterIssuerStandDown(t *testing.T) {
	ca, requests := countingCA(t)
	w := newWildcardManager([]string{"demo.example.com"}, "", func() []string { return nil }, nil, "", autocert.DirCache(t.TempDir()), &fakeDNS{})
	w.directory = ca.URL
	now := time.Now()
	clock := func() time.Time { return now }
	w.refresh()
	w.passWithClock(clock)
	first := requests.Load()
	now = now.Add(time.Hour)
	w.issuer = func() (context.Context, bool) { return context.Background(), false }
	if delay := w.passWithClock(clock); delay != time.Hour {
		t.Fatalf("expired retry must not spin after losing issuer: %s", delay)
	}
	if requests.Load() != first {
		t.Fatal("non-issuer ordered a certificate")
	}
	w.issuer = nil
	w.passWithClock(clock)
	if requests.Load() <= first {
		t.Fatal("new issuer did not retry expired order")
	}
}
