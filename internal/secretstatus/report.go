// Package secretstatus is what `carlos secrets status` reports: how many
// stored config secrets are on each envelope format (v1, CSB2, CSB3, or
// none of them), which key each one claims it was sealed to, which v1
// secrets are left, and, with keys in the operator's own terminal, which
// ones open (post-quantum secrets spec, decision 14).
//
// It reads a deployment bucket directly and nothing else: app config
// bundles and the fleet owner records' key history. It writes nothing,
// reads no escrow and no version history, and cannot tell where an app
// runs, so it never calls a secret "platform" or "fleet"; a report says so
// in NotMeasured.
//
// Nothing a writer chose is echoed unchecked. A path, bundle or var name
// reaches the report only after it passes its shape check, a claim only
// when it is a well-formed fingerprint, and a reason is one of the fixed
// Reason values, never a store error's text.
package secretstatus

import (
	"context"

	"github.com/carlosframework/platform/internal/appconfig"
)

// Store is release.Store's method set, declared here so this package does
// not import internal/release (the code-health release-importers ratchet).
// The appconfig readers Build calls take a release.Store, and a Store is
// assignable to one. This package calls only Get, List and ListDirs; Put
// and Delete are here only so that assignment compiles.
type Store interface {
	Get(ctx context.Context, key string) ([]byte, string, error)
	Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error)
	List(ctx context.Context, prefix string) ([]string, error)
	ListDirs(ctx context.Context, prefix string) ([]string, error)
	Delete(ctx context.Context, key string) error
}

// VarRef names one secret, never its value.
type VarRef struct {
	Account string `json:"account"`
	App     string `json:"app"`
	Bundle  string `json:"bundle"` // "default", "environment <name>", "instance <host>"
	Var     string `json:"var"`    // always passes appconfig.ValidVarName
}

// Counts is secrets by envelope format.
type Counts struct {
	V1    int `json:"v1"`
	CSB2  int `json:"csb2"`
	CSB3  int `json:"csb3"`
	Other int `json:"other"` // invalid, malformed or unknown version
}

// Total is every secret counted.
func (c Counts) Total() int { return c.V1 + c.CSB2 + c.CSB3 + c.Other }

// The holders a ClaimRow names: who a secret's sealed_to says it was
// sealed to. A claim is written by whoever stored the secret, so it is
// what the secret says, not proof.
const (
	HolderDeployment   = "deployment"    // the deployment's own key (the console record)
	HolderFleetHistory = "fleet-history" // a fingerprint in fleet registration history
	HolderNone         = "none"          // no claim recorded
	HolderUnrecognised = "unrecognised"  // a claim that is not a fingerprint; never stored here
	HolderOtherKey     = "other-key"     // a well-formed fingerprint of neither
)

// ClaimRow is the secrets that claim one holder, by format.
type ClaimRow struct {
	Holder      string `json:"holder"`      // one of the Holder constants
	Fingerprint string `json:"fingerprint"` // set only for HolderDeployment (a validated fingerprint)
	Counts      Counts `json:"counts"`
}

// Verified is what the keys in the operator's terminal made of each secret
// with a valid name and a well-formed envelope.
type Verified struct {
	Opened     int      `json:"opened"`
	NoKey      int      `json:"no_key"`     // this run holds no key for the secret's version
	Failed     []VarRef `json:"failed"`     // held that version's key, and it did not open
	Mismatched []VarRef `json:"mismatched"` // a non-empty claim that is not the held key (checked before opening)
}

// Reason is why something was not read: a fixed value, never a store
// error's text or a stored name. The CLI turns each into its sentence.
type Reason string

const (
	ReasonNotAppPath   Reason = "not-an-app-path"           // a folder under apps/ that is not <account>/<app>
	ReasonNotEnvBundle Reason = "not-an-environment-bundle" // an object under environments/ of another shape
	ReasonEnvNoJSON    Reason = "environment-without-json"  // environments/<valid name>, with no .json
	ReasonNotOverlay   Reason = "not-an-instance-overlay"   // an object under instances-config/ of another shape
	ReasonUnreadable   Reason = "unreadable"                // a listing or bundle that failed to read or parse
	ReasonBadVar       Reason = "invalid-var-name"          // a bundle holding a secret whose name is not a var name
	ReasonFleetRecord  Reason = "fleet-record-unreadable"   // a fleet owner record that failed to read or parse
	ReasonConsoleRec   Reason = "console-record-unreadable" // the console record naming the deployment's key
)

// ListError is a listing the report cannot go on without (accounts/ for the
// fleet records, apps/ for the bundles). Its text names only that fixed
// folder, never the store's error: a directory store's walk error names
// the stored path it stopped at, which may hold anything a writer chose.
// The cause stays reachable through Unwrap.
type ListError struct {
	Folder string // a fixed prefix of this package's, "accounts/" or "apps/"
	Err    error
}

func (e *ListError) Error() string { return "list " + e.Folder + " failed" }
func (e *ListError) Unwrap() error { return e.Err }

// NotRead is one thing the report skipped, so nothing is skipped silently.
type NotRead struct {
	What   string `json:"what"`   // "<account>/<app>" plus a bundle, built only from shape-checked names; "" when no name passed
	Reason Reason `json:"reason"` // fixed words, never store error text or stored names
}

// StaleWritersUnknown is Report.StaleWriters in this release: whether a
// stale writer stored CSB2 after the switch needs the bucket's version
// history, which slice 1b reads. Decision 14 requires "unknown" rather than
// "clean" where history is unread.
const StaleWritersUnknown = "unknown"

// What a report does not measure, in Report.NotMeasured's order. Both
// renderers print them (user-facing: the comment on each is its id in the
// copy review Paul approved, review eqi3vvcitroy2gbx5rotjn7nee).
const (
	NotMeasuredEscrow    = "escrow"                   // status.notmeasured.escrow
	NotMeasuredPlacement = "where each app runs"      // status.notmeasured.placement
	NotMeasuredVersions  = "older stored versions"    // status.notmeasured.versions
	NotMeasuredDBR1      = "forwarded database reads" // status.notmeasured.dbr1
	NotMeasuredKeymail   = "Keymail mail"             // status.notmeasured.keymail
)

// Report is one run of `carlos secrets status`.
type Report struct {
	Config       Counts     `json:"config"` // every bundle in the bucket; placement is not established in direct mode
	ByClaim      []ClaimRow `json:"by_claim"`
	Verified     *Verified  `json:"verified"` // nil: unverified
	V1           []VarRef   `json:"v1"`
	NotRead      []NotRead  `json:"not_read"`
	StaleWriters string     `json:"stale_writers"` // always StaleWritersUnknown in this release
	NotMeasured  []string   `json:"not_measured"`
}

// Source is what Build reads.
type Source struct {
	Store        Store
	FleetFPs     map[string]bool // fleet key fingerprints in registration history, validated
	DeploymentFP string          // P-256 fingerprint, "" unknown
	Keys         appconfig.Keys  // None(): unverified
	Unread       []NotRead       // the caller's own failed reads; Build puts them first in Report.NotRead
	// LocalStore says Store is a deployment directory, whose every List
	// walks the whole tree whatever the prefix. Build then lists apps/ once
	// and groups the keys by app, rather than listing two folders per app.
	// A bucket lists by prefix, so it is listed per app as before.
	LocalStore bool
}
