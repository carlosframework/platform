package mail

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/release"
)

// The app sender is the shape every app has had since before senders
// existed, written under its own key. The four blocks move inside it
// unchanged, so a Sender decodes the same Declared/Grant/Provisioned/
// Standalone an email.json object carries.
func TestSenderCarriesTheFourBlocksUnchanged(t *testing.T) {
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	sn := &Sender{
		Schema: Schema, ID: SenderAppID, Slug: "", Scope: ScopeApp, Source: SourceDomain,
		Declared:    &Declared{EnvPrefix: "HARBOURMAIL_SMTP", From: "noreply@x.com", At: now, By: "owner@example.test"},
		Grant:       &GrantBlock{Domains: []string{"x.com"}, DailyCap: 50, Source: "tier:free", At: now, By: "tier"},
		Provisioned: &Provisioned{IAMUser: "carlos-mail-bag-hm", KeyID: "AKIA1", Active: true, At: now},
		Standalone:  []*Standalone{{Name: "laptop", IAMUser: "carlos-mail-bag-hm+s+laptop", KeyID: "AKIA2", At: now, By: "owner@example.test"}},
	}
	body, err := json.Marshal(sn)
	if err != nil {
		t.Fatal(err)
	}
	// Nothing this sender does not carry appears on the wire: per_instance,
	// host, address, identity, tenant_arn and salt are all omitempty, so an
	// app sender's object is the four blocks plus its own identity.
	for _, absent := range []string{"per_instance", "host", "address", "identity", "tenant_arn", "salt"} {
		if strings.Contains(string(body), absent) {
			t.Errorf("an app sender's wire form carries %q: %s", absent, body)
		}
	}
	var back Sender
	if err := json.Unmarshal(body, &back); err != nil {
		t.Fatal(err)
	}
	if back.Declared.EnvPrefix != "HARBOURMAIL_SMTP" || back.Grant.DailyCap != 50 ||
		back.Provisioned.KeyID != "AKIA1" || len(back.Standalone) != 1 || back.Standalone[0].Name != "laptop" {
		t.Fatalf("round trip lost a block: %+v", back)
	}
	if back.ID != SenderAppID || back.Scope != ScopeApp || back.Source != SourceDomain {
		t.Fatalf("round trip lost the sender's identity: %+v", back)
	}
}

func TestSenderKeysSitUnderTheAppsOwnPrefix(t *testing.T) {
	if got := SendersPrefix("bag", "harbourmail"); got != "apps/bag/harbourmail/email/senders/" {
		t.Fatalf("SendersPrefix = %q", got)
	}
	if got := SenderKey("bag", "harbourmail", SenderAppID); got != "apps/bag/harbourmail/email/senders/app.json" {
		t.Fatalf("SenderKey = %q", got)
	}
	// An id is a bucket key segment, so a traversal or a separator is
	// refused at the one gate every caller passes through.
	for _, bad := range []string{"", "..", "a/b", "A", "x.json", strings.Repeat("a", 65)} {
		if ValidSenderID(bad) {
			t.Errorf("ValidSenderID(%q) = true", bad)
		}
	}
	for _, good := range []string{"app", "book.example.com", "_carlos-1-abc123"} {
		if !ValidSenderID(good) {
			t.Errorf("ValidSenderID(%q) = false", good)
		}
	}
}

