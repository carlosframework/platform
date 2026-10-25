package mail

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// Astra plans-4b finding 2: the eligibility check runs on the sender as
// reread inside the mutation, so a pause taken meanwhile is never replaced.
func TestSetSenderPausedIfChecksTheRereadSender(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	p := NewMemProvisioner("1")
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	if _, err := Declare(ctx, s, "bab", "blog", "BLOG_SMTP", "noreply@x.com", "o@example.test", now); err != nil {
		t.Fatal(err)
	}
	rec, etag, _ := Get(ctx, s, "bab", "blog")
	rec.Provisioned = &Provisioned{IAMUser: "u", KeyID: "K1", Active: true, At: now}
	if _, err := Put(ctx, s, "bab", "blog", rec, etag); err != nil {
		t.Fatal(err)
	}
	p.EnsureUser(ctx, "u", UserPath, []string{"arn:aws:ses:eu-west-1:1:identity/x.com"}, nil, []string{"x.com"})
	// An operator's rate pause lands after the caller's listing said active.
	if _, err := SetSenderPaused(ctx, s, p, "bab", "blog", SenderAppID, true, PauseKindRate, now); err != nil {
		t.Fatal(err)
	}
	active := func(sn *Sender) bool { return sn.Provisioned != nil && sn.Provisioned.Active }
	if _, err := SetSenderPausedIf(ctx, s, p, "bab", "blog", SenderAppID, true, PauseKindPlan, now, active); !errors.Is(err, ErrNotEligible) {
		t.Fatalf("pause of a sender no longer active = %v, want ErrNotEligible", err)
	}
	sn, _, _ := GetSender(ctx, s, "bab", "blog", SenderAppID)
	if sn.Provisioned.PauseKind != PauseKindRate {
		t.Fatalf("pause kind = %q, want the rate pause kept", sn.Provisioned.PauseKind)
	}
}
