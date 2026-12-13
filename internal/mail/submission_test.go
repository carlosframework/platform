package mail

// The per-app submission switch (platform mail submission plan, Task 6;
// gaps G3 and G4): SwitchOn delivers the From variable in place of the
// five and reaps the environments' users, SwitchOff re-mints, the walks
// refuse or deliver nothing while switched, DeliverMailFromIn serves an
// environment created after the flip, and the app-level user is reaped
// only on event evidence.

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/release"
)

const (
	subApp      = "harbourmail"
	subAcct     = "bag"
	subMailFrom = "HARBOURMAIL_MAIL_FROM"
	subFrom     = "noreply@harbourmail.bag.oncarlos.com"
)

var subFive = []string{"HARBOURMAIL_SMTP_HOST", "HARBOURMAIL_SMTP_PORT", "HARBOURMAIL_SMTP_USER", "HARBOURMAIL_SMTP_PASS", "HARBOURMAIL_SMTP_FROM"}

// countingProvisioner counts the IAM calls the walks make, so a test can
// say "no provisioner call" rather than infer it from state.
type countingProvisioner struct {
	*MemProvisioner
	calls map[string]int
}

func newCounting(p *MemProvisioner) *countingProvisioner {
	return &countingProvisioner{MemProvisioner: p, calls: map[string]int{}}
}

func (c *countingProvisioner) total() int {
	n := 0
	for _, v := range c.calls {
		n += v
	}
	return n
}

func (c *countingProvisioner) EnsureUser(ctx context.Context, name, path string, ids, sets, domains []string) (string, error) {
	c.calls["EnsureUser"]++
	return c.MemProvisioner.EnsureUser(ctx, name, path, ids, sets, domains)
}
func (c *countingProvisioner) MintKey(ctx context.Context, user string) (string, string, error) {
	c.calls["MintKey"]++
	return c.MemProvisioner.MintKey(ctx, user)
}
func (c *countingProvisioner) SetKeyActive(ctx context.Context, user, key string, active bool) error {
	c.calls["SetKeyActive"]++
	return c.MemProvisioner.SetKeyActive(ctx, user, key, active)
}
func (c *countingProvisioner) DeleteKey(ctx context.Context, user, key string) error {
	c.calls["DeleteKey"]++
	return c.MemProvisioner.DeleteKey(ctx, user, key)
}
func (c *countingProvisioner) ReapKeys(ctx context.Context, user string, keep []string) error {
	c.calls["ReapKeys"]++
	return c.MemProvisioner.ReapKeys(ctx, user, keep)
}
func (c *countingProvisioner) DeleteUser(ctx context.Context, user string) error {
	c.calls["DeleteUser"]++
	return c.MemProvisioner.DeleteUser(ctx, user)
}