// The bounds, enumerated. SES caps a tenant name and a configuration-set
// name at 64 characters of [A-Za-z0-9_-]; IAM caps a user name at 64. An
// account sqid is at most 16 lowercase letters and an app name at most 32
// of [a-z0-9-], so the app sender always fits and the instance sender only
// fits because the app component is truncated to 24 with the hash carrying
// uniqueness.
func TestSenderNamesEnumeratesTheBounds(t *testing.T) {
	const longAcct = "abcdefghijklmnop"                // 16, the longest legal account
	const longApp = "a123456789012345678901234567890b" // 32, the longest legal app
	if len(longAcct) != 16 || len(longApp) != 32 {
		t.Fatalf("the fixture names are not at the bound: %d %d", len(longAcct), len(longApp))
	}

	// The app sender's names are today's names, byte for byte.
	app, err := SenderNames(longAcct, longApp, SenderAppID, "")
	if err != nil {
		t.Fatalf("app sender at the bound: %v", err)
	}
	if app.Slug != "" {
		t.Errorf("app sender slug = %q, want empty", app.Slug)
	}
	if app.IAMUser != UserName(longAcct, longApp) {
		t.Errorf("IAMUser = %q, want %q — an existing name must never change", app.IAMUser, UserName(longAcct, longApp))
	}
	if app.Tenant != TenantName(longAcct) || app.ConfigSet != ConfigSetName(longAcct) {
		t.Errorf("tenant/set = %q/%q, want %q/%q", app.Tenant, app.ConfigSet, TenantName(longAcct), ConfigSetName(longAcct))
	}
	if len(app.IAMUser) > 64 || len(app.Tenant) > 64 || len(app.ConfigSet) > 64 {
		t.Errorf("app sender over a bound: %d/%d/%d", len(app.IAMUser), len(app.Tenant), len(app.ConfigSet))
	}

	// The instance sender at the same bound. 12 + 16 + 1 + 24 + 3 + 8 = 64.
	inst, err := SenderNames(longAcct, longApp, "book.customer.example.com", "")
	if err != nil {
		t.Fatalf("instance sender at the bound: %v", err)
	}
	if len(inst.Slug) != 8 {
		t.Fatalf("slug = %q, want 8 characters", inst.Slug)
	}
	if len(inst.IAMUser) != 64 {
		t.Fatalf("IAMUser = %q (%d), want exactly 64 at the bound", inst.IAMUser, len(inst.IAMUser))
	}
	if !strings.Contains(inst.IAMUser, "+i+"+inst.Slug) {
		t.Errorf("IAMUser = %q, want it to end in +i+<slug>", inst.IAMUser)
	}
	if len(inst.Tenant) > 64 || !strings.HasSuffix(inst.Tenant, "-"+inst.Slug) {
		t.Errorf("tenant = %q (%d)", inst.Tenant, len(inst.Tenant))
	}
	for _, name := range []string{inst.IAMUser, inst.Tenant, inst.ConfigSet} {
		for _, r := range name {
			if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz0123456789-_+.", r) {
				t.Errorf("name %q holds %q, which SES or IAM does not accept", name, r)
			}
		}
	}

	// The slug is a function of (account, app, sender, salt) and nothing
	// else, so a re-enable computes the same name.
	again, _ := SenderNames(longAcct, longApp, "book.customer.example.com", "")
	if again.Slug != inst.Slug {
		t.Fatalf("slug is not stable: %q then %q", inst.Slug, again.Slug)
	}
	salted, _ := SenderNames(longAcct, longApp, "book.customer.example.com", "0f0f")
	if salted.Slug == inst.Slug {
		t.Fatal("a salt did not move the slug, so a collision could never be resolved")
	}

	// A standalone credential's name is unchanged where it fits and refused
	// where it does not. carlos-mail- (12) + 16 + 1 + 32 + +s+ (3) + 31
	// reaches 95 against IAM's 64, which nothing checked before this.
	if _, err := app.StandaloneUser(longAcct, longApp, "a123456789012345678901234567890"); !errors.Is(err, ErrNameTooLong) {
		t.Fatalf("the longest standalone name on the longest app = %v, want ErrNameTooLong", err)
	}
	short, err := SenderNames("bag", "hm", SenderAppID, "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := short.StandaloneUser("bag", "hm", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if got != StandaloneUserName("bag", "hm", "laptop") {
		t.Fatalf("StandaloneUser = %q, want %q — RefreshPolicies recomputes this name and must get the live one",
			got, StandaloneUserName("bag", "hm", "laptop"))
	}
}

