package console

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/release"
)

// Instance senders decision 10: the mailer's events, tagged with an
// instance sender's encoded id, are counted against that sender alone, and
// its bounce rate pauses it and not its sibling. The same events from a
// non-mailer caller are never charged to the tagged instance.
func TestEventsChargeOnlyTheTaggedInstance(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "bill@tito.io", now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	app := &mail.Sender{ID: mail.SenderAppID, Scope: mail.ScopeApp, Source: mail.SourceDomain,
		Grant: &mail.GrantBlock{Domains: []string{"lgc.li"}}, Submission: &mailwire.Submission{On: true, At: now.Add(-time.Hour)}}
	if _, err := mail.PutSender(ctx, fx.rel, release.OpsAccount, "shop", app, ""); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a.shop.example", "b.shop.example"} {
		sn := &mail.Sender{ID: id, Scope: mail.ScopeInstance, Host: id, Source: mail.SourceDomain,
			Grant: &mail.GrantBlock{DailyCap: 1000, Addresses: []string{"x@lgc.li"}}}
		if _, err := mail.PutSender(ctx, fx.rel, release.OpsAccount, "shop", sn, ""); err != nil {
			t.Fatal(err)
		}
	}
	tags := map[string]string{"account": release.OpsAccount, "app": "shop", "sender": mailwire.SenderTag("a.shop.example")}
	day := now.UTC().Format("2006-01-02")

	// A non-mailer caller carrying A's tags is not charged to A.
	forged := bounceTo("eve@example.com", "m-forged", now)
	forged.Caller = mail.UserName(release.OpsAccount, "elsewhere")
	forged.Tags = tags
	fx.srv.recordAndEnforceMail(ctx, forged, "sns-forged")
	if c, _ := fx.st.MailCounts(ctx, release.OpsAccount, "shop", "a.shop.example", day); c.Bounces != 0 {
		t.Fatalf("A charged for a non-mailer caller's event: %+v", c)
	}

	for i := 0; i < MinSendsForRates; i++ {
		ev := mail.Event{Type: mail.EventSend, Domain: "lgc.li", MessageID: fmt.Sprintf("m-send-%d", i), At: now,
			Caller: "carlos-mailer-eu-west-1", Tags: tags}
		fx.srv.recordAndEnforceMail(ctx, ev, fmt.Sprintf("sns-send-%d", i))
	}
	for i := 0; i < MinBouncesForRate; i++ {
		ev := bounceTo(fmt.Sprintf("r%d@example.com", i), fmt.Sprintf("m-bounce-%d", i), now)
		ev.Caller = "carlos-mailer-eu-west-1"
		ev.Tags = tags
		fx.srv.recordAndEnforceMail(ctx, ev, fmt.Sprintf("sns-bounce-%d", i))
	}
	if c, _ := fx.st.MailCounts(ctx, release.OpsAccount, "shop", "a.shop.example", day); c.Sends != MinSendsForRates || c.Bounces != MinBouncesForRate {
		t.Fatalf("A counts %+v", c)
	}
	if c, _ := fx.st.MailCounts(ctx, release.OpsAccount, "shop", "b.shop.example", day); c.Sends != 0 || c.Bounces != 0 {
		t.Fatalf("B charged: %+v", c)
	}
	a, _, err := mail.GetSender(ctx, fx.rel, release.OpsAccount, "shop", "a.shop.example")
	if err != nil {
		t.Fatal(err)
	}
	if pz := mail.EffectivePause(a); pz == nil || pz.Kind != mail.PauseKindRate {
		t.Fatalf("A pause = %+v, want a rate pause", pz)
	}
	b, _, err := mail.GetSender(ctx, fx.rel, release.OpsAccount, "shop", "b.shop.example")
	if err != nil {
		t.Fatal(err)
	}
	if pz := mail.EffectivePause(b); pz != nil {
		t.Fatalf("B paused by A's bounces: %+v", pz)
	}
}
