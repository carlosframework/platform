package mail

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/release"
)

// A pause or resume whose write loses to another writer of the record has
// already changed the keys. Whatever the other writer left, the keys and
// the record must agree afterwards.
func TestPauseThatLosesItsWriteLeavesKeysMatchingTheRecord(t *testing.T) {
	ctx := context.Background()
	yesterday := capNow.Add(-24 * time.Hour)
	capPaused := func(sn *Sender) bool {
		pz := EffectivePause(sn)
		return pz != nil && pz.Kind == PauseKindCap
	}
	grant := func(sn *Sender) { sn.Grant = &GrantBlock{DailyCap: 5, Source: "operator"} }
	for _, c := range []struct {
		name       string
		startPause *mailwire.Pause
		paused     bool
		eligible   func(*Sender) bool
		meanwhile  func(*Sender)
		wantErr    error
		wantActive bool
	}{
		{"resume, a grant meanwhile", &mailwire.Pause{Kind: PauseKindCap, At: yesterday}, false, capPaused, grant, nil, true},
		{"resume, a manual pause meanwhile", &mailwire.Pause{Kind: PauseKindCap, At: yesterday}, false, capPaused,
			func(sn *Sender) { sn.Pause = &mailwire.Pause{At: capNow} }, ErrNotEligible, false},
		{"resume, the per-instance switch meanwhile", &mailwire.Pause{Kind: PauseKindCap, At: yesterday}, false, nil,
			func(sn *Sender) {
				sn.PerInstance = true
				sn.Pause = &mailwire.Pause{Kind: PauseKindPerInstance, At: capNow}
			}, ErrPerInstance, false},
		{"pause, a grant meanwhile", nil, true, nil, grant, nil, false},
		{"pause, no longer wanted meanwhile", nil, true, func(sn *Sender) bool { return sn.Grant.DailyCap == 50 }, grant, ErrNotEligible, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := release.NewDirStore(t.TempDir())
			p := NewMemProvisioner("1")
			start := c.startPause == nil
			sn := &Sender{Schema: Schema, ID: SenderAppID, Scope: ScopeApp, Source: SourceDomain,
				Grant:       &GrantBlock{DailyCap: 50, Source: GrantSourcePlan},
				Declared:    &Declared{EnvPrefix: "SHOP_SMTP", From: "noreply@example.com"},
				Provisioned: &Provisioned{IAMUser: "u", KeyID: "K1", PrevKeyID: "K0", Active: start, At: yesterday},
				Standalone:  []*Standalone{{Name: "laptop", IAMUser: "u-laptop", KeyID: "K2"}},
				Pause:       c.startPause}
			if c.startPause != nil {
				sn.Provisioned.PauseKind = c.startPause.Kind
			}
			keys := map[string]string{"K0": "u", "K1": "u", "K2": "u-laptop"}
			p.Users["u"] = &MemUser{Keys: map[string]MemKey{"K0": {Active: start}, "K1": {Active: start}}}
			p.Users["u-laptop"] = &MemUser{Keys: map[string]MemKey{"K2": {Active: start}}}
			if _, err := PutSender(ctx, s, "bag", "shop", sn, ""); err != nil {
				t.Fatal(err)
			}
			hooked := &conflictOnce{Store: s, edit: func() {
				cur, etag, err := GetSender(ctx, s, "bag", "shop", SenderAppID)
				if err != nil {
					t.Fatal(err)
				}
				c.meanwhile(cur)
				if _, err := PutSender(ctx, s, "bag", "shop", cur, etag); err != nil {
					t.Fatal(err)
				}
			}}
			if _, err := SetSenderPausedIf(ctx, hooked, p, "bag", "shop", SenderAppID, c.paused, "", capNow, c.eligible); !errors.Is(err, c.wantErr) {
				t.Fatalf("err = %v, want %v", err, c.wantErr)
			}
			if hooked.edit != nil {
				t.Fatal("the other writer never ran")
			}
			got, _, err := GetSender(ctx, s, "bag", "shop", SenderAppID)
			if err != nil {
				t.Fatal(err)
			}
			if active := EffectivePause(got) == nil; active != c.wantActive {
				t.Errorf("record active = %v, want %v", active, c.wantActive)
			}
			for id, user := range keys {
				if active := p.Users[user].Keys[id].Active; active != c.wantActive {
					t.Errorf("key %s active = %v, want %v", id, active, c.wantActive)
				}
			}
		})
	}
}

// contested makes every conditional write lose to one that changes nothing.
type contested struct{ release.Store }

func (c contested) Put(ctx context.Context, key string, b []byte, etag string) (string, error) {
	if etag != "" {
		return "", release.ErrCASConflict
	}
	return c.Store.Put(ctx, key, b, etag)
}

// failOff fails a key's switch to off, after letting it be switched on.
type failOff struct{ *MemProvisioner }

var errIAM = errors.New("iam is down")

func (f failOff) SetKeyActive(ctx context.Context, user, id string, active bool) error {
	if !active {
		return errIAM
	}
	return f.MemProvisioner.SetKeyActive(ctx, user, id, active)
}