// The caller index is create-only with the domain claim's idempotence rule:
// the same (account, app, sender) is success, a different one is a
// collision. It is what makes a slugged IAM user name resolvable back to
// the sender that owns it, since nothing parses a hash.
func TestCallerIndexIsCreateOnlyAndIdempotentForItsOwnSender(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	const user = "carlos-mail-bag-hm+i+abcd1234"

	if err := PutCallerIndex(ctx, s, user, "bag", "hm", "book.example.com", now); err != nil {
		t.Fatal(err)
	}
	if err := PutCallerIndex(ctx, s, user, "bag", "hm", "book.example.com", now); err != nil {
		t.Fatalf("a re-enable of the same sender was refused by the index it holds: %v", err)
	}
	if err := PutCallerIndex(ctx, s, user, "bag", "hm", "other.example.com", now); !errors.Is(err, ErrCallerClaimed) {
		t.Fatalf("a different sender at the same name = %v, want ErrCallerClaimed", err)
	}
	got, err := GetCallerIndex(ctx, s, user)
	if err != nil || got == nil || got.Account != "bag" || got.App != "hm" || got.Sender != "book.example.com" {
		t.Fatalf("GetCallerIndex = %+v %v", got, err)
	}

	// Deletion is owner-gated, the way releaseDomainClaim is: a stranger
	// cannot remove an entry it does not hold.
	if err := DeleteCallerIndex(ctx, s, user, "bag", "hm", "someone.else"); err != nil {
		t.Fatalf("a mismatched delete should be a quiet no-op: %v", err)
	}
	if got, _ := GetCallerIndex(ctx, s, user); got == nil {
		t.Fatal("a mismatched delete removed the entry")
	}
	if err := DeleteCallerIndex(ctx, s, user, "bag", "hm", "book.example.com"); err != nil {
		t.Fatal(err)
	}
	if got, _ := GetCallerIndex(ctx, s, user); got != nil {
		t.Fatalf("the entry survived its own delete: %+v", got)
	}
	// Deleting again is a quiet no-op, so a retried teardown is not an error.
	if err := DeleteCallerIndex(ctx, s, user, "bag", "hm", "book.example.com"); err != nil {
		t.Fatal(err)
	}
}

// A 40-bit slug needs collision detection, and the index is where it
// happens: the losing sender recomputes its slug with a salt that is stored
// on its record so the name stays stable across the next enable.
func TestResolveSenderNamesRetriesACollisionWithASalt(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)

	sn := &Sender{ID: "book.example.com", Scope: ScopeInstance, Source: SourceDomain, Host: "book.example.com"}
	first, err := SenderNames("bag", "hm", sn.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	// Somebody else is already at the unsalted name.
	if err := PutCallerIndex(ctx, s, first.IAMUser, "bag", "other", "book.example.com", now); err != nil {
		t.Fatal(err)
	}

	names, salted, err := ResolveSenderNames(ctx, s, "bag", "hm", sn, now)
	if err != nil {
		t.Fatalf("ResolveSenderNames: %v", err)
	}
	if !salted {
		t.Fatal("the collision did not report that the record must be written back with its new salt")
	}
	if sn.Salt == "" {
		t.Fatal("no salt was stored on the record, so the next enable would collide again")
	}
	if names.IAMUser == first.IAMUser {
		t.Fatalf("the slug did not move: %q", names.IAMUser)
	}
	got, err := GetCallerIndex(ctx, s, names.IAMUser)
	if err != nil || got == nil || got.App != "hm" {
		t.Fatalf("the index at the new name = %+v %v", got, err)
	}
	// The app sender takes the same path and never needs a salt.
	appSender := &Sender{ID: SenderAppID, Scope: ScopeApp, Source: SourceDomain}
	appNames, saltedApp, err := ResolveSenderNames(ctx, s, "bag", "hm", appSender, now)
	if err != nil || saltedApp || appSender.Salt != "" {
		t.Fatalf("the app sender was salted: %+v %v %v", appNames, saltedApp, err)
	}
	if appNames.IAMUser != UserName("bag", "hm") {
		t.Fatalf("the app sender's name changed: %q", appNames.IAMUser)
	}
}

