package console

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// slowKeys is the console's atomic store with GETs of slow keys taking d.
type slowKeys struct {
	release.Store
	d    time.Duration
	slow func(key string) bool
}

func (*slowKeys) AtomicConditionalPut() {}

func (s *slowKeys) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.slow(key) {
		select {
		case <-time.After(s.d):
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	return s.Store.Get(ctx, key)
}

func (s *slowKeys) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	return s.Store.(release.ModLister).ListMod(ctx, prefix)
}

// TestSigninSetOneDeadlineFromEntry: six tombstones of the app's old
// records, each slow to read, so that step 1 alone takes longer than the
// whole of turning a gate on may. The answer comes at that one deadline,
// from the door's call, not after a fresh one for step 2.
func TestSigninSetOneDeadlineFromEntry(t *testing.T) {
	fx := newSigninSetFx(t)
	for i := range 6 {
		host := fmt.Sprintf("old%d.%s.%s", i, fx.acct, fx.appsDomain)
		fx.put(t, provision.RecordKey(fx.acct, fx.app, host), `{"schema":1,"host":"`+host+`","app":"`+fx.app+`","account":"`+fx.acct+`","retired":true}`)
	}
	shorten(t, &signinSetWithin, 2*time.Second)
	shorten(t, &signinCallWithin, time.Second)
	fx.srv.cfg.Releases = &slowKeys{Store: fx.srv.cfg.Releases, d: 450 * time.Millisecond,
		slow: func(key string) bool { return strings.Contains(key, "/old") }}
	start := time.Now()
	code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
	took := time.Since(start)
	if code != 503 || a.Error != signinDeadlineMsg {
		t.Errorf("set past its deadline = %d %q", code, a.Error)
	}
	if took > signinSetWithin+700*time.Millisecond {
		t.Errorf("set answered %v after the door's call, past its one deadline of %v", took, signinSetWithin)
	}
	if fx.gateRow(t, fx.app) != nil {
		t.Error("a set past its deadline left a row")
	}
}
