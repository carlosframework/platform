// A bundle's version as a page displayed it, so a later write lands only
// on that version (console secrets slice 2, the concurrency section of the
// spec): the console carries it in the settings form and its save handler
// writes through ApplyAtVersion.
package appconfig

import (
	"context"
	"fmt"
	"strings"

	"github.com/carlosframework/platform/internal/release"
)

// BundleVersion is a bundle object's state at a read: whether it exists,
// and its etag when it does. The zero value is "absent".
type BundleVersion struct {
	Found bool
	ETag  string
}

// String is the version's wire form, the one a form field carries:
// "absent", or "e:" followed by the etag.
func (v BundleVersion) String() string {
	if !v.Found {
		return "absent"
	}
	return "e:" + v.ETag
}

// ParseBundleVersion reads String's wire form back. ok is false for
// anything else.
func ParseBundleVersion(s string) (BundleVersion, bool) {
	if s == "absent" {
		return BundleVersion{}, true
	}
	if etag, ok := strings.CutPrefix(s, "e:"); ok {
		return BundleVersion{Found: true, ETag: etag}, true
	}
	return BundleVersion{}, false
}

// bundleKey validates acct, app and envName as GetEnvironment's readers do
// and returns the bundle's key and its human name: envName "" is the
// default bundle (Key), anything else a named environment
// (EnvironmentKey).
func bundleKey(acct, app, envName string) (string, string, error) {
	if !release.ValidAccount(acct) {
		return "", "", fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return "", "", fmt.Errorf("config: invalid app %q", app)
	}
	if envName == "" {
		return Key(acct, app), DefaultBundle, nil
	}
	if !ValidEnvironmentName(envName) {
		return "", "", fmt.Errorf("config: invalid environment name %q", envName)
	}
	return EnvironmentKey(acct, app, envName), envName, nil
}

// GetBundle reads one bundle (envName "" for the default) with its
// version. A bundle that does not exist reads as an empty manifest at
// version absent, not an error.
func GetBundle(ctx context.Context, s release.Store, acct, app, envName string) (*Manifest, BundleVersion, error) {
	key, _, err := bundleKey(acct, app, envName)
	if err != nil {
		return nil, BundleVersion{}, err
	}
	m, etag, found, err := getIfExistsAtETag(ctx, s, key)
	if err != nil {
		return nil, BundleVersion{}, err
	}
	if !found {
		return &Manifest{Schema: 1, App: app, Vars: map[string]Var{}}, BundleVersion{}, nil
	}
	if m.Vars == nil {
		m.Vars = map[string]Var{}
	}
	return m, BundleVersion{Found: true, ETag: etag}, nil
}

// ApplyAtVersion (this, under the app mutation) is apply and
// applyEnvironment with an expectation: the write lands only while the
// bundle is still at want, else it returns release.ErrCASConflict and
// writes nothing. Otherwise it is their merge, their refusal to create a
// bundle on an unset-only call, and their generation touch. A call that
// only unsets keys already gone writes nothing and touches nothing.
func claimRawApplyAtVersion(ctx context.Context, s release.Store, acct, app, envName string, want BundleVersion, sets map[string]Var, unsets []string) (int, error) {
	key, bundle, err := bundleKey(acct, app, envName)
	if err != nil {
		return 0, err
	}
	r, _, wrote, err := applyAtExpecting(ctx, s, key, app, bundle, &want, "", sets, unsets)
	if err != nil {
		return 0, err
	}
	if wrote {
		touchLogged(ctx, s, acct, app)
	}
	return len(r.Unset), nil
}
