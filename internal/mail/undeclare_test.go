package mail

import (
	"context"
	"crypto/ecdh"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/release"
)

// undeclareWorld is harbourmail enabled, with the owned environment "team"
// holding its own credential, and a variable of the app's own in each
// bundle.
func undeclareWorld(t *testing.T) (context.Context, release.Store, *MemProvisioner, *ecdh.PublicKey, time.Time) {
	t.Helper()
	ctx, s, p, pub, now := enableFixture(t)
	seal := mailTestSealer(pub, "bag", "harbourmail")
	if _, err := appconfig.Apply(ctx, s, "bag", "harbourmail", map[string]appconfig.Var{"OWN": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := appconfig.ApplyEnvironmentOwned(ctx, s, "bag", "harbourmail", "team", "alta",
		map[string]appconfig.Var{"TEAM_ONLY": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Enable(ctx, s, p, seal, testDeployment(), "bag", "harbourmail", now); err != nil {
		t.Fatal(err)
	}
	if _, err := EnableEnvironment(ctx, s, p, seal, testDeployment(), "bag", "harbourmail", "team", now); err != nil {
		t.Fatal(err)
	}
	return ctx, s, p, pub, now
}

// assertUndeclared: nothing the app could send with is left anywhere, and
// nothing that was not mail's is gone.
func assertUndeclared(t *testing.T, ctx context.Context, s release.Store, p *MemProvisioner) {
	t.Helper()
	if got := varNames(bundle(t, ctx, s, "")); got != "OWN" {
		t.Errorf("default bundle = %s, want OWN alone", got)
	}
	if got := varNames(bundle(t, ctx, s, "team")); got != "TEAM_ONLY" {
		t.Errorf("team bundle = %s, want TEAM_ONLY alone", got)
	}
	for name := range p.Users {
		t.Errorf("IAM user %s survives", name)
	}
	rec, _, err := Get(ctx, s, "bag", "harbourmail")
	if err != nil || rec == nil {
		t.Fatalf("record = %+v, %v", rec, err)
	}
	if rec.Declared != nil || rec.Provisioned != nil || rec.Environments != nil {
		t.Errorf("record = %+v, want no declaration and nothing provisioned", rec)
	}
}

func assertNamesFree(t *testing.T, ctx context.Context, s release.Store) {
	t.Helper()
	for _, user := range []string{UserName("bag", "harbourmail"), EnvironmentUserName("bag", "harbourmail", "team")} {
		if idx, err := GetCallerIndex(ctx, s, user); err != nil || idx != nil {
			t.Errorf("caller index of %s = %+v, %v; want none", user, idx, err)
		}
	}
}

func TestUndeclareRemovesTheAppsEmailAndLetsItChooseAnotherPrefix(t *testing.T) {
	ctx, s, p, pub, now := undeclareWorld(t)
	if _, err := ApplyGrant(ctx, s, "bag", "harbourmail", []string{"harbourmail.bag.oncarlos.com"}, 777, "operator", "ops@example.test", now); err != nil {
		t.Fatal(err)
	}
	vars, err := Undeclare(ctx, s, p, "bag", "harbourmail", []string{"team"})
	if err != nil {
		t.Fatalf("Undeclare: %v", err)
	}
	if want := slices.Sorted(slices.Values(subFive)); !slices.Equal(vars, want) {
		t.Errorf("removed = %v, want %v", vars, want)
	}
	assertUndeclared(t, ctx, s, p)
	assertNamesFree(t, ctx, s)
	rec, _, _ := Get(ctx, s, "bag", "harbourmail")
	if rec.Grant == nil || rec.Grant.DailyCap != 777 {
		t.Errorf("grant = %+v, want the operator's cap kept", rec.Grant)
	}
	if dom, _, _ := GetDomain(ctx, s, "bag", "harbourmail.bag.oncarlos.com"); dom == nil || len(dom.VerifiedARNs()) != 1 {
		t.Errorf("domain = %+v, want it kept and verified", dom)
	}
	if _, err := Undeclare(ctx, s, p, "bag", "harbourmail", nil); !errors.Is(err, ErrNotDeclared) {
		t.Errorf("a second undeclare = %v, want ErrNotDeclared", err)
	}

	if _, err := Declare(ctx, s, "bag", "harbourmail", "NEW_SMTP", subFrom, "o@example.test", now); err != nil {
		t.Fatalf("declare another prefix: %v", err)
	}
	if rec, err = Enable(ctx, s, p, mailTestSealer(pub, "bag", "harbourmail"), testDeployment(), "bag", "harbourmail", now); err != nil {
		t.Fatalf("enable again: %v", err)
	}
	if missing, err := EnvDelivered(ctx, s, "bag", "harbourmail", "NEW_SMTP", rec.Provisioned.KeyID, subFrom); err != nil || len(missing) > 0 {
		t.Errorf("missing under the new prefix = %v, %v", missing, err)
	}
	if u := p.Users[rec.Provisioned.IAMUser]; u == nil || len(u.Keys) != 1 || !u.Keys[rec.Provisioned.KeyID].Active {
		t.Errorf("user = %+v, want the one new active key", u)
	}
}

// stepStore and stepProvisioner fail the nth effect of a walk, counted over
// both, before it does anything.
type steps struct{ n, failAt int }

var errStep = errors.New("injected")

func (c *steps) next() error {
	c.n++
	if c.n == c.failAt {
		return errStep
	}
	return nil
}

type stepStore struct {
	release.Store
	c *steps
}

func (s stepStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	if err := s.c.next(); err != nil {
		return "", err
	}
	return s.Store.Put(ctx, key, body, etag)
}

func (s stepStore) Delete(ctx context.Context, key string) error {
	if err := s.c.next(); err != nil {
		return err
	}
	return s.Store.Delete(ctx, key)
}

type stepProvisioner struct {
	*MemProvisioner
	c *steps
}

func (p stepProvisioner) DeleteUser(ctx context.Context, user string) error {
	if err := p.c.next(); err != nil {
		return err
	}
	return p.MemProvisioner.DeleteUser(ctx, user)
}

// TestUndeclareInterruptedAtEveryStep stops the walk before each of its
// effects in turn. Whatever it left, every bundle names a live key or none
// of ours, the prefix is still locked, a re-run finishes, and Enable
// repairs.
func TestUndeclareInterruptedAtEveryStep(t *testing.T) {
	failed := 0 // over both recoveries
	for at := 1; ; at++ {
		for _, recovery := range []string{"undeclare", "enable"} {
			ctx, s, p, pub, now := undeclareWorld(t)
			c := &steps{failAt: at}
			_, err := Undeclare(ctx, stepStore{s, c}, stepProvisioner{p, c}, "bag", "harbourmail", []string{"team"})
			if err == nil {
				// The whole walk ran, or the effect stopped was a best-effort
				// one: appconfig's generation touch, or freeing a name once
				// the record is written.
				assertUndeclared(t, ctx, s, p)
				if c.n >= at {
					continue
				}
				assertNamesFree(t, ctx, s)
				// Two bundles, two users and the record.
				if failed != 2*5 {
					t.Fatalf("%d steps failed the walk, want 10", failed)
				}
				return
			}
			if !errors.Is(err, errStep) {
				t.Fatalf("step %d: %v, want the injected failure", at, err)
			}
			failed++
			name := fmt.Sprintf("step %d, then %s", at, recovery)
			rec, _, gerr := Get(ctx, s, "bag", "harbourmail")
			if gerr != nil || rec.Declared == nil || rec.Provisioned == nil {
				t.Fatalf("%s: record = %+v, %v; want it whole until the last write", name, rec, gerr)
			}
			for env, user := range map[string]string{"": UserName("bag", "harbourmail"), "team": EnvironmentUserName("bag", "harbourmail", "team")} {
				key := bundle(t, ctx, s, env).Vars["HARBOURMAIL_SMTP_USER"].Value
				if key == "" {
					continue
				}
				if u := p.Users[user]; u == nil || !u.Keys[key].Active {
					t.Errorf("%s: bundle %q names key %s, which is gone", name, env, key)
				}
			}
			if _, err := Declare(ctx, s, "bag", "harbourmail", "NEW_SMTP", subFrom, "o@example.test", now); err == nil {
				t.Errorf("%s: another prefix was declared over an unfinished undeclare", name)
			}
			if recovery == "undeclare" {
				if _, err := Undeclare(ctx, s, p, "bag", "harbourmail", []string{"team"}); err != nil {
					t.Errorf("%s: %v", name, err)
				}
				assertUndeclared(t, ctx, s, p)
				assertNamesFree(t, ctx, s)
				continue
			}
			seal := mailTestSealer(pub, "bag", "harbourmail")
			if _, err := Enable(ctx, s, p, seal, testDeployment(), "bag", "harbourmail", now); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			rec, err = EnableEnvironment(ctx, s, p, seal, testDeployment(), "bag", "harbourmail", "team", now)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for env, pr := range map[string]*Provisioned{"": rec.Provisioned, "team": rec.Environments["team"]} {
				missing, err := EnvDeliveredIn(ctx, s, "bag", "harbourmail", env, "HARBOURMAIL_SMTP", pr.KeyID, subFrom)
				if err != nil || len(missing) > 0 {
					t.Errorf("%s: bundle %q is missing %v, %v", name, env, missing, err)
				}
				if u := p.Users[pr.IAMUser]; u == nil || !u.Keys[pr.KeyID].Active {
					t.Errorf("%s: %s's key %s is not live", name, pr.IAMUser, pr.KeyID)
				}
			}
		}
	}
}

// TestUndeclareFindsADeliveryNoRecordNames: EnableEnvironment writes the
// bundle before the record, so a failure between them leaves a delivered
// key the record does not know. And a pending rotation's two keys both go.
func TestUndeclareFindsADeliveryNoRecordNames(t *testing.T) {
	ctx, s, p, pub, now := undeclareWorld(t)
	if _, err := Rotate(ctx, s, p, mailTestSealer(pub, "bag", "harbourmail"), testDeployment(), "bag", "harbourmail", now); err != nil {
		t.Fatal(err)
	}
	rec, etag, _ := Get(ctx, s, "bag", "harbourmail")
	rec.Environments = nil
	if _, err := Put(ctx, s, "bag", "harbourmail", rec, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := Undeclare(ctx, s, p, "bag", "harbourmail", []string{"team"}); err != nil {
		t.Fatal(err)
	}
	assertUndeclared(t, ctx, s, p)
}

// TestUndeclareLeavesAnotherAppsUserAlone: an app renamed away keeps its
// user under the old name, and the app now holding that name computes to
// the same one. It is the other app's to delete.
func TestUndeclareLeavesAnotherAppsUserAlone(t *testing.T) {
	ctx, s, p, _, now := enableFixture(t)
	user := UserName("bag", "harbourmail")
	if _, err := p.EnsureUser(ctx, user, UserPath, []string{"arn:aws:ses:eu-west-1:1:identity/x.com"}, nil, []string{"x.com"}); err != nil {
		t.Fatal(err)
	}
	if err := PutCallerIndex(ctx, s, user, "bag", "renamed", SenderAppID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := Undeclare(ctx, s, p, "bag", "harbourmail", nil); err != nil {
		t.Fatal(err)
	}
	if p.Users[user] == nil {
		t.Error("undeclare deleted the renamed app's user")
	}
	if idx, _ := GetCallerIndex(ctx, s, user); idx == nil || idx.App != "renamed" {
		t.Errorf("caller index = %+v, want the renamed app's kept", idx)
	}
}

// TestUndeclareDoesNotShakeOffAPause: whatever form the pause was recorded
// in, the next credential is minted paused.
func TestUndeclareDoesNotShakeOffAPause(t *testing.T) {
	for _, kind := range []string{"", PauseKindRate, PauseKindCap} {
		for _, legacy := range []bool{false, true} {
			t.Run(fmt.Sprintf("kind %q legacy %v", kind, legacy), func(t *testing.T) {
				ctx, s, p, pub, now := undeclareWorld(t)
				if _, err := SetPaused(ctx, s, p, "bag", "harbourmail", true, kind, now); err != nil {
					t.Fatal(err)
				}
				if legacy { // a record from before the Pause field
					sn, etag, _ := GetSender(ctx, s, "bag", "harbourmail", SenderAppID)
					sn.Pause = nil
					if _, err := PutSender(ctx, s, "bag", "harbourmail", sn, etag); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := Undeclare(ctx, s, p, "bag", "harbourmail", []string{"team"}); err != nil {
					t.Fatal(err)
				}
				if _, err := Declare(ctx, s, "bag", "harbourmail", "NEW_SMTP", subFrom, "o@example.test", now); err != nil {
					t.Fatal(err)
				}
				seal := mailTestSealer(pub, "bag", "harbourmail")
				if _, err := Enable(ctx, s, p, seal, testDeployment(), "bag", "harbourmail", now); err != nil {
					t.Fatal(err)
				}
				rec, err := EnableEnvironment(ctx, s, p, seal, testDeployment(), "bag", "harbourmail", "team", now)
				if err != nil {
					t.Fatal(err)
				}
				for _, pr := range []*Provisioned{rec.Provisioned, rec.Environments["team"]} {
					if pr.Active || p.Users[pr.IAMUser].Keys[pr.KeyID].Active {
						t.Errorf("%s came back unpaused", pr.IAMUser)
					}
				}
				if pz := rec.EffectivePause(); pz == nil || pz.Kind != kind {
					t.Errorf("pause = %+v, want kind %q", pz, kind)
				}
			})
		}
	}
}

func TestUndeclareRefusesBeforeWriting(t *testing.T) {
	standalone := func(e error) bool {
		var se *StandaloneExistError
		return errors.As(e, &se) && slices.Equal(se.Names, []string{"laptop"})
	}
	is := func(want error) func(error) bool { return func(e error) bool { return errors.Is(e, want) } }
	for name, tc := range map[string]struct {
		setup func(ctx context.Context, s release.Store, p *MemProvisioner, now time.Time) error
		want  func(error) bool
	}{
		"submission on": {func(ctx context.Context, s release.Store, p *MemProvisioner, now time.Time) error {
			_, err := SwitchOn(ctx, s, p, "bag", "harbourmail", []string{"team"}, "o", now)
			return err
		}, is(ErrSubmissionOn)},
		"a standalone credential": {func(ctx context.Context, s release.Store, p *MemProvisioner, now time.Time) error {
			_, err := CreateStandalone(ctx, s, p, testDeployment(), "bag", "harbourmail", "laptop", "o", now)
			return err
		}, standalone},
		"an instance sender": {func(ctx context.Context, s release.Store, p *MemProvisioner, now time.Time) error {
			_, err := PutSender(ctx, s, "bag", "harbourmail", &Sender{ID: "one.example.com", Scope: ScopeInstance, Host: "one.example.com"}, "")
			return err
		}, is(ErrInstanceSendersExist)},
		"per-instance mode": {func(ctx context.Context, s release.Store, p *MemProvisioner, now time.Time) error {
			sn, etag, err := GetSender(ctx, s, "bag", "harbourmail", SenderAppID)
			if err != nil {
				return err
			}
			sn.PerInstance = true
			_, err = PutSender(ctx, s, "bag", "harbourmail", sn, etag)
			return err
		}, is(ErrPerInstance)},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, s, p, _, now := undeclareWorld(t)
			if err := tc.setup(ctx, s, p, now); err != nil {
				t.Fatal(err)
			}
			c := &steps{}
			if _, err := Undeclare(ctx, stepStore{s, c}, stepProvisioner{p, c}, "bag", "harbourmail", []string{"team"}); !tc.want(err) {
				t.Errorf("Undeclare = %v", err)
			}
			if c.n != 0 {
				t.Errorf("the refusal came after %d effects", c.n)
			}
		})
	}
}

// TestDeclareRefusesAPrefixSubmissionCannotUse is the dead end of #1895,
// refused while choosing another prefix still costs nothing. An app already
// delivered under one keeps it, and can still change its From.
func TestDeclareRefusesAPrefixSubmissionCannotUse(t *testing.T) {
	ctx, s, p, _, now := enableFixture(t)
	for _, bad := range []string{"SHOP", "SHOP_MAIL", "SMTP"} {
		if _, err := Declare(ctx, s, "bag", "shop", bad, "a@x.com", "o", now); !errors.Is(err, ErrPrefixNotSMTP) {
			t.Errorf("Declare with prefix %s = %v, want ErrPrefixNotSMTP", bad, err)
		}
	}
	if rec, _, _ := Get(ctx, s, "bag", "shop"); rec != nil {
		t.Errorf("a refused declare wrote %+v", rec)
	}
	user := UserName("bag", "old")
	if _, err := Put(ctx, s, "bag", "old", &Record{
		Declared:    &Declared{EnvPrefix: "OLD", From: "a@x.com", At: now},
		Provisioned: &Provisioned{IAMUser: user, KeyID: "K1", Active: true, At: now},
	}, ""); err != nil {
		t.Fatal(err)
	}
	if rec, err := Declare(ctx, s, "bag", "old", "OLD", "b@x.com", "o", now); err != nil || rec.Declared.From != "b@x.com" {
		t.Errorf("re-declare under a delivered prefix = %+v, %v", rec, err)
	}
	if _, err := Declare(ctx, s, "bag", "old", "OLD_SMTP", "b@x.com", "o", now); err == nil {
		t.Error("the prefix moved under a delivered credential")
	}
	if _, err := Undeclare(ctx, s, p, "bag", "old", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Declare(ctx, s, "bag", "old", "OLD_SMTP", "b@x.com", "o", now); err != nil {
		t.Errorf("declare OLD_SMTP after undeclare: %v", err)
	}
}

// TestUndeclareRefusesAUserItCouldNotFindAgain: a recorded user under a name
// the app no longer has. If freeing that name failed once the record stopped
// naming it, the next app called that could never enable email. And a
// recorded user the index gives to another app is that app's.
func TestUndeclareRefusesAUserItCouldNotFindAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(ctx context.Context, s release.Store, rec *Record, now time.Time) error
		want   error
	}{
		"the app's, under an old name": {func(_ context.Context, _ release.Store, rec *Record, _ time.Time) error {
			rec.Provisioned.IAMUser = UserName("bag", "old-name")
			return nil
		}, ErrUserUnderOldName},
		"an environment's, under an old name": {func(_ context.Context, _ release.Store, rec *Record, _ time.Time) error {
			rec.Environments["team"].IAMUser = EnvironmentUserName("bag", "old-name", "team")
			return nil
		}, ErrUserUnderOldName},
		"another app's": {func(ctx context.Context, s release.Store, rec *Record, now time.Time) error {
			user := rec.Provisioned.IAMUser
			if err := DeleteCallerIndex(ctx, s, user, "bag", "harbourmail", SenderAppID); err != nil {
				return err
			}
			return PutCallerIndex(ctx, s, user, "bag", "moved", SenderAppID, now)
		}, ErrCallerClaimed},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, s, p, _, now := undeclareWorld(t)
			rec, etag, _ := Get(ctx, s, "bag", "harbourmail")
			if err := tc.change(ctx, s, rec, now); err != nil {
				t.Fatal(err)
			}
			if _, err := Put(ctx, s, "bag", "harbourmail", rec, etag); err != nil {
				t.Fatal(err)
			}
			c := &steps{}
			if _, err := Undeclare(ctx, stepStore{s, c}, stepProvisioner{p, c}, "bag", "harbourmail", []string{"team"}); !errors.Is(err, tc.want) {
				t.Errorf("Undeclare = %v, want %v", err, tc.want)
			}
			if c.n != 0 {
				t.Errorf("the refusal came after %d effects", c.n)
			}
		})
	}
}

// TestAnUnrecordedEnvironmentUserGoesWithItsEnvironment: EnableEnvironment
// delivers before it records. A release after a failure between the two
// revokes the user all the same, and undeclare finds one an older release
// left behind.
func TestAnUnrecordedEnvironmentUserGoesWithItsEnvironment(t *testing.T) {
	user := EnvironmentUserName("bag", "harbourmail", "team")
	unrecord := func(t *testing.T, ctx context.Context, s release.Store) {
		t.Helper()
		rec, etag, _ := Get(ctx, s, "bag", "harbourmail")
		rec.Environments = nil
		if _, err := Put(ctx, s, "bag", "harbourmail", rec, etag); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("release", func(t *testing.T) {
		ctx, s, p, _, _ := undeclareWorld(t)
		unrecord(t, ctx, s)
		if _, err := ReapEnvironment(ctx, s, p, "bag", "harbourmail", "team"); err != nil {
			t.Fatal(err)
		}
		if p.Users[user] != nil {
			t.Error("the environment's user survives its release")
		}
		if idx, _ := GetCallerIndex(ctx, s, user); idx != nil {
			t.Errorf("caller index = %+v", idx)
		}
		if p.Users[UserName("bag", "harbourmail")] == nil {
			t.Error("the release took the app's own user")
		}
	})
	t.Run("undeclare after an older release", func(t *testing.T) {
		ctx, s, p, _, _ := undeclareWorld(t)
		unrecord(t, ctx, s)
		// What release did before: the variables out, the owner cleared.
		if _, err := appconfig.ApplyEnvironment(ctx, s, "bag", "harbourmail", "team", nil, subFive); err != nil {
			t.Fatal(err)
		}
		if err := appconfig.SetEnvironmentOwner(ctx, s, "bag", "harbourmail", "team", "", nil); err != nil {
			t.Fatal(err)
		}
		if _, err := Undeclare(ctx, s, p, "bag", "harbourmail", nil); err != nil {
			t.Fatal(err)
		}
		assertUndeclared(t, ctx, s, p)
	})
}

// TestAStandaloneMadeBeforeEnableCanBePaused: undeclare keeps the verified
// domain, so declare and credentials create hand out a working key with
// nothing provisioned. The brake has to reach it.
func TestAStandaloneMadeBeforeEnableCanBePaused(t *testing.T) {
	ctx, s, p, _, now := undeclareWorld(t)
	if _, err := Undeclare(ctx, s, p, "bag", "harbourmail", []string{"team"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Declare(ctx, s, "bag", "harbourmail", "NEW_SMTP", subFrom, "o", now); err != nil {
		t.Fatal(err)
	}
	creds, err := CreateStandalone(ctx, s, p, testDeployment(), "bag", "harbourmail", "laptop", "o", now)
	if err != nil {
		t.Fatal(err)
	}
	sn, _, _ := GetSender(ctx, s, "bag", "harbourmail", SenderAppID)
	if !CanSend(sn) {
		t.Fatal("CanSend is false for a sender with a live standalone, so every limiter skips it")
	}
	live := func() bool { return p.Users[sn.Standalone[0].IAMUser].Keys[creds.Username].Active }
	for _, paused := range []bool{true, false} {
		if _, err := SetPaused(ctx, s, p, "bag", "harbourmail", paused, "", now); err != nil {
			t.Fatalf("paused=%v: %v", paused, err)
		}
		if live() == paused {
			t.Errorf("paused=%v left the key active=%v", paused, live())
		}
	}
}

// TestAFirstEnableThatDeliveredLocksThePrefix: Enable writes the bundle,
// then fails to write the record. Another prefix would leave those
// variables with no walk that knows them, so it is refused until undeclare
// has taken them out; enabling again repairs.
func TestAFirstEnableThatDeliveredLocksThePrefix(t *testing.T) {
	ctx, s, p, pub, now := enableFixture(t)
	seal := mailTestSealer(pub, "bag", "harbourmail")
	if _, err := Enable(ctx, failSenderPut{s}, p, seal, testDeployment(), "bag", "harbourmail", now); !errors.Is(err, errStep) {
		t.Fatalf("Enable = %v, want the injected failure", err)
	}
	if rec, _, _ := Get(ctx, s, "bag", "harbourmail"); rec.Provisioned != nil || bundle(t, ctx, s, "").Vars["HARBOURMAIL_SMTP_USER"].Value == "" {
		t.Fatal("the fixture did not deliver without recording")
	}
	if _, err := Declare(ctx, s, "bag", "harbourmail", "NEW_SMTP", subFrom, "o", now); err == nil {
		t.Fatal("the prefix moved with variables standing under the old one")
	}
	// The owner's own config edit does not unlock it: the password stays.
	if _, err := appconfig.Apply(ctx, s, "bag", "harbourmail", nil, []string{"HARBOURMAIL_SMTP_USER"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Declare(ctx, s, "bag", "harbourmail", "NEW_SMTP", subFrom, "o", now); err == nil {
		t.Fatal("unsetting one variable unlocked the prefix")
	}
	if _, err := Declare(ctx, s, "bag", "harbourmail", "HARBOURMAIL_SMTP", subFrom, "o", now); err != nil {
		t.Errorf("the same prefix: %v", err)
	}
	vars, err := Undeclare(ctx, s, p, "bag", "harbourmail", nil)
	if err != nil || len(vars) != 4 || slices.Contains(vars, "HARBOURMAIL_SMTP_USER") {
		t.Fatalf("Undeclare = %v, %v; want the four still there", vars, err)
	}
	if got := bundle(t, ctx, s, "").Vars; len(got) != 0 || len(p.Users) != 0 {
		t.Errorf("left %v and users %v", got, p.Users)
	}
	if _, err := Declare(ctx, s, "bag", "harbourmail", "NEW_SMTP", subFrom, "o", now); err != nil {
		t.Errorf("declare after undeclare: %v", err)
	}
}

type failSenderPut struct{ release.Store }

func (s failSenderPut) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	if key == Key("bag", "harbourmail") {
		return "", errStep
	}
	return s.Store.Put(ctx, key, body, etag)
}

// TestEnableRefusesAnOldUndeliveredPrefix: declared before Declare refused
// it, never delivered. Enabling would lock the app under it.
func TestEnableRefusesAnOldUndeliveredPrefix(t *testing.T) {
	ctx, s, p, pub, now := enableFixture(t)
	rec, etag, _ := Get(ctx, s, "bag", "harbourmail")
	rec.Declared.EnvPrefix = "OLD"
	if _, err := Put(ctx, s, "bag", "harbourmail", rec, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := Enable(ctx, s, p, mailTestSealer(pub, "bag", "harbourmail"), testDeployment(), "bag", "harbourmail", now); !errors.Is(err, ErrPrefixNotSMTP) {
		t.Fatalf("Enable = %v, want ErrPrefixNotSMTP", err)
	}
	if len(p.Users) != 0 || len(bundle(t, ctx, s, "").Vars) != 0 {
		t.Error("the refused enable made something")
	}
	// Nor do a claimed name and a variable the owner set by hand pass for a
	// delivery: only the record does.
	if err := PutCallerIndex(ctx, s, UserName("bag", "harbourmail"), "bag", "harbourmail", SenderAppID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := appconfig.Apply(ctx, s, "bag", "harbourmail", map[string]appconfig.Var{"OLD_USER": {Kind: "env", Value: "mine"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Enable(ctx, s, p, mailTestSealer(pub, "bag", "harbourmail"), testDeployment(), "bag", "harbourmail", now); !errors.Is(err, ErrPrefixNotSMTP) {
		t.Errorf("Enable over a hand-set variable = %v, want ErrPrefixNotSMTP", err)
	}
	if _, err := Undeclare(ctx, s, p, "bag", "harbourmail", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Declare(ctx, s, "bag", "harbourmail", "OLD_SMTP", subFrom, "o", now); err != nil {
		t.Errorf("declare after undeclare: %v", err)
	}
}

// TestUndeclareReportsWhatItRemoved: never a name that was not there.
func TestUndeclareReportsWhatItRemoved(t *testing.T) {
	ctx, s, p, _, _ := enableFixture(t)
	if vars, err := Undeclare(ctx, s, p, "bag", "harbourmail", nil); err != nil || len(vars) != 0 {
		t.Errorf("an undelivered app = %v, %v; want nothing removed", vars, err)
	}

	// A config edit that lands between the walk's read and its write took
	// its variable out itself.
	ctx, s, p, _, _ = undeclareWorld(t)
	edit := &editAfterRead{Store: s, key: appconfig.Key("bag", "harbourmail"), edit: func() {
		if _, err := appconfig.Apply(ctx, s, "bag", "harbourmail", nil, []string{"HARBOURMAIL_SMTP_PORT"}); err != nil {
			t.Error(err)
		}
	}}
	// No environment: its bundle holds the same names, and removes them.
	rec, etag, _ := Get(ctx, s, "bag", "harbourmail")
	rec.Environments = nil
	if _, err := Put(ctx, s, "bag", "harbourmail", rec, etag); err != nil {
		t.Fatal(err)
	}
	vars, err := Undeclare(ctx, edit, p, "bag", "harbourmail", nil)
	if err != nil || len(vars) != 4 || slices.Contains(vars, "HARBOURMAIL_SMTP_PORT") {
		t.Errorf("Undeclare = %v, %v; want the four it removed itself", vars, err)
	}
}

// editAfterRead runs edit once, after the first read of key.
type editAfterRead struct {
	release.Store
	key  string
	edit func()
}

func (s *editAfterRead) Get(ctx context.Context, key string) ([]byte, string, error) {
	body, etag, err := s.Store.Get(ctx, key)
	if key == s.key && s.edit != nil {
		edit := s.edit
		s.edit = nil
		edit()
	}
	return body, etag, err
}