// Parse first, index second. Every app enabled today short-circuits Enable
// before MintKey, so it has no index entry until it next rotates: a
// Get-only resolver would silently stop attributing their events the moment
// it shipped.
func TestSenderOfCallerParsesBeforeItReads(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)

	// No index entry exists at all, and the delivered and standalone names
	// still resolve, to the app sender.
	for _, caller := range []string{
		UserName("bag", "harbourmail"),
		StandaloneUserName("bag", "harbourmail", "laptop"),
		"arn:aws:iam::123456789012:user/carlos-mail/carlos-mail-bag-harbourmail",
	} {
		acct, app, sender, ok := SenderOfCaller(ctx, s, caller, nil)
		if !ok || acct != "bag" || app != "harbourmail" || sender != SenderAppID {
			t.Errorf("SenderOfCaller(%q) = %q %q %q %v", caller, acct, app, sender, ok)
		}
	}

	// A name nobody CARLOS minted stays unknown, and costs no read.
	for _, caller := range []string{"", "someone-else", "carlos-mail-bag-harbourmail+s+"} {
		if _, _, _, ok := SenderOfCaller(ctx, s, caller, nil); ok {
			t.Errorf("SenderOfCaller(%q) claimed to know it", caller)
		}
	}

	// A slugged name is unparseable by construction and comes from the index.
	names, err := SenderNames("bag", "harbourmail", "book.example.com", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, ok := SenderOfCaller(ctx, s, names.IAMUser, nil); ok {
		t.Fatal("a slugged name resolved before it was ever indexed")
	}
	if err := PutCallerIndex(ctx, s, names.IAMUser, "bag", "harbourmail", "book.example.com", now); err != nil {
		t.Fatal(err)
	}
	acct, app, sender, ok := SenderOfCaller(ctx, s, names.IAMUser, nil)
	if !ok || acct != "bag" || app != "harbourmail" || sender != "book.example.com" {
		t.Fatalf("SenderOfCaller(slug) = %q %q %q %v", acct, app, sender, ok)
	}
}

// Decision 8: a record written before Pause existed carries its pause in
// Provisioned, and reads as paused with that kind; an active one reads as
// not paused. The record's own Pause wins over the legacy block.
func TestEffectivePauseLegacyRecord(t *testing.T) {
	at := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	legacy := &Sender{ID: SenderAppID, Provisioned: &Provisioned{IAMUser: "u", KeyID: "K", Active: false, PauseKind: PauseKindRate, At: at}}
	got := EffectivePause(legacy)
	if got == nil || got.Kind != PauseKindRate || !got.At.Equal(at) {
		t.Fatalf("legacy paused record = %+v, want a rate pause at %v", got, at)
	}
	if got := EffectivePause(&Sender{ID: SenderAppID, Provisioned: &Provisioned{Active: true}}); got != nil {
		t.Fatalf("active legacy record = %+v, want nil", got)
	}
	if got := EffectivePause(&Sender{ID: SenderAppID}); got != nil {
		t.Fatalf("unprovisioned record = %+v, want nil", got)
	}
	if got := EffectivePause(nil); got != nil {
		t.Fatalf("nil sender = %+v, want nil", got)
	}
	withPause := &Sender{ID: SenderAppID, Pause: &mailwire.Pause{Kind: PauseKindCap, At: at},
		Provisioned: &Provisioned{Active: false, PauseKind: PauseKindRate}}
	if got := EffectivePause(withPause); got == nil || got.Kind != PauseKindCap {
		t.Fatalf("record with a pause = %+v, want the cap pause", got)
	}

	// The Record view reads the sender it was decoded from, and falls back
	// to its own Provisioned block when it was built from nothing.
	if got := withPause.record("blog").EffectivePause(); got == nil || got.Kind != PauseKindCap {
		t.Fatalf("Record of a paused sender = %+v, want the cap pause", got)
	}
	if got := (&Record{Provisioned: legacy.Provisioned}).EffectivePause(); got == nil || got.Kind != PauseKindRate {
		t.Fatalf("bare Record with a paused block = %+v, want the rate pause", got)
	}
}

