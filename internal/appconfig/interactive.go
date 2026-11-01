package appconfig

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/carlosframework/platform/internal/release"
)

// GetInteractive reads whether the app allows interactive sessions (rootfs
// apps spec §5.10, C9). No config.json is off, not an error (Get's own
// convention). The console's session door and the box both read it.
func GetInteractive(ctx context.Context, s release.Store, acct, app string) (bool, error) {
	m, err := Get(ctx, s, acct, app)
	if err != nil {
		return false, err
	}
	return m != nil && m.Interactive, nil
}

// SetInteractive writes the setting into the default bundle by the CAS
// read-modify-write SetSwapPolicy uses, and returns what is stored. Off is
// stored as the ABSENT key. A call that changes nothing writes nothing and
// touches nothing: turning it off on an app with no config.json never
// creates one. Turning it on for such an app creates a bundle with no vars,
// which config sync leaves alone (renderExecConfig's keepAbsent), so no
// instance restarts.
func SetInteractive(ctx context.Context, s release.Store, acct, app string, on bool) (claimResult0 bool, claimResult1 error) {
	claimResult1 = release.WithAppMutation(ctx, s, acct, app, "appconfig.SetInteractive", func(claimContext context.Context) error {
		claimResult0, claimResult1 = claimRawSetInteractive(claimContext, s, acct, app, on)
		return claimResult1
	})
	return
}

// claimRawSetInteractive is the unwrapped implementation of SetInteractive,
// called from within the WithAppMutation wrapper.
func claimRawSetInteractive(ctx context.Context, s release.Store, acct, app string, on bool) (bool, error) {
	if !release.ValidAccount(acct) {
		return false, fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return false, fmt.Errorf("config: invalid app %q", app)
	}
	key := Key(acct, app)
	m, etag, _, err := getForWriteAt(ctx, s, key, app)
	if err != nil {
		return false, err
	}
	if m.Interactive == on {
		return on, nil
	}
	next := m
	next.Interactive = on
	next.Schema, next.App = manifestSchema(&next), app
	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return false, err
	}
	if _, err := s.Put(ctx, key, raw, etag); err != nil {
		return false, err
	}
	// A config change for the fast loop, as SetSwapPolicy's is:
	// best-effort, since the write above has landed.
	touchLogged(ctx, s, acct, app)
	return on, nil
}
