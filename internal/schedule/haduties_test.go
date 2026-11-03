package schedule

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

func TestHADutyTickAge(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		age        time.Duration
		advance    bool
	}{
		{"young", "schedule", 15*time.Minute - time.Second, false},
		{"boundary", "schedule", 15 * time.Minute, true},
		{"local denied owner", "schedule", time.Hour, false},
		{"once", "once", time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &fakeDeliverer{status: 204}
			reg, r := runnerFixture(t, d)
			now := time.Now().Truncate(time.Second)
			r.Now = func() time.Time { return now }
			row := registry.Timer{Host: "a.bab.oncarlos.com", Name: "tick", Kind: tc.kind, Spec: "cron * * * * *", Path: "/job", NextAt: now.Add(-tc.age).Unix(), DueAt: now.Add(-tc.age).Unix()}
			if tc.kind == "once" {
				row.Spec = "at " + strconv.FormatInt(now.Add(-tc.age).Unix(), 10)
			}
			if err := reg.UpsertTimer(row); err != nil {
				t.Fatal(err)
			}
			before, err := reg.GetTimer(row.Host, row.Name)
			if err != nil {
				t.Fatal(err)
			}
			tokens := 0
			r.Token = func(string) (string, error) { tokens++; return "token", nil }
			r.WithDuty = func(context.Context, registry.Route, func(context.Context) error) error {
				if tc.name == "local denied owner" {
					return ErrDutyDeferred
				}
				return ErrDutyNotOwner
			}
			r.Tick(context.Background())
			r.wait()
			after, err := reg.GetTimer(row.Host, row.Name)
			if err != nil {
				t.Fatal(err)
			}
			if tokens != 0 || len(d.calls) != 0 {
				t.Fatalf("tokens=%d deliveries=%d", tokens, len(d.calls))
			}
			if (after.NextAt > before.NextAt) != tc.advance {
				t.Fatalf("before=%+v after=%+v", before, after)
			}
			if after.LastAt != before.LastAt || after.LastStatus != before.LastStatus || after.Attempts != 0 {
				t.Fatalf("recorded false delivery: %+v", after)
			}
		})
	}
}

func TestHADutyRegistrationGuard(t *testing.T) {
	reg, r := runnerFixture(t, &fakeDeliverer{})
	now := time.Now()
	r.Now = func() time.Time { return now }
	row := registry.Timer{Host: "a.bab.oncarlos.com", Name: "tick", Kind: "schedule", Spec: "cron * * * * *", Path: "/job", NextAt: now.Add(-time.Hour).Unix()}
	if err := reg.UpsertTimer(row); err != nil {
		t.Fatal(err)
	}
	old, _ := reg.GetTimer(row.Host, row.Name)
	replacement := row
	replacement.NextAt = now.Add(time.Hour).Unix()
	if err := reg.UpsertTimer(replacement); err != nil {
		t.Fatal(err)
	}
	if changed, err := reg.AdvanceDutyTimer(*old, now.Add(time.Minute).Unix()); err != nil || changed {
		t.Fatalf("new registration overwritten: %v %v", changed, err)
	}
	current, _ := reg.GetTimer(row.Host, row.Name)
	if changed, err := reg.MarkTimerFired(current.Host, current.Name, current.Registration, 0, "", 0, 0, current.NextAt+1, current.DueAt+1); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if changed, err := reg.AdvanceDutyTimer(*current, current.NextAt+60); err != nil || changed {
		t.Fatalf("new occurrence overwritten: %v %v", changed, err)
	}
}

func TestHADutyWakeFailureBackoff(t *testing.T) {
	reg, r := runnerFixture(t, &fakeDeliverer{})
	now := time.Date(2026, time.November, 3, 12, 0, 0, 0, time.UTC)
	r.Now = func() time.Time { return now }
	row := registry.Timer{Host: "a.bab.oncarlos.com", Name: "tick", Kind: "schedule", Spec: "every 1h", Path: "/job", NextAt: now.Unix(), DueAt: now.Unix()}
	if err := reg.UpsertTimer(row); err != nil {
		t.Fatal(err)
	}
	tokens, events := 0, 0
	r.Token = func(string) (string, error) { tokens++; return "token", nil }
	r.Event = func(_ registry.Route, level, msg string) {
		events++
		if level != "warn" || !strings.Contains(msg, "restore failed") {
			t.Errorf("event=%s %s", level, msg)
		}
	}
	r.WithDuty = func(context.Context, registry.Route, func(context.Context) error) error {
		return errors.New("restore failed")
	}
	r.Tick(context.Background())
	r.wait()
	got, err := reg.GetTimer(row.Host, row.Name)
	if err != nil {
		t.Fatal(err)
	}
	if got.Attempts != 1 || got.NextAt != now.Add(backoffBase).Unix() || got.DueAt != row.DueAt || !strings.Contains(got.LastStatus, "restore failed") || events != 1 || tokens != 0 {
		t.Fatalf("timer=%+v events=%d tokens=%d", got, events, tokens)
	}
	r.Tick(context.Background())
	r.wait()
	if events != 1 {
		t.Fatal("retried before backoff")
	}
}