// The consumer pin: mailwire.SenderView is internal/mail's sender as the
// agent and the mailer read it. Every field the view names decodes from a
// marshalled mail.Sender to the same value, and the two EffectivePause
// rules agree over every shape a pause can take.
func TestSenderViewDecodesMailSender(t *testing.T) {
	at := time.Date(2026, 11, 13, 8, 30, 0, 0, time.UTC)
	reaped := at.Add(time.Hour)
	full := &Sender{
		Schema: Schema, ID: SenderAppID, Slug: "s", Scope: ScopeApp, Source: SourceDomain,
		Declared: &Declared{EnvPrefix: "BLOG_SMTP", From: "noreply@x.com", At: at, By: "o@example.test"},
		Grant:    &GrantBlock{Domains: []string{"x.com", "y.com"}, DailyCap: 1000, Source: "tier:pro", At: at, By: "tier"},
		Provisioned: &Provisioned{IAMUser: "u", UserARN: "arn:aws:iam::1:user/u", KeyID: "K", PrevKeyID: "P",
			Active: false, PauseKind: PauseKindRate, At: at},
		Standalone:   []*Standalone{{Name: "laptop", IAMUser: "u2", KeyID: "K2", At: at, By: "o"}},
		Environments: map[string]*Provisioned{"team": {IAMUser: "u3", KeyID: "K3", Active: true, At: at}},
		Identity:     "arn:aws:ses:eu-west-1:1:identity/x.com", Address: "noreply@x.com",
		TenantARN:   "arn:aws:ses:eu-west-1:1:tenant/carlos-bab/abc",
		PerInstance: true,
		Pause:       &mailwire.Pause{Kind: PauseKindCap, At: at},
		Submission:  &mailwire.Submission{On: true, At: at, By: "paul@example.test", AppUserReapedAt: &reaped},
		Salt:        "beef",
	}
	body, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var v mailwire.SenderView
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatal(err)
	}
	if v.ID != full.ID {
		t.Errorf("ID = %q, want %q", v.ID, full.ID)
	}
	if v.Declared == nil || v.Declared.From != full.Declared.From {
		t.Errorf("Declared = %+v, want From %q", v.Declared, full.Declared.From)
	}
	if v.Grant == nil || !reflect.DeepEqual(v.Grant.Domains, full.Grant.Domains) || v.Grant.DailyCap != full.Grant.DailyCap {
		t.Errorf("Grant = %+v, want %+v", v.Grant, full.Grant)
	}
	if v.Provisioned == nil || v.Provisioned.Active != full.Provisioned.Active ||
		v.Provisioned.PauseKind != full.Provisioned.PauseKind || !v.Provisioned.At.Equal(full.Provisioned.At) {
		t.Errorf("Provisioned = %+v, want %+v", v.Provisioned, full.Provisioned)
	}
	if !reflect.DeepEqual(v.Pause, full.Pause) {
		t.Errorf("Pause = %+v, want %+v", v.Pause, full.Pause)
	}
	if v.Submission == nil || v.Submission.On != full.Submission.On || !v.Submission.At.Equal(full.Submission.At) ||
		v.Submission.By != full.Submission.By || v.Submission.AppUserReapedAt == nil || !v.Submission.AppUserReapedAt.Equal(reaped) {
		t.Errorf("Submission = %+v, want %+v", v.Submission, full.Submission)
	}
	if v.TenantARN != full.TenantARN {
		t.Errorf("TenantARN = %q, want %q", v.TenantARN, full.TenantARN)
	}
	if v.PerInstance != full.PerInstance {
		t.Errorf("PerInstance = %v, want %v", v.PerInstance, full.PerInstance)
	}

	// The two EffectivePause rules agree on every shape.
	for name, sn := range map[string]*Sender{
		"pause and legacy": full,
		"legacy only":      {ID: SenderAppID, Provisioned: &Provisioned{Active: false, PauseKind: PauseKindPlan, At: at}},
		"active":           {ID: SenderAppID, Provisioned: &Provisioned{Active: true, At: at}},
		"pause only":       {ID: SenderAppID, Pause: &mailwire.Pause{At: at}},
		"nothing":          {ID: SenderAppID},
	} {
		body, err := json.Marshal(sn)
		if err != nil {
			t.Fatal(err)
		}
		var v mailwire.SenderView
		if err := json.Unmarshal(body, &v); err != nil {
			t.Fatal(err)
		}
		if got, want := v.EffectivePause(), EffectivePause(sn); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: view EffectivePause = %+v, mail EffectivePause = %+v", name, got, want)
		}
	}
}

