// Package appconfig is the per-app config/secrets plane: a bucket-backed
// manifest of plain env vars and sealed secrets (internal/release parallel —
// see its doc comment — sharing only the underlying Store), a native
// seal/open primitive, and the host-side render/sync that materializes a
// manifest into the EnvironmentFile carlos-app@.service already reads.
//
// Bucket layout (deployment bucket, account-scoped like every other app key
// internal/release writes):
//
//	apps/<acct>/<app>/config.json   CAS-guarded config manifest
package appconfig

import (
	"regexp"

	"github.com/carlosframework/platform/internal/release"
)

// Manifest holds every config var and secret an app has set, together so a
// host materializes both with one bucket fetch.
type Manifest struct {
	Schema int            `json:"schema"` // 1
	App    string         `json:"app"`
	Vars   map[string]Var `json:"vars"`
}

// Var is one config var or secret. Kind selects which of Value/Envelope is
// populated: "env" vars are plaintext (Value); "secret" vars are sealed
// client-side before upload (Envelope, base64 — see crypto.go's Seal).
type Var struct {
	Kind     string `json:"kind"`
	Value    string `json:"value,omitempty"`
	Envelope string `json:"envelope,omitempty"`
}

// Key is the bucket key of app's config manifest, account-scoped by
// deriving it from release.AppPrefix rather than restating its shape (app
// names are unique only within an account) — a manifest has to sit under
// the same prefix as everything else the app owns, permanently.
func Key(acct, app string) string {
	return release.AppPrefix(acct, app) + "config.json"
}

// varNameRe: a leading letter or underscore, then letters/digits/underscore
// — the shape every shell and systemd's EnvironmentFile parser expect a
// variable name to have. Case is not restricted (systemd doesn't care).
var varNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidVarName reports whether k is usable as an env/secret var name.
func ValidVarName(k string) bool { return varNameRe.MatchString(k) }