// switchFixture is an enabled app with one owned environment, "team", that
// has its own credential.
func switchFixture(t *testing.T) (context.Context, release.Store, *MemProvisioner, appconfig.Sealer, time.Time) {
	t.Helper()
	ctx, s, p, pub, now := enableFixture(t)
	seal := mailTestSealer(pub, subAcct, subApp)
	if _, err := Enable(ctx, s, p, seal, testDeployment(), subAcct, subApp, now); err != nil {
		t.Fatal(err)
	}
	if _, err := appconfig.ApplyEnvironmentOwned(ctx, s, subAcct, subApp, "team", "alta",
		map[string]appconfig.Var{"TEAM_ONLY": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := EnableEnvironment(ctx, s, p, seal, testDeployment(), subAcct, subApp, "team", now); err != nil {
		t.Fatal(err)
	}
	return ctx, s, p, seal, now
}

func bundle(t *testing.T, ctx context.Context, s release.Store, env string) *appconfig.Manifest {
	t.Helper()
	var (
		m   *appconfig.Manifest
		err error
	)
	if env == "" {
		m, err = appconfig.Get(ctx, s, subAcct, subApp)
	} else {
		m, err = appconfig.LoadEnvironment(ctx, s, subAcct, subApp, env)
	}
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// assertSwitchedBundle: the From variable with the declared From, and no
// SMTP variable or AWS key of any name.
func assertSwitchedBundle(t *testing.T, m *appconfig.Manifest, where string) {
	t.Helper()
	if v := m.Vars[subMailFrom]; v.Kind != "env" || v.Value != subFrom {
		t.Errorf("%s: %s = %+v, want env %q", where, subMailFrom, v, subFrom)
	}
	for k := range m.Vars {
		if strings.HasPrefix(k, "HARBOURMAIL_SMTP") || strings.HasPrefix(k, "AWS_") {
			t.Errorf("%s holds %s while switched", where, k)
		}
	}
}

func varNames(m *appconfig.Manifest) string {
	var names []string
	for k := range m.Vars {
		names = append(names, k)
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

func TestMailFromName(t *testing.T) {
	for _, c := range []struct{ prefix, want string }{
		{"CARLOS_SMTP", "CARLOS_MAIL_FROM"},
		{"DOCS_SMTP", "DOCS_MAIL_FROM"},
		{"HARBOURMAIL_SMTP", "HARBOURMAIL_MAIL_FROM"},
		{"X_SMTP_SMTP", "X_SMTP_MAIL_FROM"},
		{DefaultEnvPrefix, "CARLOS_MAIL_FROM"},
	} {
		got, err := MailFromName(c.prefix)
		if err != nil || got != c.want {
			t.Errorf("MailFromName(%q) = %q, %v; want %q", c.prefix, got, err, c.want)
		}
	}
	for _, bad := range []string{"_SMTP", "CARLOS", "CARLOS_SMTPX", "", "SMTP"} {
		if got, err := MailFromName(bad); !errors.Is(err, ErrPrefixNotSMTP) || got != "" {
			t.Errorf("MailFromName(%q) = %q, %v; want ErrPrefixNotSMTP", bad, got, err)
		}
	}
}

// Test 8.1 at the walk level: after SwitchOn the default bundle and an
// owned environment that existed at the flip hold <stem>_MAIL_FROM and no
// credential; the environment's IAM user is reaped; the app's is kept.
func TestSwitchOnRendersNoCredential(t *testing.T) {
	ctx, s, p, _, now := switchFixture(t)
	envUser := EnvironmentUserName(subAcct, subApp, "team")
	appUser := UserName(subAcct, subApp)
	before, _, _ := Get(ctx, s, subAcct, subApp)
	appKey := before.Provisioned.KeyID

	rec, err := SwitchOn(ctx, s, p, subAcct, subApp, []string{"team"}, "owner@example.test", now)
	if err != nil {
		t.Fatalf("SwitchOn: %v", err)
	}
	assertSwitchedBundle(t, bundle(t, ctx, s, ""), "default bundle")
	team := bundle(t, ctx, s, "team")
	assertSwitchedBundle(t, team, "owned environment")
	if team.Vars["TEAM_ONLY"].Value != "1" || !team.Owned() {
		t.Errorf("the team's own bundle state was lost: %+v", team)
	}
	if _, ok := p.Users[envUser]; ok {
		t.Error("the environment's IAM user survived the switch")
	}
	if c, _ := GetCallerIndex(ctx, s, envUser); c != nil {
		t.Error("the environment user's caller index entry survived the switch")
	}
	if rec.Environments != nil {
		t.Errorf("record environments = %v, want none", rec.Environments)
	}
	if rec.Provisioned == nil || rec.Provisioned.KeyID != appKey {
		t.Fatalf("app-level credential = %+v, want kept with key %s", rec.Provisioned, appKey)
	}
	if u, ok := p.Users[appUser]; !ok || !u.Keys[appKey].Active {
		t.Error("the app-level user or its key was not kept for the overlap week")
	}
	sn, _, _ := GetSender(ctx, s, subAcct, subApp, SenderAppID)
	if !Switched(sn) || !sn.Submission.At.Equal(now) || sn.Submission.By != "owner@example.test" {
		t.Fatalf("submission = %+v", sn.Submission)
	}
	// Idempotent: a re-run keeps the original At and By.
	if _, err := SwitchOn(ctx, s, p, subAcct, subApp, []string{"team"}, "other@example.test", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	sn, _, _ = GetSender(ctx, s, subAcct, subApp, SenderAppID)
	if !sn.Submission.At.Equal(now) || sn.Submission.By != "owner@example.test" {
		t.Fatalf("re-run submission = %+v, want the first switch kept", sn.Submission)
	}
	assertSwitchedBundle(t, bundle(t, ctx, s, ""), "default bundle after a re-run")
}

func TestSwitchOnRefusesBeforeWriting(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	p := newCounting(NewMemProvisioner("1"))
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)

	if _, err := SwitchOn(ctx, s, p, "bab", "blog", nil, "o", now); !errors.Is(err, ErrNotDeclared) {
		t.Fatalf("undeclared = %v, want ErrNotDeclared", err)
	}
	// Declared before Declare refused such a prefix (#1895).
	if _, err := Put(ctx, s, "bab", "blog", &Record{Declared: &Declared{EnvPrefix: "BLOG", From: "noreply@x.com", At: now, By: "o@example.test"}}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := SwitchOn(ctx, s, p, "bab", "blog", nil, "o", now); !errors.Is(err, ErrNotProvisioned) {
		t.Fatalf("never enabled = %v, want ErrNotProvisioned", err)
	}
	rec, etag, _ := Get(ctx, s, "bab", "blog")
	rec.Provisioned = &Provisioned{IAMUser: UserName("bab", "blog"), KeyID: "K1", Active: true, At: now}
	etag, err := Put(ctx, s, "bab", "blog", rec, etag)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := appconfig.Apply(ctx, s, "bab", "blog", map[string]appconfig.Var{"BLOG_FROM": {Kind: "env", Value: "noreply@x.com"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := SwitchOn(ctx, s, p, "bab", "blog", nil, "o", now); !errors.Is(err, ErrPrefixNotSMTP) {
		t.Fatalf("prefix BLOG = %v, want ErrPrefixNotSMTP", err)
	}
	if _, after, _ := Get(ctx, s, "bab", "blog"); after != etag {
		t.Error("the refused switch wrote the sender")
	}
	if sn, _, _ := GetSender(ctx, s, "bab", "blog", SenderAppID); sn.Submission != nil {
		t.Errorf("submission = %+v after a refusal", sn.Submission)
	}
	m, _ := appconfig.Get(ctx, s, "bab", "blog")
	if varNames(m) != "BLOG_FROM" {
		t.Errorf("default bundle = %s after a refusal", varNames(m))
	}
	if p.total() != 0 {
		t.Errorf("provisioner calls = %v, want none", p.calls)
	}
}

func TestSwitchOffReMints(t *testing.T) {
	ctx, s, mem, seal, now := switchFixture(t)
	if _, err := SwitchOn(ctx, s, mem, subAcct, subApp, []string{"team"}, "owner@example.test", now); err != nil {
		t.Fatal(err)
	}
	// The app-level user is reaped too, so switch-off has to re-create it.
	later := now.Add(8 * 24 * time.Hour)
	if ok, err := ReapAppUserAfterSubmission(ctx, s, mem, subAcct, subApp, fakeCounts(map[string]map[string]int64{
		utcDay(now): {CallerClassMailer: 3},
	}, nil), later); err != nil || !ok {
		t.Fatalf("reap = %v, %v", ok, err)
	}
	off := later.Add(time.Hour)
	rec, err := SwitchOff(ctx, s, mem, seal, testDeployment(), subAcct, subApp, []string{"team"}, "admin@example.test", off)
	if err != nil {
		t.Fatalf("SwitchOff: %v", err)
	}
	if rec.Provisioned == nil || rec.Provisioned.IAMUser != UserName(subAcct, subApp) {
		t.Fatalf("app credential = %+v, want re-minted", rec.Provisioned)
	}
	if _, ok := mem.Users[UserName(subAcct, subApp)]; !ok {
		t.Fatal("the app-level user was not re-created")
	}
	ep := rec.Environments["team"]
	if ep == nil || ep.IAMUser != EnvironmentUserName(subAcct, subApp, "team") {
		t.Fatalf("environment credential = %+v, want re-minted", ep)
	}
	for env, key := range map[string]string{"": rec.Provisioned.KeyID, "team": ep.KeyID} {
		m := bundle(t, ctx, s, env)
		if _, ok := m.Vars[subMailFrom]; ok {
			t.Errorf("bundle %q still holds %s", env, subMailFrom)
		}
		missing, err := EnvDeliveredIn(ctx, s, subAcct, subApp, env, "HARBOURMAIL_SMTP", key, subFrom)
		if err != nil || len(missing) != 0 {
			t.Errorf("bundle %q missing %v (%v)", env, missing, err)
		}
	}
	sn, _, _ := GetSender(ctx, s, subAcct, subApp, SenderAppID)
	if Switched(sn) || !sn.Submission.At.Equal(off) || sn.Submission.By != "admin@example.test" {
		t.Fatalf("submission = %+v, want off at %v", sn.Submission, off)
	}
	if sn.Submission.AppUserReapedAt == nil || !sn.Submission.AppUserReapedAt.Equal(later) {
		t.Errorf("AppUserReapedAt = %v, want kept as history", sn.Submission.AppUserReapedAt)
	}
	// Idempotent.
	if _, err := SwitchOff(ctx, s, mem, seal, testDeployment(), subAcct, subApp, []string{"team"}, "admin@example.test", off); err != nil {
		t.Fatalf("second SwitchOff: %v", err)
	}
}

func TestEnableRotateWhileSwitched(t *testing.T) {
	ctx, s, mem, seal, now := switchFixture(t)
	if _, err := SwitchOn(ctx, s, mem, subAcct, subApp, []string{"team"}, "o", now); err != nil {
		t.Fatal(err)
	}
	p := newCounting(mem)
	def := varNames(bundle(t, ctx, s, ""))

	// Enable refreshes the kept user's policy and delivers nothing.
	rec, err := Enable(ctx, s, p, seal, testDeployment(), subAcct, subApp, now)
	if err != nil {
		t.Fatalf("Enable while switched: %v", err)
	}
	if p.calls["MintKey"] != 0 || p.calls["ReapKeys"] != 0 || p.calls["EnsureUser"] != 1 {
		t.Fatalf("Enable while switched made %v, want one EnsureUser and nothing else", p.calls)
	}
	if rec.Provisioned == nil {
		t.Fatal("Enable dropped the kept credential")
	}
	if got := varNames(bundle(t, ctx, s, "")); got != def {
		t.Fatalf("Enable while switched changed the default bundle: %s -> %s", def, got)
	}
	assertSwitchedBundle(t, bundle(t, ctx, s, ""), "default bundle after Enable")

	p.calls = map[string]int{}
	if _, err := Rotate(ctx, s, p, seal, testDeployment(), subAcct, subApp, now); !errors.Is(err, ErrSubmissionOn) {
		t.Fatalf("Rotate while switched = %v, want ErrSubmissionOn", err)
	}
	if _, err := EnableEnvironment(ctx, s, p, seal, testDeployment(), subAcct, subApp, "team", now); !errors.Is(err, ErrSubmissionOn) {
		t.Fatalf("EnableEnvironment while switched = %v, want ErrSubmissionOn", err)
	}
	if p.total() != 0 {
		t.Fatalf("refused walks made provisioner calls: %v", p.calls)
	}
	assertSwitchedBundle(t, bundle(t, ctx, s, "team"), "owned environment after the refusals")

	// Once the app-level user is reaped, Enable makes no call at all.
	if ok, err := ReapAppUserAfterSubmission(ctx, s, mem, subAcct, subApp, fakeCounts(map[string]map[string]int64{
		utcDay(now): {CallerClassMailer: 1},
	}, nil), now.Add(7*24*time.Hour)); err != nil || !ok {
		t.Fatalf("reap = %v, %v", ok, err)
	}
	p.calls = map[string]int{}
	rec, err = Enable(ctx, s, p, seal, testDeployment(), subAcct, subApp, now)
	if err != nil || rec.Provisioned != nil {
		t.Fatalf("Enable after the reap = %+v, %v; want the record unchanged", rec, err)
	}
	if p.total() != 0 {
		t.Fatalf("Enable after the reap made %v, want no provisioner call", p.calls)
	}
	if _, ok := mem.Users[UserName(subAcct, subApp)]; ok {
		t.Fatal("Enable re-created the reaped app-level user while switched")
	}
}

// Plan round 1 P1-1: an owned environment created after the flip gets the
// From variable alone, and loses it on release.
func TestDeliverMailFromIn(t *testing.T) {
	ctx, s, mem, _, now := switchFixture(t)
	if err := DeliverMailFromIn(ctx, s, subAcct, subApp, "team"); !errors.Is(err, ErrSubmissionOff) {
		t.Fatalf("DeliverMailFromIn on an unswitched app = %v, want ErrSubmissionOff", err)
	}
	if _, ok := bundle(t, ctx, s, "team").Vars[subMailFrom]; ok {
		t.Fatal("DeliverMailFromIn wrote to an unswitched app")
	}
	if _, err := SwitchOn(ctx, s, mem, subAcct, subApp, []string{"team"}, "o", now); err != nil {
		t.Fatal(err)
	}
	if err := DeliverMailFromIn(ctx, s, subAcct, subApp, "late"); !errors.Is(err, ErrEnvironmentNotOwned) {
		t.Fatalf("DeliverMailFromIn into a missing environment = %v, want ErrEnvironmentNotOwned", err)
	}
	if _, found, _ := getEnv(ctx, s, "late"); found {
		t.Fatal("DeliverMailFromIn minted a bundle")
	}
	if _, err := appconfig.ApplyEnvironmentOwned(ctx, s, subAcct, subApp, "late", "beta",
		map[string]appconfig.Var{"X": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	p := newCounting(mem)
	if err := DeliverMailFromIn(ctx, s, subAcct, subApp, "late"); err != nil {
		t.Fatalf("DeliverMailFromIn: %v", err)
	}
	late := bundle(t, ctx, s, "late")
	if got := varNames(late); got != subMailFrom+",X" {
		t.Fatalf("new environment holds %s, want exactly %s and the team's X", got, subMailFrom)
	}
	assertSwitchedBundle(t, late, "new environment")
	etag, _, _ := getEnv(ctx, s, "late")
	if err := DeliverMailFromIn(ctx, s, subAcct, subApp, "late"); err != nil {
		t.Fatal(err)
	}
	if again, _, _ := getEnv(ctx, s, "late"); again != etag {
		t.Error("a repeat DeliverMailFromIn rewrote the bundle")
	}
	if c, _ := GetCallerIndex(ctx, s, EnvironmentUserName(subAcct, subApp, "late")); c != nil {
		t.Error("DeliverMailFromIn wrote a caller index entry")
	}
	// Release: none of the six remain, the team's own variable does.
	if _, err := ReapEnvironment(ctx, s, p, subAcct, subApp, "late"); err != nil {
		t.Fatalf("ReapEnvironment: %v", err)
	}
	if got := varNames(bundle(t, ctx, s, "late")); got != "X" {
		t.Fatalf("released environment holds %s, want only X", got)
	}
	if p.total() != 0 {
		t.Fatalf("delivery and release made provisioner calls: %v", p.calls)
	}
	// Idempotent release.
	if _, err := ReapEnvironment(ctx, s, p, subAcct, subApp, "late"); err != nil {
		t.Fatal(err)
	}
}

func getEnv(ctx context.Context, s release.Store, env string) (string, bool, error) {
	_, etag, found, err := appconfig.GetEnvironment(ctx, s, subAcct, subApp, env)
	return etag, found, err
}

// Decision 8: once the app-level user is reaped, a pause is the record's
// alone and no key call is made.
func TestPauseSwitchedSenderWithoutProvisioned(t *testing.T) {
	ctx, s, mem, _, now := switchFixture(t)
	if _, err := SwitchOn(ctx, s, mem, subAcct, subApp, []string{"team"}, "o", now); err != nil {
		t.Fatal(err)
	}
	if ok, err := ReapAppUserAfterSubmission(ctx, s, mem, subAcct, subApp, fakeCounts(map[string]map[string]int64{
		utcDay(now): {CallerClassMailer: 1},
	}, nil), now.Add(7*24*time.Hour)); err != nil || !ok {
		t.Fatalf("reap = %v, %v", ok, err)
	}
	p := newCounting(mem)
	sn, err := SetSenderPaused(ctx, s, p, subAcct, subApp, SenderAppID, true, PauseKindRate, now)
	if err != nil {
		t.Fatalf("pause a switched sender with no user: %v", err)
	}
	if sn.Pause == nil || sn.Pause.Kind != PauseKindRate || sn.Provisioned != nil {
		t.Fatalf("sender = pause %+v provisioned %+v", sn.Pause, sn.Provisioned)
	}
	if sn, err = SetSenderPaused(ctx, s, p, subAcct, subApp, SenderAppID, false, "", now); err != nil || sn.Pause != nil {
		t.Fatalf("resume = %+v, %v", sn, err)
	}
	if p.total() != 0 {
		t.Fatalf("pause of a reaped sender made key calls: %v", p.calls)
	}
	// Neither a user nor the switch: nothing can send, nothing to pause.
	if _, err := Declare(ctx, s, subAcct, "plain", "PLAIN_SMTP", "noreply@x.com", "o@example.test", now); err != nil {
		t.Fatal(err)
	}
	if _, err := SetSenderPaused(ctx, s, p, subAcct, "plain", SenderAppID, true, "", now); !errors.Is(err, ErrNotProvisioned) {
		t.Fatalf("pause of a sender with neither = %v, want ErrNotProvisioned", err)
	}
}

// fakeCounts is Store.MailCallerSends over a fixed set of per-day counts:
// every day on or after sinceDay, summed by class.
func fakeCounts(days map[string]map[string]int64, err error) func(acct, app, sinceDay string) (map[string]int64, error) {
	return func(acct, app, sinceDay string) (map[string]int64, error) {
		if err != nil {
			return nil, err
		}
		out := map[string]int64{}
		for day, classes := range days {
			if day >= sinceDay {
				for class, n := range classes {
					out[class] += n
				}
			}
		}
		return out, nil
	}
}

func TestReapAppUserAfterSubmission(t *testing.T) {
	day := func(t0 time.Time, d int) string { return utcDay(t0.Add(time.Duration(d) * 24 * time.Hour)) }
	cases := []struct {
		name    string
		after   time.Duration
		days    func(t0 time.Time) map[string]map[string]int64
		err     error
		rename  bool
		wantErr bool
		want    bool
	}{
		{name: "six days", after: 6 * 24 * time.Hour,
			days: func(t0 time.Time) map[string]map[string]int64 {
				return map[string]map[string]int64{day(t0, 0): {CallerClassMailer: 5}}
			}},
		{name: "app_user send in the last seven days", after: 8 * 24 * time.Hour,
			days: func(t0 time.Time) map[string]map[string]int64 {
				return map[string]map[string]int64{day(t0, 0): {CallerClassMailer: 5}, day(t0, 2): {CallerClassAppUser: 1}}
			}},
		{name: "no mailer send since the switch", after: 8 * 24 * time.Hour,
			days: func(t0 time.Time) map[string]map[string]int64 {
				return map[string]map[string]int64{day(t0, -1): {CallerClassMailer: 5}, day(t0, 3): {CallerClassOther: 2}}
			}},
		{name: "counts error", after: 8 * 24 * time.Hour, err: errors.New("db down"), wantErr: true,
			days: func(t0 time.Time) map[string]map[string]int64 {
				return map[string]map[string]int64{day(t0, 0): {CallerClassMailer: 5}}
			}},
		{name: "a day whose sends were not all recorded", after: 8 * 24 * time.Hour,
			days: func(t0 time.Time) map[string]map[string]int64 {
				return map[string]map[string]int64{day(t0, 0): {CallerClassMailer: 5}, day(t0, 4): {CallerClassUnrecorded: 1}}
			}},
		{name: "renamed user", after: 8 * 24 * time.Hour, rename: true,
			days: func(t0 time.Time) map[string]map[string]int64 {
				return map[string]map[string]int64{day(t0, 0): {CallerClassMailer: 5}}
			}},
		{name: "done, an old app_user send and an other send do not block", after: 8 * 24 * time.Hour, want: true,
			days: func(t0 time.Time) map[string]map[string]int64 {
				return map[string]map[string]int64{day(t0, 0): {CallerClassMailer: 5, CallerClassAppUser: 9}, day(t0, 7): {CallerClassOther: 4}}
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx, s, mem, _, t0 := switchFixture(t)
			if _, err := SwitchOn(ctx, s, mem, subAcct, subApp, []string{"team"}, "o", t0); err != nil {
				t.Fatal(err)
			}
			appUser := UserName(subAcct, subApp)
			if c.rename {
				rec, etag, _ := Get(ctx, s, subAcct, subApp)
				rec.Provisioned.IAMUser = UserName(subAcct, "oldname")
				if _, err := Put(ctx, s, subAcct, subApp, rec, etag); err != nil {
					t.Fatal(err)
				}
			}
			_, etag, _ := Get(ctx, s, subAcct, subApp)
			identities := len(mem.Identities)
			p := newCounting(mem)
			now := t0.Add(c.after)
			got, err := ReapAppUserAfterSubmission(ctx, s, p, subAcct, subApp, fakeCounts(c.days(t0), c.err), now)
			if (err != nil) != c.wantErr || got != c.want {
				t.Fatalf("reap = %v, %v; want %v (error %v)", got, err, c.want, c.wantErr)
			}
			rec, after, _ := Get(ctx, s, subAcct, subApp)
			sn, _, _ := GetSender(ctx, s, subAcct, subApp, SenderAppID)
			if !c.want {
				if after != etag || p.total() != 0 {
					t.Fatalf("a refused reap changed something: etag moved %v, calls %v", after != etag, p.calls)
				}
				if _, ok := mem.Users[appUser]; !ok && !c.rename {
					t.Fatal("a refused reap deleted the user")
				}
				return
			}
			if _, ok := mem.Users[appUser]; ok {
				t.Error("the app-level user survived the reap")
			}
			if p.calls["DeleteUser"] != 1 || p.calls["ReapKeys"] != 1 {
				t.Errorf("reap calls = %v", p.calls)
			}
			if len(mem.Identities) != identities || len(mem.Identities) == 0 {
				t.Error("the reap touched the SES identity")
			}
			if c, _ := GetCallerIndex(ctx, s, appUser); c != nil {
				t.Error("the app-level user's caller index entry survived")
			}
			if rec.Provisioned != nil || !Switched(sn) || sn.Submission.AppUserReapedAt == nil || !sn.Submission.AppUserReapedAt.Equal(now) {
				t.Fatalf("after the reap: provisioned %+v submission %+v", rec.Provisioned, sn.Submission)
			}
			if !sn.Submission.At.Equal(t0) {
				t.Errorf("the reap moved the switch time to %v", sn.Submission.At)
			}
			// Already reaped: nothing more.
			p.calls = map[string]int{}
			if again, err := ReapAppUserAfterSubmission(ctx, s, p, subAcct, subApp, fakeCounts(c.days(t0), nil), now.Add(time.Hour)); again || err != nil || p.total() != 0 {
				t.Fatalf("second reap = %v, %v, calls %v", again, err, p.calls)
			}
		})
	}
	// An app that is not switched is never reaped.
	ctx, s, mem, _, t0 := switchFixture(t)
	if got, err := ReapAppUserAfterSubmission(ctx, s, mem, subAcct, subApp, fakeCounts(map[string]map[string]int64{utcDay(t0): {CallerClassMailer: 1}}, nil), t0.Add(30*24*time.Hour)); got || err != nil {
		t.Fatalf("reap of an unswitched app = %v, %v", got, err)
	}
}

// Review P2-5: on, reap, off, on again, then a month later. The second
// switch-on found a re-minted app-level user, so it starts a new overlap
// week with no reap mark, and that user is reaped in its turn.
func TestReapAgainAfterSwitchOffAndOn(t *testing.T) {
	ctx, s, mem, seal, t0 := switchFixture(t)
	mailer := func(t0 time.Time) map[string]map[string]int64 {
		return map[string]map[string]int64{utcDay(t0): {CallerClassMailer: 3}}
	}
	if _, err := SwitchOn(ctx, s, mem, subAcct, subApp, []string{"team"}, "o", t0); err != nil {
		t.Fatal(err)
	}
	reap1 := t0.Add(8 * 24 * time.Hour)
	if ok, err := ReapAppUserAfterSubmission(ctx, s, mem, subAcct, subApp, fakeCounts(mailer(t0), nil), reap1); !ok || err != nil {
		t.Fatalf("first reap = %v, %v", ok, err)
	}
	off := reap1.Add(time.Hour)
	if _, err := SwitchOff(ctx, s, mem, seal, testDeployment(), subAcct, subApp, []string{"team"}, "o", off); err != nil {
		t.Fatal(err)
	}
	on2 := off.Add(time.Hour)
	if _, err := SwitchOn(ctx, s, mem, subAcct, subApp, []string{"team"}, "o", on2); err != nil {
		t.Fatal(err)
	}
	sn, _, _ := GetSender(ctx, s, subAcct, subApp, SenderAppID)
	if sn.Submission.AppUserReapedAt != nil {
		t.Fatalf("the second switch carried the first reap mark: %v", sn.Submission.AppUserReapedAt)
	}
	if _, ok := mem.Users[UserName(subAcct, subApp)]; !ok {
		t.Fatal("switch-off did not re-mint the app-level user")
	}
	later := on2.Add(30 * 24 * time.Hour)
	if ok, err := ReapAppUserAfterSubmission(ctx, s, mem, subAcct, subApp, fakeCounts(mailer(on2), nil), later); !ok || err != nil {
		t.Fatalf("the re-minted user was not reaped after the second switch: %v, %v", ok, err)
	}
	if _, ok := mem.Users[UserName(subAcct, subApp)]; ok {
		t.Fatal("the re-minted app-level user survived")
	}
}

// Fable P3: a switch-off of a reaped app that re-mints the app-level user
// and fails before it turns the switch off leaves a switched app with a
// user again. The reap mark is history, not a bar: that user is reaped in
// its turn.
func TestReapAfterAPartFailedSwitchOffOfAReapedApp(t *testing.T) {
	ctx, s, mem, seal, t0 := switchFixture(t)
	mailer := map[string]map[string]int64{utcDay(t0): {CallerClassMailer: 3}}
	if _, err := SwitchOn(ctx, s, mem, subAcct, subApp, []string{"team"}, "o", t0); err != nil {
		t.Fatal(err)
	}
	reap1 := t0.Add(8 * 24 * time.Hour)
	if ok, err := ReapAppUserAfterSubmission(ctx, s, mem, subAcct, subApp, fakeCounts(mailer, nil), reap1); !ok || err != nil {
		t.Fatalf("first reap = %v, %v", ok, err)
	}
	// The switch-off re-mints the app-level user, then its write to the
	// team environment fails: the switch stays on.
	failing := &failTeamStore{Store: s}
	if _, err := SwitchOff(ctx, failing, mem, seal, testDeployment(), subAcct, subApp, []string{"team"}, "o", reap1.Add(time.Hour)); err == nil {
		t.Fatal("the switch-off did not fail")
	}
	sn, _, _ := GetSender(ctx, s, subAcct, subApp, SenderAppID)
	if !Switched(sn) || sn.Provisioned == nil || sn.Submission.AppUserReapedAt == nil {
		t.Fatalf("after the part-failed switch-off: switched %v, provisioned %v, reaped mark %v", Switched(sn), sn.Provisioned, sn.Submission.AppUserReapedAt)
	}
	later := reap1.Add(2 * time.Hour)
	if ok, err := ReapAppUserAfterSubmission(ctx, s, mem, subAcct, subApp, fakeCounts(mailer, nil), later); !ok || err != nil {
		t.Fatalf("the re-minted user of a switched app was not reaped: %v, %v", ok, err)
	}
	if _, ok := mem.Users[UserName(subAcct, subApp)]; ok {
		t.Fatal("the re-minted app-level user survived")
	}
}

// failTeamStore fails every write to the team environment's bundle.
type failTeamStore struct{ release.Store }

func (f *failTeamStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if strings.Contains(key, "environments/team.json") {
		return "", errors.New("simulated store failure")
	}
	return f.Store.Put(ctx, key, body, ifMatch)
}

// Review P3s: while switched the env prefix stays locked even once the
// app-level user is reaped, and Enable delivers a re-declared From to the
// default bundle (before and after the reap).
func TestSwitchedDeclareAndEnable(t *testing.T) {
	ctx, s, mem, seal, t0 := switchFixture(t)
	if _, err := SwitchOn(ctx, s, mem, subAcct, subApp, []string{"team"}, "o", t0); err != nil {
		t.Fatal(err)
	}
	rec, _, _ := Get(ctx, s, subAcct, subApp)
	prefix := rec.Declared.EnvPrefix
	mf, _ := MailFromName(prefix)
	at := rec.Declared.From[strings.LastIndex(rec.Declared.From, "@"):]
	check := func(want string) {
		t.Helper()
		m, err := appconfig.Get(ctx, s, subAcct, subApp)
		if err != nil {
			t.Fatal(err)
		}
		if got := m.Vars[mf].Value; got != want {
			t.Fatalf("default bundle %s = %q, want %q", mf, got, want)
		}
	}
	for i, phase := range []string{"overlap week", "after the reap"} {
		if i == 1 {
			ok, err := ReapAppUserAfterSubmission(ctx, s, mem, subAcct, subApp,
				fakeCounts(map[string]map[string]int64{utcDay(t0): {CallerClassMailer: 1}}, nil), t0.Add(8*24*time.Hour))
			if !ok || err != nil {
				t.Fatalf("reap = %v, %v", ok, err)
			}
		}
		from := "new" + strconv.Itoa(i) + at
		if _, err := Declare(ctx, s, subAcct, subApp, prefix, from, "o", t0); err != nil {
			t.Fatalf("%s: re-declare: %v", phase, err)
		}
		if _, err := Enable(ctx, s, mem, seal, testDeployment(), subAcct, subApp, t0); err != nil {
			t.Fatalf("%s: enable: %v", phase, err)
		}
		check(from)
		if _, err := Declare(ctx, s, subAcct, subApp, "OTHER_SMTP", from, "o", t0); err == nil {
			t.Fatalf("%s: the prefix moved while switched", phase)
		}
	}
}
