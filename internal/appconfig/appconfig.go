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
	// ExecDelivery is the app's opt-in for issue #18's third SyncExec
	// eligibility case: a TCP-addr exec route (Backing == "", Socket == "",
	// Addr != "") whose process carlos does not spawn or own — an
	// app-supervised instance family (titogo's router fleet is the
	// motivating case). "" (the zero value, omitted from JSON) means not
	// opted in; ExecDeliveryFile ("file") means SyncExec writes this app's
	// routes' merged config to <dataDir>/<host>.config.env exactly as it
	// does for socket-exec routes — but NEVER bounces them, since carlos
	// does not own the process (see syncexec.go).
	//
	// Additive to schema 1 (schema is not bumped for this field), so any
	// other value is refused at SET time (SetExecDelivery, ValidExecDelivery)
	// and, since an older binary must still be able to parse a manifest a
	// newer one wrote, ignored — loudly, once per pass — at SYNC time
	// (see SyncExec's checkOptedIn) rather than causing a hard failure.
	//
	// APP-LEVEL ONLY: read from the default bundle (config.json) alone.
	// SetExecDelivery has no environment-scoped variant, unlike apply's
	// applyAt generalization — a named environment's manifest is never a
	// valid place for this field, and LoadMerged's merged result never
	// carries it forward. The reader is the app's own supervisor, one
	// program per app, not per-route or per-environment: per-route or
	// per-environment opt-in would let half a fleet read config the other
	// half silently ignores, the "config-that-lies" failure mode (issue
	// #18 design comment, 2026-08-03).
	ExecDelivery string `json:"exec_delivery,omitempty"`
}

// ExecDeliveryFile is the only non-empty value ValidExecDelivery accepts
// today for Manifest.ExecDelivery — see its doc comment.
const ExecDeliveryFile = "file"

// ValidExecDelivery reports whether v is a value this binary understands
// for Manifest.ExecDelivery: "" (not opted in) or ExecDeliveryFile. Shared
// by the set-time refusal (SetExecDelivery, appconfig_cli.go's
// runEnvExecDelivery) and SyncExec's sync-time ignore-with-a-log, so the
// two can never define "valid" differently.
func ValidExecDelivery(v string) bool {
	return v == "" || v == ExecDeliveryFile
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
