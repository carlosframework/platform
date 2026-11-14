package mail

// Per-environment credentials (team-scoped credentials §3a, tests §8.17 and
// §8.19 at the walk level): an owned environment gets its own IAM user and
// key, delivered into its own bundle; the default bundle is untouched;
// rotation, finish, pause and teardown cover the environment's user; reap
// revokes it and takes the five variables back out.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/dnsrec"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/release"
)

func TestEnvironmentUserNameAndCallerParsing(t *testing.T) {
	short := EnvironmentUserName("bag", "harbourmail", "team")
	if short != "carlos-mail-bag-harbourmail+e+team" {
		t.Fatalf("EnvironmentUserName = %q", short)
	}
	long := EnvironmentUserName("bag", "harbourmail", strings.Repeat("x", 32))
	if len(long) > 64 || !strings.HasPrefix(long, "carlos-mail-bag-harbourmail+e+") {
		t.Fatalf("long environment name = %q (%d chars)", long, len(long))
	}
	if long != EnvironmentUserName("bag", "harbourmail", strings.Repeat("x", 32)) {
		t.Fatal("the hashed name is not stable")
	}
	for _, caller := range []string{short, long, "arn:aws:iam::123456789012:user/carlos/" + short} {
		acct, app, ok := AppOfCaller(caller)
		if !ok || acct != "bag" || app != "harbourmail" {
			t.Errorf("AppOfCaller(%q) = %q, %q, %v; want bag/harbourmail", caller, acct, app, ok)
		}
	}
	if _, _, ok := AppOfCaller("carlos-mail-bag-harbourmail+e+"); ok {
		t.Error("an environment user with no environment parsed")
	}
}