// mailwire builds the bucket keys the mailer and the agent read without
// importing this package. They must be the same strings.
func TestMailwireKeysMatchMail(t *testing.T) {
	for _, c := range []struct{ acct, app, id string }{
		{"bab", "blog", SenderAppID},
		{"bag", "harbour-mail", "book.example.com"},
		{"zz", "a", "_0123456789abcdef"},
	} {
		if got, want := mailwire.SenderKey(c.acct, c.app, c.id), SenderKey(c.acct, c.app, c.id); got != want {
			t.Errorf("mailwire.SenderKey(%q, %q, %q) = %q, want %q", c.acct, c.app, c.id, got, want)
		}
	}
	for _, c := range []struct{ acct, domain string }{
		{"bab", "x.com"},
		{"bag", "mail.example.co.uk"},
	} {
		if got, want := mailwire.DomainKey(c.acct, c.domain), DomainKey(c.acct, c.domain); got != want {
			t.Errorf("mailwire.DomainKey(%q, %q) = %q, want %q", c.acct, c.domain, got, want)
		}
	}
	// One definition of the pause kinds.
	for got, want := range map[string]string{
		PauseKindCap: mailwire.PauseKindCap, PauseKindRate: mailwire.PauseKindRate,
		PauseKindPlan: mailwire.PauseKindPlan, PauseKindPerInstance: mailwire.PauseKindPerInstance,
	} {
		if got != want {
			t.Errorf("pause kind %q != mailwire's %q", got, want)
		}
	}
}

