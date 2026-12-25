package mailwire

import (
	"encoding/json"
	"testing"
	"time"
)

// Gap G1: a cap pause and a plan pause lift at the day roll; nothing else
// does, a manual pause (the empty kind) least of all.
func TestLiftsAtDayRoll(t *testing.T) {
	for kind, want := range map[string]bool{
		PauseKindCap:         true,
		PauseKindPlan:        true,
		PauseKindRate:        false,
		PauseKindSuspended:   false,
		"a-later-kind":       false,
		PauseKindPerInstance: false,
		"":                   false,
		"something-new":      false,
	} {
		if got := (&Pause{Kind: kind}).LiftsAtDayRoll(); got != want {
			t.Errorf("Pause{Kind: %q}.LiftsAtDayRoll() = %v, want %v", kind, got, want)
		}
	}
	var none *Pause
	if none.LiftsAtDayRoll() {
		t.Error("a nil pause lifts at the day roll")
	}
}

// The view reads a pause the same way internal/mail does: the record's own
// Pause first, then the legacy Provisioned block, then none.
func TestEffectivePauseLegacyRecordView(t *testing.T) {
	at := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	decode := func(body string) *SenderView {
		t.Helper()
		var v SenderView
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Fatal(err)
		}
		return &v
	}

	legacy := decode(`{"id":"app","provisioned":{"active":false,"pause_kind":"rate","at":"2026-11-12T09:00:00Z"}}`)
	got := legacy.EffectivePause()
	if got == nil || got.Kind != PauseKindRate || !got.At.Equal(at) {
		t.Fatalf("legacy paused record = %+v, want a rate pause at %v", got, at)
	}

	if got := decode(`{"id":"app","provisioned":{"active":true}}`).EffectivePause(); got != nil {
		t.Fatalf("active legacy record = %+v, want no pause", got)
	}

	if got := decode(`{"id":"app"}`).EffectivePause(); got != nil {
		t.Fatalf("record with nothing provisioned = %+v, want no pause", got)
	}

	// The record's own Pause wins over whatever the legacy block says.
	both := decode(`{"id":"app","pause":{"kind":"cap","at":"2026-11-12T09:00:00Z"},"provisioned":{"active":false,"pause_kind":"rate"}}`)
	if got := both.EffectivePause(); got == nil || got.Kind != PauseKindCap {
		t.Fatalf("record with a pause = %+v, want the cap pause", got)
	}

	// A switched app's sender may have no Provisioned block at all and
	// still be paused.
	if got := decode(`{"id":"app","pause":{"at":"2026-11-12T09:00:00Z"}}`).EffectivePause(); got == nil || got.Kind != "" {
		t.Fatalf("manual pause without a provisioned block = %+v, want a kind-less pause", got)
	}

	var none *SenderView
	if none.EffectivePause() != nil {
		t.Fatal("a nil view is paused")
	}
}

// The mailer's principal, by bare name and by user ARN under its own path,
// and nothing else.
func TestIsMailerCaller(t *testing.T) {
	if got := MailerUserName("eu-west-1"); got != "carlos-mailer-eu-west-1" {
		t.Fatalf("MailerUserName = %q", got)
	}
	for caller, want := range map[string]bool{
		"carlos-mailer-eu-west-1": true,
		"carlos-mailer-us-east-1": true,
		"arn:aws:iam::123456789012:user/carlos-mailer/carlos-mailer-eu-west-1": true,
		"carlos-mailer-":          false,
		"carlos-mailer-EU-WEST-1": false,
		"carlos-mailer-eu_west_1": false,
		"carlos-mailer-" + "a123456789012345678901234567890123456789012345678": false, // 49 characters after the prefix
		"carlos-mail-abc-docs":      false,
		"x-carlos-mailer-eu-west-1": false,
		"carlos-mailer-eu-west-1/x": false,
		"arn:aws:sts::123456789012:assumed-role/x/carlos-mailer-eu-west-1":        false,
		"arn:aws:iam::123456789012:user/carlos-mail/carlos-mailer-eu-west-1":      false,
		"arn:aws:iam::123456789012:user/carlos-mailer-eu-west-1":                  false,
		"arn:aws:iam::123456789012:user/carlos-mailer/x/carlos-mailer-eu-west-1":  false,
		"arn:aws:iam::12345678901:user/carlos-mailer/carlos-mailer-eu-west-1":     false,
		"arn:aws-cn:iam::123456789012:user/carlos-mailer/carlos-mailer-eu-west-1": false,
		"arn:aws:iam::123456789012:role/carlos-mailer/carlos-mailer-eu-west-1":    false,
		"arn:aws:iam::123456789012:user/carlos-mailer/carlos-mailer-eu-west-1\n":  false,
		"": false,
	} {
		if got := IsMailerCaller(caller); got != want {
			t.Errorf("IsMailerCaller(%q) = %v, want %v", caller, got, want)
		}
	}
}

// CheckFromDomain is the one rule the mailer and the console's switch door
// both apply to a From domain (Task 6 review P3): each verdict, and the
// order they are reached in.
func TestCheckFromDomain(t *testing.T) {
	const domain, app, region = "news.example.com", "docs", "eu-west-1"
	good := func() *DomainView {
		return &DomainView{Domain: domain, Apps: []string{"blog", app}, Regions: map[string]*DomainRegionView{
			region: {IdentityARN: "arn:aws:ses:eu-west-1:1:identity/" + domain, ConfigSet: "carlos-news", Status: DomainStatusVerified},
		}}
	}
	granted := []string{"other.example.com", domain}
	for name, c := range map[string]struct {
		granted []string
		edit    func(*DomainView) *DomainView
		want    FromVerdict
	}{
		"sendable":                {granted, func(d *DomainView) *DomainView { return d }, FromSendable},
		"not granted":             {[]string{"other.example.com"}, func(d *DomainView) *DomainView { return d }, FromNotGranted},
		"no record":               {granted, func(*DomainView) *DomainView { return nil }, FromNoDomainRecord},
		"another domain's record": {granted, func(d *DomainView) *DomainView { d.Domain = "other.example.com"; return d }, FromNoDomainRecord},
		"app not listed":          {granted, func(d *DomainView) *DomainView { d.Apps = []string{"blog"}; return d }, FromAppNotListed},
		"no region":               {granted, func(d *DomainView) *DomainView { d.Regions = nil; return d }, FromNotVerified},
		"pending":                 {granted, func(d *DomainView) *DomainView { d.Regions[region].Status = "pending"; return d }, FromNotVerified},
		"no identity":             {granted, func(d *DomainView) *DomainView { d.Regions[region].IdentityARN = ""; return d }, FromNotVerified},
		"no configuration set":    {granted, func(d *DomainView) *DomainView { d.Regions[region].ConfigSet = ""; return d }, FromNoConfigSet},
		"not granted wins":        {nil, func(*DomainView) *DomainView { return nil }, FromNotGranted},
		"unlisted before unverified": {granted, func(d *DomainView) *DomainView {
			d.Apps, d.Regions[region].Status = nil, "pending"
			return d
		}, FromAppNotListed},
	} {
		if got := CheckFromDomain(c.granted, domain, app, region, c.edit(good())); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