func pausedShop(t *testing.T) (release.Store, *MemProvisioner) {
	t.Helper()
	s, p := release.NewDirStore(t.TempDir()), NewMemProvisioner("1")
	at := capNow.Add(-24 * time.Hour)
	p.Users["u"] = &MemUser{Keys: map[string]MemKey{"K1": {}}}
	sn := &Sender{Schema: Schema, ID: SenderAppID, Scope: ScopeApp, Source: SourceDomain,
		Grant:       &GrantBlock{DailyCap: 50, Source: GrantSourcePlan},
		Declared:    &Declared{EnvPrefix: "SHOP_SMTP", From: "noreply@example.com"},
		Provisioned: &Provisioned{IAMUser: "u", KeyID: "K1", PauseKind: PauseKindCap, At: at},
		// A null entry in a stored record names no user and stops nothing.
		Environments: map[string]*Provisioned{"gone": nil},
		Pause:        &mailwire.Pause{Kind: PauseKindCap, At: at}}
	if _, err := PutSender(context.Background(), s, "bag", "shop", sn, ""); err != nil {
		t.Fatal(err)
	}
	return s, p
}

// A resume that never wins its write gives up with the key off again.
func TestResumeThatKeepsLosingLeavesTheKeyOff(t *testing.T) {
	ctx := context.Background()
	s, p := pausedShop(t)
	if _, err := SetSenderPaused(ctx, contested{s}, p, "bag", "shop", SenderAppID, false, "", capNow); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("err = %v, want a conflict", err)
	}
	if p.Users["u"].Keys["K1"].Active {
		t.Fatal("the record says paused and the key is on")
	}
	if _, err := SetSenderPaused(ctx, s, p, "bag", "shop", SenderAppID, false, "", capNow); err != nil || !p.Users["u"].Keys["K1"].Active {
		t.Fatalf("an uncontested resume: %v, key on %v", err, p.Users["u"].Keys["K1"].Active)
	}
}

// failPut fails every conditional write from the nth on, as an expired
// deadline does; those before it lose to another writer.
type failPut struct {
	release.Store
	lose int
}

var errPut = errors.New("the store is down")

func (f *failPut) Put(ctx context.Context, key string, b []byte, etag string) (string, error) {
	if etag == "" {
		return f.Store.Put(ctx, key, b, etag)
	}
	if f.lose > 0 {
		f.lose--
		return "", release.ErrCASConflict
	}
	return "", errPut
}

// Any failed write, the first or one after a lost one, leaves the keys as
// the record has them, for a pause and a resume alike.
func TestPauseThatCannotBeWrittenLeavesKeysMatchingTheRecord(t *testing.T) {
	ctx := context.Background()
	for _, lose := range []int{0, 1} {
		s, p := pausedShop(t)
		if _, err := SetSenderPaused(ctx, &failPut{s, lose}, p, "bag", "shop", SenderAppID, false, "", capNow); !errors.Is(err, errPut) {
			t.Fatalf("resume, %d lost: err = %v", lose, err)
		}
		if p.Users["u"].Keys["K1"].Active {
			t.Errorf("resume, %d lost: the record says paused and the key is on", lose)
		}
		if _, err := SetSenderPaused(ctx, s, p, "bag", "shop", SenderAppID, false, "", capNow); err != nil {
			t.Fatal(err)
		}
		if _, err := SetSenderPaused(ctx, &failPut{s, lose}, p, "bag", "shop", SenderAppID, true, "", capNow); !errors.Is(err, errPut) {
			t.Fatalf("pause, %d lost: err = %v", lose, err)
		}
		if !p.Users["u"].Keys["K1"].Active {
			t.Errorf("pause, %d lost: the record says active and the key is off", lose)
		}
	}
}

// Keys that could not be put back are an error of their own, never the
// quiet "no longer eligible" the automatic callers ignore.
func TestKeysThatCannotBePutBackAreReported(t *testing.T) {
	s, p := pausedShop(t)
	asked := 0
	_, err := SetSenderPausedIf(context.Background(), contested{s}, failOff{p}, "bag", "shop", SenderAppID, false, "", capNow,
		func(*Sender) bool { asked++; return asked == 1 })
	if !errors.Is(err, errIAM) || errors.Is(err, ErrNotEligible) {
		t.Fatalf("err = %v, want the failed repair and not a refusal", err)
	}
}

// An operator's cap waits for a resume in progress instead of making it
// lose its write.
func TestGrantTakesTheAppLock(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	capSender(t, s, &GrantBlock{DailyCap: 50, Source: GrantSourcePlan})
	reached := make(chan string, 1)
	defer SetLockAttemptHook(func(key string) { reached <- key })()
	if _, err := ApplyGrant(ctx, s, "bag", "shop", []string{"x.com"}, 5, "operator", "op", capNow); err != nil {
		t.Fatal(err)
	}
	select {
	case key := <-reached:
		if key != "bag/shop" {
			t.Fatalf("locked %q, want bag/shop", key)
		}
	default:
		t.Fatal("ApplyGrant took no app lock")
	}
}