// AGENTS.md: wire-shape changes are additive. A sender written before Pause
// and Submission existed decodes into the new Sender and marshals back with
// nothing lost or added, and still reads as the pause it always meant. A
// sender carrying the new fields still decodes into the old shape.
func TestAdditiveSenderShape(t *testing.T) {
	golden := `{"schema":1,"id":"app","slug":"","scope":"app","source":"domain",` +
		`"declared":{"env_prefix":"BLOG_SMTP","from":"noreply@x.com","at":"2026-09-15T12:00:00Z","by":"o@example.test"},` +
		`"grant":{"domains":["x.com"],"daily_cap":50,"source":"tier:free","at":"2026-09-15T12:00:00Z","by":"tier"},` +
		`"provisioned":{"iam_user":"carlos-mail-bab-blog","user_arn":"arn:aws:iam::1:user/carlos-mail/carlos-mail-bab-blog",` +
		`"key_id":"AKIA1","prev_key_id":"AKIA0","active":false,"pause_kind":"rate","at":"2026-09-16T08:00:00Z"},` +
		`"standalone":[{"name":"laptop","iam_user":"carlos-mail-bab-blog+s+laptop","key_id":"AKIA2","at":"2026-09-15T12:00:00Z","by":"o@example.test"}],` +
		`"environments":{"team":{"iam_user":"carlos-mail-bab-blog+e+team","user_arn":"","key_id":"AKIA3","active":false,"at":"2026-09-16T08:00:00Z"}},` +
		`"tenant_arn":"arn:aws:ses:eu-west-1:1:tenant/t","per_instance":true,"salt":"beef"}`
	var sn Sender
	if err := json.Unmarshal([]byte(golden), &sn); err != nil {
		t.Fatal(err)
	}
	if sn.Pause != nil || sn.Submission != nil {
		t.Fatalf("an old record decoded new fields: Pause %+v, Submission %+v", sn.Pause, sn.Submission)
	}
	back, err := json.Marshal(&sn)
	if err != nil {
		t.Fatal(err)
	}
	var want, got map[string]any
	if err := json.Unmarshal([]byte(golden), &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(back, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip changed the record:\n got %s\nwant %s", back, golden)
	}
	if pz := EffectivePause(&sn); pz == nil || pz.Kind != PauseKindRate {
		t.Fatalf("the old record's pause reads as %+v, want the rate pause it always meant", pz)
	}

	// The old shape, as a reader from before this change would decode it.
	type oldSender struct {
		Schema       int                     `json:"schema"`
		ID           string                  `json:"id"`
		Slug         string                  `json:"slug"`
		Scope        string                  `json:"scope"`
		Host         string                  `json:"host,omitempty"`
		Source       string                  `json:"source"`
		Declared     *Declared               `json:"declared,omitempty"`
		Grant        *GrantBlock             `json:"grant,omitempty"`
		Provisioned  *Provisioned            `json:"provisioned,omitempty"`
		Standalone   []*Standalone           `json:"standalone,omitempty"`
		Environments map[string]*Provisioned `json:"environments,omitempty"`
		Identity     string                  `json:"identity,omitempty"`
		Address      string                  `json:"address,omitempty"`
		TenantARN    string                  `json:"tenant_arn,omitempty"`
		PerInstance  bool                    `json:"per_instance,omitempty"`
		Salt         string                  `json:"salt,omitempty"`
	}
	at := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	sn.Pause = &mailwire.Pause{Kind: PauseKindCap, At: at}
	sn.Submission = &mailwire.Submission{On: true, At: at}
	body, err := json.Marshal(&sn)
	if err != nil {
		t.Fatal(err)
	}
	var old oldSender
	if err := json.Unmarshal(body, &old); err != nil {
		t.Fatalf("a sender with a pause does not decode in the old shape: %v", err)
	}
	if old.Provisioned == nil || old.Provisioned.KeyID != "AKIA1" || old.ID != SenderAppID {
		t.Fatalf("old shape lost the record: %+v", old)
	}
}

// GUARD TEST 8.11 (decision 6): a tag is believed only from the mailer's
// own principal. Any SMTP-credentialed tenant can set account/app/sender
// tags with an X-SES-MESSAGE-TAGS header, and §9.0 confirmed SES honours it,
// so a tag from any other caller must change nothing. Every row names the
// tags it carries; only the mailer rows may answer with them.
func TestTagsBelievedOnlyFromMailer(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)

	// An owned environment's budgeted (hashed) name resolves through the
	// caller index alone.
	envUser := EnvironmentUserName("abc", "docs", strings.Repeat("t", 60))
	if !strings.Contains(envUser, "+e+") || strings.HasPrefix(envUser, UserName("abc", "docs")) {
		t.Fatalf("expected a hashed environment name, got %q", envUser)
	}
	if err := PutCallerIndex(ctx, s, envUser, "abc", "docs", SenderAppID, now); err != nil {
		t.Fatal(err)
	}

	victim := map[string]string{"account": "xyz", "app": "sheets", "sender": SenderAppID}
	mailerTags := map[string]string{"account": "xyz", "app": "sheets", "sender": SenderAppID}
	type want struct {
		acct, app, sender string
		ok                bool
	}
	for _, c := range []struct {
		name   string
		caller string
		tags   map[string]string
		want   want
	}{
		{"an app user's forged tags are ignored", "carlos-mail-abc-docs", victim, want{"abc", "docs", SenderAppID, true}},
		{"an app user's ARN with forged tags", "arn:aws:iam::123456789012:user/carlos-mail/carlos-mail-abc-docs", victim, want{"abc", "docs", SenderAppID, true}},
		{"a standalone's forged tags are ignored", StandaloneUserName("abc", "docs", "laptop"), victim, want{"abc", "docs", SenderAppID, true}},
		{"an indexed environment user's forged tags are ignored", envUser, victim, want{"abc", "docs", SenderAppID, true}},
		{"the mailer's valid tags", "carlos-mailer-eu-west-1", mailerTags, want{"xyz", "sheets", SenderAppID, true}},
		{"the mailer's user ARN with valid tags", "arn:aws:iam::123456789012:user/carlos-mailer/carlos-mailer-eu-west-1", mailerTags, want{"xyz", "sheets", SenderAppID, true}},
		{"the mailer with no tags", "carlos-mailer-eu-west-1", nil, want{}},
		{"the mailer with a tag missing", "carlos-mailer-eu-west-1", map[string]string{"account": "xyz", "app": "sheets"}, want{}},
		{"the mailer with an invalid account", "carlos-mailer-eu-west-1", map[string]string{"account": "XYZ!", "app": "sheets", "sender": SenderAppID}, want{}},
		{"the mailer with an invalid app", "carlos-mailer-eu-west-1", map[string]string{"account": "xyz", "app": "../sheets", "sender": SenderAppID}, want{}},
		{"the mailer with an invalid sender", "carlos-mailer-eu-west-1", map[string]string{"account": "xyz", "app": "sheets", "sender": "a/b"}, want{}},
		// The ARN forms are pinned to the mailer's user and path. The BARE
		// name is not: SES reports a role, or a user under any path, by the
		// same bare name, so the trust boundary for the bare form is "any
		// principal in the SES account named carlos-mailer-*" (the runbook's
		// name rule keeps it). Only the ARN rows below can refuse them.
		{"an assumed-role ARN named like the mailer", "arn:aws:sts::123456789012:assumed-role/x/carlos-mailer-eu-west-1", mailerTags, want{}},
		{"a user ARN of the mailer's name under the console's path", "arn:aws:iam::123456789012:user/carlos-mail/carlos-mailer-eu-west-1", mailerTags, want{}},
		{"a user ARN of the mailer's name under no path", "arn:aws:iam::123456789012:user/carlos-mailer-eu-west-1", mailerTags, want{}},
		{"the mailer's name in the wrong case", "Carlos-Mailer-eu-west-1", mailerTags, want{}},
		{"the mailer's name with a path after it", "carlos-mailer-eu-west-1/x", mailerTags, want{}},
		{"someone else with tags", "someone-else", mailerTags, want{}},
		{"no caller with tags", "", mailerTags, want{}},
	} {
		acct, app, sender, ok := SenderOfCaller(ctx, s, c.caller, c.tags)
		if got := (want{acct, app, sender, ok}); got != c.want {
			t.Errorf("%s: SenderOfCaller(%q, %v) = %+v, want %+v", c.name, c.caller, c.tags, got, c.want)
		}
	}
}

