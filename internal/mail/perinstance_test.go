package mail

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/release"
)

// reaped marks the fixture's app sender as past submission's reap.
func reaped(t *testing.T, s release.Store) {
	t.Helper()
	now := time.Now()
	if _, err := mutateAppSender(context.Background(), s, tAcct, tApp, func(sn *Sender) (bool, error) {
		sn.Submission.AppUserReapedAt = &now
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSetPerInstance(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	addrFixture(t, s)
	cs := &countingStore{Store: s}
	if _, err := SetPerInstance(ctx, cs, tAcct, tApp, true, "op", time.Now()); !errors.Is(err, ErrAppUserNotReaped) || cs.count() != 0 {
		t.Fatalf("before the reap: %v, %d writes", err, cs.count())
	}
	reaped(t, s)
	cs = &countingStore{Store: s}
	sn, err := SetPerInstance(ctx, cs, tAcct, tApp, true, "op", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if cs.count() != 1 || !sn.PerInstance || sn.Pause == nil || sn.Pause.Kind != PauseKindPerInstance {
		t.Fatalf("on: %d writes, %+v", cs.count(), sn)
	}
	// Off is refused while an instance sender exists, and on an unreadable one.
	if _, err := SetPerInstance(ctx, s, tAcct, tApp, false, "op", time.Now()); !errors.Is(err, ErrInstanceSendersExist) {
		t.Fatalf("off with instance senders: %v", err)
	}
	bad := failGetStore{Store: s, key: SenderKey(tAcct, tApp, "a.shop.example")}
	if _, err := SetPerInstance(ctx, bad, tAcct, tApp, false, "op", time.Now()); !errors.Is(err, ErrSenderInventory) {
		t.Fatalf("off with an unreadable sender: %v", err)
	}
	for _, id := range []string{"a.shop.example", "b.shop.example"} {
		if err := claimUnserializedRemoveInstanceSender(ctx, s, tAcct, tApp, id, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	sn, err = SetPerInstance(ctx, s, tAcct, tApp, false, "op", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if sn.PerInstance || sn.Pause != nil || sn.InstancesPause != nil {
		t.Fatalf("off: %+v", sn)
	}
}

// An app-wide hold in force when the mode goes on keeps holding every
// instance (it moves to InstancesPause), and comes back when it goes off.
func TestSetPerInstanceCarriesAnAppPause(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	addrFixture(t, s)
	reaped(t, s)
	at := time.Now()
	if _, err := mutateAppSender(ctx, s, tAcct, tApp, func(sn *Sender) (bool, error) {
		sn.Pause = &mailwire.Pause{Kind: "", At: at}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	sn, err := SetPerInstance(ctx, s, tAcct, tApp, true, "op", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if sn.InstancesPause == nil || sn.InstancesPause.Kind != "" {
		t.Fatalf("the manual pause did not carry over: %+v", sn.InstancesPause)
	}
}

func TestSwitchOffRefusedWithInstanceSenders(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	addrFixture(t, s)
	if _, err := mutateAppSender(ctx, s, tAcct, tApp, func(sn *Sender) (bool, error) {
		sn.Declared = &Declared{EnvPrefix: DefaultEnvPrefix, From: "noreply@x.example"}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	seal := mailTestSealer(key.PublicKey(), tAcct, tApp)
	cs := &countingStore{Store: s}
	if _, err := SwitchOff(ctx, cs, NewMemProvisioner("111111111111"), seal, testDeployment(), tAcct, tApp, nil, "op", time.Now()); !errors.Is(err, ErrInstanceSendersExist) || cs.count() != 0 {
		t.Fatalf("switch off: %v, %d writes", err, cs.count())
	}
	bad := failGetStore{Store: s, key: SenderKey(tAcct, tApp, "a.shop.example")}
	if _, err := SwitchOff(ctx, bad, NewMemProvisioner("111111111111"), seal, testDeployment(), tAcct, tApp, nil, "op", time.Now()); !errors.Is(err, ErrSenderInventory) {
		t.Fatalf("switch off, unreadable sender: %v", err)
	}
}

func TestResumeAppSenderRefusedPerInstance(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	addrFixture(t, s)
	reaped(t, s)
	if _, err := SetPerInstance(ctx, s, tAcct, tApp, true, "op", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := SetSenderPaused(ctx, s, NewMemProvisioner("111111111111"), tAcct, tApp, SenderAppID, false, "", time.Now()); !errors.Is(err, ErrPerInstance) {
		t.Fatalf("resume of a per-instance app sender: %v, want ErrPerInstance", err)
	}
}

// The hold's condition is asked inside the CAS: a resume that judged an
// older hold stale does not clear a newer one written meanwhile (Task 4
// review P1-1).
func TestSetInstancesPauseIfPreservesNewerHold(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	addrFixture(t, s)
	reaped(t, s)
	if _, err := SetPerInstance(ctx, s, tAcct, tApp, true, "op", time.Now()); err != nil {
		t.Fatal(err)
	}
	old := &mailwire.Pause{Kind: PauseKindPlan, At: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}
	if _, err := SetInstancesPause(ctx, s, tAcct, tApp, old); err != nil {
		t.Fatal(err)
	}
	seen := *old
	// Meanwhile, today's hold replaces it.
	newer := &mailwire.Pause{Kind: PauseKindPlan, At: time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)}
	if _, err := SetInstancesPause(ctx, s, tAcct, tApp, newer); err != nil {
		t.Fatal(err)
	}
	sn, err := SetInstancesPauseIf(ctx, s, tAcct, tApp, nil, func(cur *mailwire.Pause) bool {
		return cur != nil && cur.Kind == seen.Kind && cur.At.Equal(seen.At)
	})
	if err != nil {
		t.Fatal(err)
	}
	if sn.InstancesPause == nil || !sn.InstancesPause.At.Equal(newer.At) {
		t.Fatalf("the newer hold was cleared: %+v", sn.InstancesPause)
	}
}

// A cap pause is the app sender's own daily cap; it is not carried onto
// every instance when the mode goes on (Task 4 review P1-3). A rate hold is.
func TestSetPerInstanceCarriesRateNotCap(t *testing.T) {
	ctx := context.Background()
	for kind, carried := range map[string]bool{PauseKindCap: false, PauseKindRate: true, PauseKindPlan: true} {
		s := release.NewDirStore(t.TempDir())
		addrFixture(t, s)
		reaped(t, s)
		if _, err := mutateAppSender(ctx, s, tAcct, tApp, func(sn *Sender) (bool, error) {
			sn.Pause = &mailwire.Pause{Kind: kind, At: time.Now()}
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}
		sn, err := SetPerInstance(ctx, s, tAcct, tApp, true, "op", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if got := sn.InstancesPause != nil && sn.InstancesPause.Kind == kind; got != carried {
			t.Errorf("%s: carried = %v, want %v (%+v)", kind, got, carried, sn.InstancesPause)
		}
	}
}

// The pin for the mailer's TestPreInstanceAdmitFailsClosed: the app sender
// SetPerInstance writes, read as the mailer reads it, carries a pause that
// a mailer predating instance senders refuses on (decision 2).
func TestSetPerInstanceRecordFailsClosedForOldMailers(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	addrFixture(t, s)
	reaped(t, s)
	if _, err := SetPerInstance(ctx, s, tAcct, tApp, true, "op", time.Now()); err != nil {
		t.Fatal(err)
	}
	raw, _, err := s.Get(ctx, SenderKey(tAcct, tApp, SenderAppID))
	if err != nil {
		t.Fatal(err)
	}
	var v mailwire.SenderView
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if !v.PerInstance || v.EffectivePause() == nil || v.EffectivePause().Kind != mailwire.PauseKindPerInstance {
		t.Fatalf("view %+v: an old mailer would not refuse", v)
	}
}

// Paul's ruling on #1581: an app-wide pause and the per-instance switch
// serialize on the app lock, so in either order the pause lands where the
// mode it meets says, and the app ends held. Both orders, signal-controlled.
func TestAppPauseAndModeSwitchSerialize(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) release.Store {
		t.Helper()
		s := release.NewDirStore(t.TempDir())
		addrFixture(t, s)
		for _, id := range []string{"a.shop.example", "b.shop.example"} {
			if err := claimUnserializedRemoveInstanceSender(ctx, s, tAcct, tApp, id, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		reaped(t, s)
		return s
	}
	held := func(t *testing.T, s release.Store, wantPerInstance bool) {
		t.Helper()
		sn, _, err := GetSender(ctx, s, tAcct, tApp, SenderAppID)
		if err != nil {
			t.Fatal(err)
		}
		if sn.PerInstance != wantPerInstance {
			t.Fatalf("per-instance = %v, want %v", sn.PerInstance, wantPerInstance)
		}
		if wantPerInstance && (sn.InstancesPause == nil || sn.InstancesPause.Kind != "") {
			t.Fatalf("per-instance app not held: %+v", sn.InstancesPause)
		}
		if !wantPerInstance {
			if pz := EffectivePause(sn); pz == nil || pz.Kind == PauseKindPerInstance {
				t.Fatalf("app not paused: %+v", pz)
			}
		}
	}
	// race parks first on its first write to the app sender (inside the
	// lock), runs second until it reaches the lock, then releases first.
	race := func(t *testing.T, s release.Store, first, second func(release.Store) error) {
		t.Helper()
		p := newPausing(s, "Put", "/email/senders/app.json", false)
		done := make(chan error, 1)
		go func() { done <- first(p) }()
		select {
		case <-p.arrived:
		case err := <-done:
			t.Fatalf("first finished without writing: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("first never wrote")
		}
		reached := armLockAttempt(t)
		out := make(chan error, 1)
		go func() { out <- second(s) }()
		<-reached
		select {
		case err := <-out:
			t.Fatalf("second finished while first held the lock: %v", err)
		default:
		}
		close(p.release)
		if err := <-done; err != nil {
			t.Fatalf("first: %v", err)
		}
		if err := <-out; err != nil {
			t.Fatalf("second: %v", err)
		}
		lockAttemptHook = nil
	}
	pause := func(s release.Store) error {
		_, err := SetAppPause(ctx, s, NewMemProvisioner("111111111111"), tAcct, tApp, true, time.Now())
		return err
	}
	modeOn := func(s release.Store) error {
		_, err := SetPerInstance(ctx, s, tAcct, tApp, true, "op", time.Now())
		return err
	}
	modeOff := func(s release.Store) error {
		_, err := SetPerInstance(ctx, s, tAcct, tApp, false, "op", time.Now())
		return err
	}

	// Mode on first, pause second: the pause meets per-instance mode and
	// holds every instance.
	s := setup(t)
	race(t, s, modeOn, pause)
	held(t, s, true)

	// Pause first, mode on second: the app's manual pause is carried onto
	// every instance by the switch.
	s = setup(t)
	race(t, s, pause, modeOn)
	held(t, s, true)

	// Per-instance app: pause first (the hold), mode off second: the hold
	// becomes the app sender's own pause.
	s = setup(t)
	if err := modeOn(s); err != nil {
		t.Fatal(err)
	}
	race(t, s, pause, modeOff)
	held(t, s, false)

	// Mode off first, pause second: the pause meets an ordinary app.
	s = setup(t)
	if err := modeOn(s); err != nil {
		t.Fatal(err)
	}
	race(t, s, modeOff, pause)
	held(t, s, false)
}