func TestEnableEnvironmentMintsADistinctCredentialIntoTheOwnedBundle(t *testing.T) {
	ctx, s, p, pub, now := enableFixture(t)
	rec, err := Enable(ctx, s, p, mailTestSealer(pub, "bag", "harbourmail"), testDeployment(), "bag", "harbourmail", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EnableEnvironment(ctx, s, p, mailTestSealer(pub, "bag", "harbourmail"), testDeployment(), "bag", "harbourmail", "team", now); err != ErrEnvironmentNotOwned {
		t.Fatalf("EnableEnvironment of a missing environment = %v, want ErrEnvironmentNotOwned", err)
	}
	if err := saveUnownedEnvironment(ctx, s, "bag", "harbourmail", "plain"); err != nil {
		t.Fatal(err)
	}
	if _, err := EnableEnvironment(ctx, s, p, mailTestSealer(pub, "bag", "harbourmail"), testDeployment(), "bag", "harbourmail", "plain", now); err != ErrEnvironmentNotOwned {
		t.Fatalf("EnableEnvironment of an unowned environment = %v, want ErrEnvironmentNotOwned", err)
	}
	if _, err := appconfig.ApplyEnvironmentOwned(ctx, s, "bag", "harbourmail", "team", "alta",
		map[string]appconfig.Var{"TEAM_ONLY": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	before, _ := appconfig.Get(ctx, s, "bag", "harbourmail")
	rec, err = EnableEnvironment(ctx, s, p, mailTestSealer(pub, "bag", "harbourmail"), testDeployment(), "bag", "harbourmail", "team", now)
	if err != nil {
		t.Fatalf("EnableEnvironment: %v", err)
	}
	ep := rec.Environments["team"]
	if ep == nil || ep.IAMUser != "carlos-mail-bag-harbourmail+e+team" || ep.KeyID == "" || !ep.Active {
		t.Fatalf("environment block = %+v", ep)
	}
	if ep.KeyID == rec.Provisioned.KeyID || ep.IAMUser == rec.Provisioned.IAMUser {
		t.Fatal("the environment shares the app's user or key")
	}
	u, ok := p.Users[ep.IAMUser]
	if !ok || u.Policy != p.Users[rec.Provisioned.IAMUser].Policy {
		t.Fatalf("environment user = %+v, want the app's policy under its own principal", u)
	}
	env, err := appconfig.LoadEnvironment(ctx, s, "bag", "harbourmail", "team")
	if err != nil {
		t.Fatal(err)
	}
	if !env.Owned() || env.Schema != 2 {
		t.Fatalf("the walk dropped the owner mark: %+v", env)
	}
	if env.Vars["HARBOURMAIL_SMTP_USER"].Value != ep.KeyID || env.Vars["HARBOURMAIL_SMTP_PASS"].Kind != "secret" || env.Vars["TEAM_ONLY"].Value != "1" {
		t.Fatalf("environment vars = %v", env.Vars)
	}
	def, _ := appconfig.Get(ctx, s, "bag", "harbourmail")
	if len(def.Vars) != len(before.Vars) {
		t.Fatalf("the default bundle changed: %v -> %v", before.Vars, def.Vars)
	}
	if env.Vars["HARBOURMAIL_SMTP_PASS"].Envelope == def.Vars["HARBOURMAIL_SMTP_PASS"].Envelope ||
		env.Vars["HARBOURMAIL_SMTP_USER"].Value == def.Vars["HARBOURMAIL_SMTP_USER"].Value {
		t.Fatal("the environment carries the app's credential")
	}
	// The public coordinates are the app's by design.
	for _, k := range []string{"HARBOURMAIL_SMTP_HOST", "HARBOURMAIL_SMTP_PORT", "HARBOURMAIL_SMTP_FROM"} {
		if env.Vars[k].Value != def.Vars[k].Value {
			t.Errorf("%s differs between the environment and the app", k)
		}
	}
	// Idempotent: a healthy delivery mints nothing.
	again, err := EnableEnvironment(ctx, s, p, mailTestSealer(pub, "bag", "harbourmail"), testDeployment(), "bag", "harbourmail", "team", now)
	if err != nil || again.Environments["team"].KeyID != ep.KeyID {
		t.Fatalf("second EnableEnvironment = %+v, %v; want the same key", again.Environments["team"], err)
	}
	if n := len(p.Users[ep.IAMUser].Keys); n != 1 {
		t.Fatalf("environment user holds %d keys after a repeat, want 1", n)
	}
	// Two owned environments: two users, two keys.
	if _, err := appconfig.ApplyEnvironmentOwned(ctx, s, "bag", "harbourmail", "team-2", "beta",
		map[string]appconfig.Var{"X": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	rec, err = EnableEnvironment(ctx, s, p, mailTestSealer(pub, "bag", "harbourmail"), testDeployment(), "bag", "harbourmail", "team-2", now)
	if err != nil || rec.Environments["team-2"] == nil || rec.Environments["team-2"].KeyID == ep.KeyID {
		t.Fatalf("second environment = %+v, %v", rec.Environments, err)
	}
}

func TestEnvironmentCredentialRotatesPausesAndTearsDownWithTheApp(t *testing.T) {
	ctx, s, p, pub, now := enableFixture(t)
	if _, err := Enable(ctx, s, p, mailTestSealer(pub, "bag", "harbourmail"), testDeployment(), "bag", "harbourmail", now); err != nil {
		t.Fatal(err)
	}
	if _, err := appconfig.ApplyEnvironmentOwned(ctx, s, "bag", "harbourmail", "team", "alta",
		map[string]appconfig.Var{"TEAM_ONLY": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	rec, err := EnableEnvironment(ctx, s, p, mailTestSealer(pub, "bag", "harbourmail"), testDeployment(), "bag", "harbourmail", "team", now)
	if err != nil {
		t.Fatal(err)
	}
	first := rec.Environments["team"].KeyID
	rec, err = Rotate(ctx, s, p, mailTestSealer(pub, "bag", "harbourmail"), testDeployment(), "bag", "harbourmail", now)
	if err != nil {
		t.Fatal(err)
	}
	ep := rec.Environments["team"]
	if ep.PrevKeyID != first || ep.KeyID == first || ep.KeyID == "" {
		t.Fatalf("after rotate: %+v, want a fresh key with %s pending", ep, first)
	}
	env, _ := appconfig.LoadEnvironment(ctx, s, "bag", "harbourmail", "team")
	if env.Vars["HARBOURMAIL_SMTP_USER"].Value != ep.KeyID {
		t.Fatalf("the rotated key was not delivered: %v", env.Vars)
	}
	if len(p.Users[ep.IAMUser].Keys) != 2 {
		t.Fatalf("environment user holds %d keys mid-rotation, want 2", len(p.Users[ep.IAMUser].Keys))
	}
	rec, err = RotateFinish(ctx, s, p, "bag", "harbourmail")
	if err != nil || rec.Environments["team"].PrevKeyID != "" || len(p.Users[ep.IAMUser].Keys) != 1 {
		t.Fatalf("after finish: %+v, %v, keys %v", rec.Environments["team"], err, p.Users[ep.IAMUser].Keys)
	}
	rec, err = SetPaused(ctx, s, p, "bag", "harbourmail", true, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Environments["team"].Active || p.Users[ep.IAMUser].Keys[rec.Environments["team"].KeyID].Active {
		t.Fatal("the app's pause left the environment's key active")
	}
	if rec, err = SetPaused(ctx, s, p, "bag", "harbourmail", false, "", now); err != nil || !rec.Environments["team"].Active {
		t.Fatalf("resume: %+v, %v", rec.Environments["team"], err)
	}
	// Reap: the user and its keys go, the five come out of the bundle, the
	// team's own key stays, the record drops the entry.
	rec, err = ReapEnvironment(ctx, s, p, "bag", "harbourmail", "team")
	if err != nil || rec.Environments != nil {
		t.Fatalf("reap: %+v, %v", rec.Environments, err)
	}
	if u := p.Users[ep.IAMUser]; u != nil && !u.Deleted {
		t.Fatal("the environment user survived the reap")
	}
	env, _ = appconfig.LoadEnvironment(ctx, s, "bag", "harbourmail", "team")
	if _, ok := env.Vars["HARBOURMAIL_SMTP_PASS"]; ok || env.Vars["TEAM_ONLY"].Value != "1" || !env.Owned() {
		t.Fatalf("after reap: %+v", env)
	}
	if _, err := ReapEnvironment(ctx, s, p, "bag", "harbourmail", "team"); err != nil {
		t.Fatalf("a second reap: %v", err)
	}
	// Teardown deletes an environment's user with the app's.
	rec, err = EnableEnvironment(ctx, s, p, mailTestSealer(pub, "bag", "harbourmail"), testDeployment(), "bag", "harbourmail", "team", now)
	if err != nil {
		t.Fatal(err)
	}
	user := rec.Environments["team"].IAMUser
	if err := Teardown(ctx, s, p, dnsrec.NewMemWriter(), testDeployment(), "bag", "harbourmail"); err != nil {
		t.Fatal(err)
	}
	if u := p.Users[user]; u != nil && !u.Deleted {
		t.Fatal("teardown left the environment user")
	}
}

// saveUnownedEnvironment is the test's unowned environment writer.
func saveUnownedEnvironment(ctx context.Context, s release.Store, acct, app, env string) error {
	return appconfig.SaveEnvironment(ctx, s, acct, app, env, map[string]appconfig.Var{"P": {Kind: "env", Value: "1"}}, nil)
}

// TestEnvironmentUserNameFitsIAMAtTheMaxima is the whole-branch review's
// P2-2: at the 16-character account and 32-character app maximum the
// readable form does not fit IAM's 64, so the budgeted hashed form is
// used, stays under the limit, names no app, and resolves through the
// caller index the walk writes at mint.
func TestEnvironmentUserNameFitsIAMAtTheMaxima(t *testing.T) {
	acct, app := strings.Repeat("a", 16), "b"+strings.Repeat("c", 31)
	for _, env := range []string{"t", "team", strings.Repeat("x", 32)} {
		name := EnvironmentUserName(acct, app, env)
		if len(name) > IAMUserNameMax {
			t.Errorf("EnvironmentUserName(%s) = %q, %d chars, over IAM's %d", env, name, len(name), IAMUserNameMax)
		}
		if !strings.HasPrefix(name, "carlos-mail-"+acct+"+e+") {
			t.Errorf("EnvironmentUserName(%s) = %q, want the budgeted form", env, name)
		}
		if name != EnvironmentUserName(acct, app, env) {
			t.Error("the budgeted name is not stable")
		}
		if _, _, ok := AppOfCaller(name); ok {
			t.Errorf("the budgeted form %q parsed by name; it carries no app", name)
		}
	}
	if EnvironmentUserName(acct, app, "team") == EnvironmentUserName(acct, app, "team-2") {
		t.Error("two environments share a budgeted name")
	}
	// Mid-sized names stay readable, and the 12-hex floor holds for the
	// longest account.
	if got := EnvironmentUserName("bag", "harbourmail", "team"); got != "carlos-mail-bag-harbourmail+e+team" {
		t.Errorf("short name = %q", got)
	}
	if n := len(EnvironmentUserName(acct, app, "team")) - len("carlos-mail-"+acct+"+e+"); n < 12 {
		t.Errorf("budgeted hash is %d hex characters, want at least 12", n)
	}
	// Resolution: the index the walk writes at mint answers for the
	// budgeted form, to the app sender.
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	name := EnvironmentUserName(acct, app, "team")
	if _, _, _, ok := SenderOfCaller(ctx, s, name, nil); ok {
		t.Fatal("an unindexed budgeted name resolved")
	}
	if err := PutCallerIndex(ctx, s, name, acct, app, SenderAppID, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, caller := range []string{name, "arn:aws:iam::123456789012:user/carlos-mail/" + name} {
		gotAcct, gotApp, sender, ok := SenderOfCaller(ctx, s, caller, nil)
		if !ok || gotAcct != acct || gotApp != app || sender != SenderAppID {
			t.Errorf("SenderOfCaller(%q) = %q, %q, %q, %v", caller, gotAcct, gotApp, sender, ok)
		}
	}
}

// Decision 8: an owned environment enabled while its app is paused gets a
// key that starts INACTIVE, whichever shape the app's pause has: the legacy
// shape (Provisioned.Active false, no Pause) and the Pause field alone (over
// a Provisioned block that still says active). The second is what only a
// reader of EffectivePause gets right.
func TestEnableEnvironmentUnderAPausedApp(t *testing.T) {
	for _, shape := range []string{"legacy", "pause-field-only"} {
		t.Run(shape, func(t *testing.T) {
			ctx, s, p, pub, now := enableFixture(t)
			if _, err := Enable(ctx, s, p, mailTestSealer(pub, "bag", "harbourmail"), testDeployment(), "bag", "harbourmail", now); err != nil {
				t.Fatal(err)
			}
			sn, etag, err := GetSender(ctx, s, "bag", "harbourmail", SenderAppID)
			if err != nil {
				t.Fatal(err)
			}
			switch shape {
			case "legacy":
				sn.Provisioned.Active, sn.Provisioned.PauseKind = false, PauseKindRate
			case "pause-field-only":
				sn.Pause = &mailwire.Pause{Kind: PauseKindRate, At: now}
			}
			if _, err := PutSender(ctx, s, "bag", "harbourmail", sn, etag); err != nil {
				t.Fatal(err)
			}
			if _, err := appconfig.ApplyEnvironmentOwned(ctx, s, "bag", "harbourmail", "team", "alta",
				map[string]appconfig.Var{"TEAM_ONLY": {Kind: "env", Value: "1"}}, nil); err != nil {
				t.Fatal(err)
			}
			rec, err := EnableEnvironment(ctx, s, p, mailTestSealer(pub, "bag", "harbourmail"), testDeployment(), "bag", "harbourmail", "team", now)
			if err != nil {
				t.Fatal(err)
			}
			ep := rec.Environments["team"]
			if ep == nil || ep.KeyID == "" {
				t.Fatalf("no environment credential minted: %+v", ep)
			}
			if ep.Active {
				t.Fatal("the environment's record says active under a paused app")
			}
			if p.Users[ep.IAMUser].Keys[ep.KeyID].Active {
				t.Fatal("the environment's key is active at the provisioner under a paused app")
			}
		})
	}
}