// The mailer's name never parses as an app user's: carlos-mailer-… does
// not start with carlos-mail- followed by an account (the character after
// "mail" is "e", not "-"), so the prefix cut fails before any account is
// read. And the converse: no app user's name is the mailer's.
func TestMailerNameNeverParsesAsApp(t *testing.T) {
	for _, caller := range []string{
		"carlos-mailer-eu-west-1",
		mailwire.MailerUserName("us-east-1"),
		"arn:aws:iam::123456789012:user/carlos-mailer/carlos-mailer-eu-west-1",
	} {
		if acct, app, ok := AppOfCaller(caller); ok {
			t.Errorf("AppOfCaller(%q) = %q %q, want no app", caller, acct, app)
		}
	}
	for _, acct := range []string{"a", "abc", "bds", "zzzzzzzz"} {
		for _, app := range []string{"docs", "er", "er-eu-west-1", "mailer", "x-1"} {
			if !release.ValidAccount(acct) || !release.ValidApp(app) {
				continue
			}
			for _, name := range []string{UserName(acct, app), StandaloneUserName(acct, app, "laptop"), EnvironmentUserName(acct, app, "team")} {
				if mailwire.IsMailerCaller(name) {
					t.Errorf("IsMailerCaller(%q) for app %s/%s", name, acct, app)
				}
			}
		}
	}
}

// The caller class is the caller's, for the app the event resolved to.
func TestCallerClass(t *testing.T) {
	for _, c := range []struct {
		acct, app, caller, want string
	}{
		{"abc", "docs", "carlos-mailer-eu-west-1", CallerClassMailer},
		{"abc", "docs", "arn:aws:iam::123456789012:user/carlos-mailer/carlos-mailer-eu-west-1", CallerClassMailer},
		{"abc", "docs", "carlos-mail-abc-docs", CallerClassAppUser},
		{"abc", "docs", "arn:aws:iam::123456789012:user/carlos-mail/carlos-mail-abc-docs", CallerClassAppUser},
		{"abc", "sheets", "carlos-mail-abc-docs", CallerClassOther},
		{"abc", "docs", StandaloneUserName("abc", "docs", "laptop"), CallerClassOther},
		{"abc", "docs", EnvironmentUserName("abc", "docs", "team"), CallerClassOther},
		{"abc", "docs", "arn:aws:sts::123456789012:assumed-role/x/carlos-mail-abc-docs", CallerClassOther},
		{"abc", "docs", "arn:aws:sts::123456789012:assumed-role/x/carlos-mailer-eu-west-1", CallerClassOther},
		{"abc", "docs", "someone-else", CallerClassOther},
		{"abc", "docs", "", CallerClassOther},
		{"", "", "carlos-mail--", CallerClassOther},
	} {
		if got := CallerClass(c.acct, c.app, c.caller); got != c.want {
			t.Errorf("CallerClass(%q, %q, %q) = %q, want %q", c.acct, c.app, c.caller, got, c.want)
		}
	}
}
