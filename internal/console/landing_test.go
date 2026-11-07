package console

import (
	"context"
	"sync"
	"testing"
)

// A first sign-in's landing can arrive twice at once (a double tap, a reload
// while the first is still minting): one personal account, not two.
func TestCurrentAccountConcurrentLandingsMintOnce(t *testing.T) {
	fx := newConsoleFixture(t)
	const addr = "twice@example.com"
	var wg sync.WaitGroup
	got := make([]string, 8)
	errs := make([]error, 8)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], errs[i] = fx.srv.currentAccount(context.Background(), addr)
		}()
	}
	wg.Wait()
	for i := range got {
		if errs[i] != nil {
			t.Fatalf("landing %d: %v", i, errs[i])
		}
		if got[i] != got[0] {
			t.Fatalf("landings disagree: %q vs %q", got[i], got[0])
		}
	}
	accts, err := fx.st.AccountsFor(addr)
	if err != nil || len(accts) != 1 {
		t.Fatalf("accounts = %v, %v; want exactly one", accts, err)
	}
}

// A browser that gives up mid-landing must not strand a half-minted account:
// the mint runs to the end even when the request's context is already gone.
func TestCurrentAccountMintSurvivesCancelledRequest(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.Releases = ctxStore{fx.srv.cfg.Releases} // metricsview_test.go
	const addr = "gaveup@example.com"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sqid, err := fx.srv.currentAccount(ctx, addr)
	if err != nil {
		t.Fatalf("landing with a cancelled request: %v", err)
	}
	accts, err := fx.st.AccountsFor(addr)
	if err != nil || len(accts) != 1 || accts[0].Sqid != sqid {
		t.Fatalf("accounts = %v, %v; want the one minted (%s)", accts, err, sqid)
	}
}
