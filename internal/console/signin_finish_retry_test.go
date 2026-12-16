package console

import (
	"context"
	"strings"
	"testing"
)

// TestSigninFinishRetryAfterPanic: a store call that panics in a run is
// recovered by the job runner; the row is tried again soon, as after any
// passing failure.
func TestSigninFinishRetryAfterPanic(t *testing.T) {
	fx := newSigninSetFx(t)
	fx.set(t)
	useFinishStage(t, func(_, stage string) error {
		if stage == "publish" {
			panic("store bug")
		}
		return nil
	})
	if !fx.srv.signinFinishRun(context.Background(), signinApp{fx.acctID, fx.app}) {
		t.Fatal("a run that panicked is not tried again soon")
	}
}

// TestSigninFinishNoSigningKey: with no signing key the gate cannot publish
// its list. The row says so, is not tried again every half minute, issues
// nothing, and finishes once the console has its key.
func TestSigninFinishNoSigningKey(t *testing.T) {
	fx := newSigninSetFx(t)
	fx.on(t)
	fx.sql(t, `UPDATE signin_gates SET state = 'on', gen = gen + 1, gid = ?, announce_pending = 1`, strings.Repeat("e", 32))
	key := fx.srv.cfg.Key
	fx.srv.cfg.Key = nil
	if fx.srv.signinFinishRun(context.Background(), signinApp{fx.acctID, fx.app}) {
		t.Fatal("a run with no signing key is tried again within the minute")
	}
	if row := fx.gateRow(t, fx.app); row["cause"] != signinNoKeysMsg || fx.issuable(t) {
		t.Fatalf("with no key the row is %v", row)
	}
	// A finished gate is held to it too, by the sweep.
	fx.sql(t, `UPDATE signin_gates SET cause = '', done_gen = gen, announce_pending = 0`)
	apps, err := fx.srv.signinFinishSweep(context.Background())
	if err != nil || len(apps) != 1 {
		t.Fatalf("the sweep with no key = %v, %v", apps, err)
	}
	fx.srv.signinFinishRun(context.Background(), apps[0])
	if fx.issuable(t) {
		t.Fatal("a gate issues with no key to sign its list")
	}
	fx.srv.cfg.Key = key
	if err := fx.finish(); err != nil || !fx.issuable(t) {
		t.Fatalf("with the key back = %v, %v", err, fx.gateRow(t, fx.app))
	}
}
