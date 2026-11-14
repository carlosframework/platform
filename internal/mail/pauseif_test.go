package mail

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/mailwire"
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

// Decision 8, the overlap week: a pause is written to the sender's own Pause
// field AND, while the app-level user still exists, to every key and to
// Provisioned exactly as before. A resume clears both.
func TestSetSenderPausedWritesBoth(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	p := NewMemProvisioner("1")
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	if _, err := Declare(ctx, s, "bab", "blog", "BLOG_SMTP", "noreply@x.com", "o@example.test", now); err != nil {
		t.Fatal(err)
	}
	arns := []string{"arn:aws:ses:eu-west-1:1:identity/x.com"}
	mint := func(user string, n int) []string {
		t.Helper()
		if _, err := p.EnsureUser(ctx, user, UserPath, arns, nil, []string{"x.com"}); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for i := 0; i < n; i++ {
			id, _, err := p.MintKey(ctx, user)
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		return ids
	}
	app := mint("u-app", 2) // the delivered key and the previous one, mid-rotation
	sa := mint("u-laptop", 1)
	env := mint("u-env", 2)

	rec, etag, _ := Get(ctx, s, "bab", "blog")
	rec.Provisioned = &Provisioned{IAMUser: "u-app", KeyID: app[1], PrevKeyID: app[0], Active: true, At: now}
	rec.Standalone = []*Standalone{{Name: "laptop", IAMUser: "u-laptop", KeyID: sa[0], At: now}}
	rec.Environments = map[string]*Provisioned{"team": {IAMUser: "u-env", KeyID: env[1], PrevKeyID: env[0], Active: true, At: now}}
	if _, err := Put(ctx, s, "bab", "blog", rec, etag); err != nil {
		t.Fatal(err)
	}
	keys := map[string][]string{"u-app": app, "u-laptop": sa, "u-env": env}
	wantKeys := func(active bool) {
		t.Helper()
		for user, ids := range keys {
			for _, id := range ids {
				if got := p.Users[user].Keys[id].Active; got != active {
					t.Errorf("key %s of %s active = %v, want %v", id, user, got, active)
				}
			}
		}
	}

	if _, err := SetSenderPaused(ctx, s, p, "bab", "blog", SenderAppID, true, PauseKindCap, now); err != nil {
		t.Fatal(err)
	}
	sn, _, err := GetSender(ctx, s, "bab", "blog", SenderAppID)
	if err != nil {
		t.Fatal(err)
	}
	if sn.Pause == nil || sn.Pause.Kind != PauseKindCap || !sn.Pause.At.Equal(now) {
		t.Fatalf("Pause = %+v, want a cap pause at %v", sn.Pause, now)
	}
	if sn.Provisioned.Active || sn.Provisioned.PauseKind != PauseKindCap || !sn.Provisioned.At.Equal(now) {
		t.Fatalf("Provisioned = %+v, want inactive with a cap pause kind (the overlap week)", sn.Provisioned)
	}
	if sn.Environments["team"].Active {
		t.Fatal("the owned environment's record is still active")
	}
	wantKeys(false)

	later := now.Add(time.Hour)
	if _, err := SetSenderPaused(ctx, s, p, "bab", "blog", SenderAppID, false, "", later); err != nil {
		t.Fatal(err)
	}
	sn, _, _ = GetSender(ctx, s, "bab", "blog", SenderAppID)
	if sn.Pause != nil {
		t.Fatalf("Pause = %+v after a resume, want nil", sn.Pause)
	}
	if !sn.Provisioned.Active || sn.Provisioned.PauseKind != "" {
		t.Fatalf("Provisioned = %+v after a resume, want active with no kind", sn.Provisioned)
	}
	if EffectivePause(sn) != nil {
		t.Fatal("a resumed sender still reads as paused")
	}
	wantKeys(true)
}

// The pause no longer needs an IAM user: a switched app's sender, whose
// app-level user may be gone, can still be paused (decision 8). A sender
// with neither a user nor a switched app has nothing that can send, and is
// refused as before.
func TestSetSenderPausedWithoutProvisioned(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	p := NewMemProvisioner("1")
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	if _, err := Declare(ctx, s, "bab", "blog", "BLOG_SMTP", "noreply@x.com", "o@example.test", now); err != nil {
		t.Fatal(err)
	}
	if _, err := SetSenderPaused(ctx, s, p, "bab", "blog", SenderAppID, true, "", now); !errors.Is(err, ErrNotProvisioned) {
		t.Fatalf("pause of a sender nothing can send as = %v, want ErrNotProvisioned", err)
	}

	// The switched sender still has a standalone credential and an owned
	// environment's user: each is its own IAM user, and the abuse brake
	// must stop them too even though the app-level user is gone.
	arns := []string{"arn:aws:ses:eu-west-1:1:identity/x.com"}
	keys := map[string]string{}
	for _, user := range []string{"u-laptop", "u-env"} {
		if _, err := p.EnsureUser(ctx, user, UserPath, arns, nil, []string{"x.com"}); err != nil {
			t.Fatal(err)
		}
		id, _, err := p.MintKey(ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		keys[user] = id
	}
	wantKeys := func(active bool) {
		t.Helper()
		for user, id := range keys {
			if got := p.Users[user].Keys[id].Active; got != active {
				t.Errorf("key %s of %s active = %v, want %v", id, user, got, active)
			}
		}
	}

	sn, etag, _ := GetSender(ctx, s, "bab", "blog", SenderAppID)
	sn.Submission = &mailwire.Submission{On: true, At: now, By: "o@example.test"}
	sn.Standalone = []*Standalone{{Name: "laptop", IAMUser: "u-laptop", KeyID: keys["u-laptop"], At: now}}
	sn.Environments = map[string]*Provisioned{"team": {IAMUser: "u-env", KeyID: keys["u-env"], Active: true, At: now}}
	if _, err := PutSender(ctx, s, "bab", "blog", sn, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := SetSenderPaused(ctx, s, p, "bab", "blog", SenderAppID, true, PauseKindRate, now); err != nil {
		t.Fatalf("pause of a switched sender with no user: %v", err)
	}
	sn, _, _ = GetSender(ctx, s, "bab", "blog", SenderAppID)
	if sn.Provisioned != nil {
		t.Fatalf("a pause invented a Provisioned block: %+v", sn.Provisioned)
	}
	if pz := EffectivePause(sn); pz == nil || pz.Kind != PauseKindRate {
		t.Fatalf("EffectivePause = %+v, want the rate pause", pz)
	}
	if sn.Environments["team"].Active {
		t.Fatal("the owned environment's record is still active")
	}
	wantKeys(false)
	if _, err := SetSenderPaused(ctx, s, p, "bab", "blog", SenderAppID, false, "", now); err != nil {
		t.Fatal(err)
	}
	sn, _, _ = GetSender(ctx, s, "bab", "blog", SenderAppID)
	if sn.Pause != nil || !Switched(sn) {
		t.Fatalf("after a resume: Pause = %+v, switched = %v", sn.Pause, Switched(sn))
	}
	if !sn.Environments["team"].Active {
		t.Fatal("the owned environment's record is still paused after a resume")
	}
	wantKeys(true)
}
