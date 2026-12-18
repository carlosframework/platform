// CAS-guarded reads and writes of a Manifest, on top of release.Store — the
// same read-modify-write-with-If-Match discipline release.Promote already
// uses for channel pointers, without that function's signing (config
// manifests aren't a fleet trust boundary the way a channel pointer is:
// nothing executes because a manifest says so).
package appconfig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/carlosframework/platform/internal/release"
)

// Get fetches app's config manifest, an empty one (not an error) if it has
// never been configured — a valid state for `list`, which has nothing to
// print either way.
func Get(ctx context.Context, s release.Store, acct, app string) (*Manifest, error) {
	m, found, err := getIfExists(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	if !found {
		return &Manifest{Schema: 1, App: app, Vars: map[string]Var{}}, nil
	}
	return m, nil
}

// getIfExists is Get plus the one bit Get deliberately folds away: whether a
// manifest object exists in the bucket at all. An empty manifest is
// ambiguous on its own — "never configured" and "configured, then fully
// unset" both read as zero vars — and Sync must tell them apart: the first
// has to leave a host's hand-staged env file untouched, the second has to
// converge it to empty. found==false means no object, and the returned
// manifest is nil.
func getIfExists(ctx context.Context, s release.Store, acct, app string) (*Manifest, bool, error) {
	if !release.ValidAccount(acct) {
		return nil, false, fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return nil, false, fmt.Errorf("config: invalid app %q", app)
	}
	return getIfExistsAt(ctx, s, Key(acct, app))
}

// getIfExistsAt is getIfExists generalized to any manifest key — Key(acct,
// app) for the default bundle, EnvironmentKey(acct, app, name) for a named
// one (see environments.go), InstanceConfigKey(acct, app, host) for an
// instance overlay (instances.go). Same shape either way: all three are the
// identical manifest format at sibling bucket paths, so one read path
// serves them.
func getIfExistsAt(ctx context.Context, s release.Store, key string) (*Manifest, bool, error) {
	m, _, found, err := getIfExistsAtETag(ctx, s, key)
	return m, found, err
}

// getIfExistsAtETag is getIfExistsAt plus the object's etag, which the
// instance layer's reader needs and the other two bundles' readers do not:
// the delivery ack names the etag of the overlay the agent rendered
// (senders design §6.5), and an etag dropped here could not be recovered
// later without a second read racing the first.
func getIfExistsAtETag(ctx context.Context, s release.Store, key string) (*Manifest, string, bool, error) {
	raw, etag, err := s.Get(ctx, key)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", false, nil
		}
		return nil, "", false, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, "", false, fmt.Errorf("config %s: %w", key, err)
	}
	// json.Unmarshal has already dropped any fields this binary doesn't
	// know about, so acting on a newer-schema manifest would silently
	// discard whatever those fields meant. Refuse instead. Schema 2 is an
	// owned environment (Manifest.OwnerScope); a binary that stopped at 1
	// refuses it here, which is what keeps an old box from rendering an
	// owned bundle with the default bundle folded in.
	if m.Schema > MaxSchema {
		return nil, "", false, fmt.Errorf("config %s: schema %d is newer than this binary understands — upgrade carlos", key, m.Schema)
	}
	return &m, etag, true, nil
}

// getForWriteAt is Get plus the two bits a caller needs to write back: the
// etag (a not-found manifest reads as empty with etag "", a create-only Put)
// and whether the object exists at all. found is NOT inferable from the etag
// — a store is free to hand back an empty etag for an object that exists —
// and applyAt's refusal to create a bundle on an unset-only call turns on it.
// Generalized to any manifest key; see getIfExistsAt's doc comment for why
// one path serves both the default bundle and a named environment.
func getForWriteAt(ctx context.Context, s release.Store, key, app string) (Manifest, string, bool, error) {
	m, etag, _, found, err := getForWriteAtVersion(ctx, s, key, app)
	return m, etag, found, err
}

// getForWriteAtVersion is getForWriteAt plus the Version of the exact bytes
// the manifest was parsed from, for a conditional write: the version it
// compares, the etag it writes at and the manifest it changes all come from
// this one read, so none of them can describe a different object than the
// others. An absent object is VersionNone.
func getForWriteAtVersion(ctx context.Context, s release.Store, key, app string) (Manifest, string, string, bool, error) {
	raw, etag, err := s.Get(ctx, key)
	switch {
	case err == nil:
		var m Manifest
		if uerr := json.Unmarshal(raw, &m); uerr != nil {
			return Manifest{}, "", "", false, fmt.Errorf("config %s: %w", key, uerr)
		}
		// Same newer-schema refusal as getIfExists — writing back through
		// this path would downgrade the object to schema 1 minus the fields
		// unmarshal already dropped. For an owned (schema 2) environment
		// this is what keeps an old CLI in bucket mode from rewriting it
		// without its owner_scope.
		if m.Schema > MaxSchema {
			return Manifest{}, "", "", false, fmt.Errorf("config %s: schema %d is newer than this binary understands — upgrade carlos", key, m.Schema)
		}
		return m, etag, Version(raw, true), true, nil
	case errors.Is(err, os.ErrNotExist):
		return Manifest{Schema: 1, App: app, Vars: map[string]Var{}}, "", VersionNone, false, nil
	default:
		return Manifest{}, "", "", false, err
	}
}

// apply reads, applies sets and unsets, and writes back via CAS, reporting
// what it did as a Receipt (len(Unset) is how many of unsets were actually
// present). A racing concurrent write surfaces as release.ErrCASConflict —
// callers report it and let the operator re-run; there is no automatic
// retry, matching release.Promote's own behavior. expect, when not "", makes
// the write conditional on the layer's version (see applyAt).
//
// On success it also touches the app's generation object (generation.go), so
// the change is visible to the agent's fast loop within seconds rather than
// at the next hourly sweep. Best-effort by construction: the manifest write
// has already landed by then, so a failed touch is logged, never returned
// (see touchLogged).
func apply(ctx context.Context, s release.Store, acct, app, bundle, expect string, sets map[string]Var, unsets []string) (Receipt, error) {
	if !release.ValidAccount(acct) {
		return Receipt{}, fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return Receipt{}, fmt.Errorf("config: invalid app %q", app)
	}
	r, _, err := applyAt(ctx, s, Key(acct, app), app, bundle, expect, sets, unsets)
	if err != nil {
		return Receipt{}, err
	}
	touchLogged(ctx, s, acct, app)
	return r, nil
}

// applyAt is apply generalized to any manifest key — see getIfExistsAt's doc
// comment for why one path serves both the default bundle and a named
// environment. Callers validate acct/app/environment-name themselves before
// reaching here, same division as apply does for Key(acct, app). bundle is
// how to name this object to a human ("default", or the environment name);
// it never affects which key is written.
//
// An unset-only call against an object that does not exist is REFUSED, not
// silently turned into a create (2026-08-02 review, CRITICAL 2). Creating it
// would mint an empty manifest, and an empty manifest that EXISTS means
// "configured, then fully unset" by this package's own contract — which is
// exactly the state Sync converges every one of that app's route env files
// to empty for, as root, restarting each unit. It also minted phantom
// environment bundles that then satisfied `carlos route -environment`'s
// existence rail. Sets still create, which is how a bundle is meant to come
// into being.
//
// expect, when not "", makes the write conditional (config receipts spec
// §4.5): the layer's version on the one read this write is made against
// must equal it ("none": no object yet), else ErrVersionMismatch and nothing
// is written. The comparison follows the existing refusals above it, so a
// conditional unset-only call against a missing bundle is still refused as
// a missing bundle. The etag from that same read guards the write, so the
// compare holds up to the write only on a store whose conditional Put is
// atomic (release.HasAtomicConditionalPut); choosing to rely on that is the
// caller's decision, not this function's.
func applyAt(ctx context.Context, s release.Store, key, app, bundle, expect string, sets map[string]Var, unsets []string) (Receipt, string, error) {
	r, newETag, _, err := applyAtExpecting(ctx, s, key, app, bundle, nil, expect, sets, unsets)
	return r, newETag, err
}

// applyAtExpecting is applyAt with an expectation: when want is not nil,
// the object's state as read for the write (found, etag) must be *want, or
// nothing is written and the call returns release.ErrCASConflict. The
// check sits between the read and the write, and the write is at the read
// etag, so a change made after the read surfaces as the store's own CAS
// conflict. With an expectation, a call that sets nothing and finds none
// of its unsets present writes nothing (the spec's "unsetting a variable
// that is already gone is a no-op"), and wrote is false so the caller
// skips the generation touch too. applyAt passes nil, which is applyAt's
// behaviour unchanged.
//
// want (console secrets: the etag a settings page displayed) and expect
// (config receipts: a cv1 version) are independent expectations on the
// same read. Each keeps its own refusal; no caller passes both today.
func applyAtExpecting(ctx context.Context, s release.Store, key, app, bundle string, want *BundleVersion, expect string, sets map[string]Var, unsets []string) (Receipt, string, bool, error) {
	for k, v := range sets {
		if !ValidVarName(k) {
			return Receipt{}, "", false, fmt.Errorf("config: invalid var name %q", k)
		}
		// Env values are validated here, while the operator can still see
		// the plaintext — a bad value that only failed at render time would
		// stall the whole app's config convergence on every host, hours
		// later and out of sight. Secret values get the same check in the
		// CLI, before sealing; by this point they're opaque envelopes.
		if v.Kind == "env" {
			if err := ValidVarValue(v.Value); err != nil {
				return Receipt{}, "", false, fmt.Errorf("config: var %s: %w", k, err)
			}
		}
	}
	m, etag, before, found, err := getForWriteAtVersion(ctx, s, key, app)
	if err != nil {
		return Receipt{}, "", false, err
	}
	if want != nil && (found != want.Found || (found && etag != want.ETag)) {
		return Receipt{}, "", false, fmt.Errorf("config: %s %s bundle changed since it was read: %w", app, bundle, release.ErrCASConflict)
	}
	if !found && len(sets) == 0 {
		return Receipt{}, "", false, fmt.Errorf("config: %s has no %s bundle — nothing to unset", app, bundle)
	}
	if expect != "" && expect != before {
		return Receipt{}, "", false, ErrVersionMismatch
	}
	if err := checkUnboundSets(&m, sets); err != nil {
		return Receipt{}, "", false, err
	}
	r := applyToManifest(&m, sets, unsets)
	if want != nil && len(sets) == 0 && len(r.Unset) == 0 {
		r.VersionBefore, r.VersionAfter = before, before
		return r, etag, false, nil
	}
	// The new etag is returned because the instance layer's writer (design
	// §6.5) has to hand it to whoever will later compare it with an agent's
	// delivery ack. The other two bundles' callers ignore it.
	raw, newETag, err := putManifestAt(ctx, s, key, app, &m, etag)
	if err != nil {
		return Receipt{}, "", false, conditionalPutErr(expect, err)
	}
	r.VersionBefore, r.VersionAfter = before, Version(raw, true)
	r.Changed = r.VersionBefore != r.VersionAfter
	return r, newETag, true, nil
}

// checkUnboundSets refuses a secret set whose envelope OpenKeys would read
// as v1 (unbound), unless it is byte for byte the envelope m already holds
// under that name (hunt H3-M3). m is the bundle as read for this write, so
// the check and the write rest on the same read. A value that is not base64
// at all opens nowhere and is left to the doors' CheckEnvelope, as before.
//
// A v1 envelope opens under any account's config (OpenKeys), so the only
// evidence of where one belongs is where it already sits. One that sits in
// this very slot may go on sitting there: rewriting it unchanged reveals
// nothing it did not already. Anything else is refused: a v1 copied from
// another tenant's config (the finding: anyone who can read the bucket and
// write their own app's config), the same value moved to another name or
// bundle, and a fresh v1 from a sealer that predates v2. Every current
// client seals v2 (Seal), so none of them is refused.
//
// Names are checked sorted, so a write with several refused vars always
// names the same one.
func checkUnboundSets(m *Manifest, sets map[string]Var) error {
	keys := make([]string, 0, len(sets))
	for k := range sets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := sets[k]
		if v.Kind != "secret" || !envelopeUnbound(v.Envelope) {
			continue
		}
		if old, ok := m.Vars[k]; ok && old.Kind == "secret" && old.Envelope == v.Envelope {
			continue
		}
		return &UnboundEnvelopeError{Var: k}
	}
	return nil
}

// conditionalPutErr is a manifest write's error as a conditional caller
// must see it. The write was made at the etag of the read whose version
// matched expect, so a CAS conflict means another writer moved the layer in
// between: for a conditional write that is the same refusal as a mismatch at
// read, and nothing was written. An unconditional write keeps
// release.ErrCASConflict, which its callers already answer.
func conditionalPutErr(expect string, err error) error {
	if expect != "" && errors.Is(err, release.ErrCASConflict) {
		return ErrVersionMismatch
	}
	return err
}

// putManifestAt is the ONE write of a manifest object: it stamps the app
// and the schema (manifestSchema: 2 for an owned environment, 1 otherwise,
// so owner_scope and the schema number always travel together) and writes
// at the caller's CAS position. etag "" is create-only. It returns the bytes
// it wrote as well as the new etag: a layer's version is a hash of its
// bytes, and these are the only bytes this process knows landed, so a
// receipt names them rather than a second read another writer could race.
//
// It refuses a manifest holding a var whose further envelopes
// (Var.SealedAlso) are malformed or not CSB2 (*SealedAlsoError), whichever
// writer built it: a set, a fork or an adopt. The check reads the whole
// manifest, not only the vars this write changed, because this is the one
// place every writer passes.
func putManifestAt(ctx context.Context, s release.Store, key, app string, m *Manifest, etag string) ([]byte, string, error) {
	if err := checkSealedAlsoSets(m.Vars); err != nil {
		return nil, "", err
	}
	m.Schema, m.App = manifestSchema(m), app
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, "", err
	}
	newETag, err := s.Put(ctx, key, raw, etag)
	if err != nil {
		return nil, "", err
	}
	return raw, newETag, nil
}

// DefaultBundle is how the default bundle (config.json) is named to a human
// in messages — the same vocabulary ValidEnvironmentName reserves and the CLI
// prints, kept in one place so an error from this package and a `list` header
// can never drift apart.
const DefaultBundle = "default"

// SetEnv writes one or more plaintext config vars.
func claimRawSetEnv(ctx context.Context, s release.Store, acct, app string, kv map[string]string) error {
	sets := make(map[string]Var, len(kv))
	for k, v := range kv {
		sets[k] = Var{Kind: "env", Value: v}
	}
	_, err := apply(ctx, s, acct, app, DefaultBundle, "", sets, nil)
	return err
}

// SetSecret writes one or more secrets. sealed values must already be
// Seal-produced envelopes (Sealer.Seal's Vars, or a Var built around an
// envelope sealed elsewhere) — this function stores them opaquely and never
// sees plaintext. Kind is forced to "secret".
func claimRawSetSecret(ctx context.Context, s release.Store, acct, app string, sealed map[string]Var) error {
	sets := make(map[string]Var, len(sealed))
	for k, v := range sealed {
		v.Kind = "secret"
		sets[k] = v
	}
	_, err := apply(ctx, s, acct, app, DefaultBundle, "", sets, nil)
	return err
}

// Unset removes vars (env or secret) by key from the default bundle,
// returning how many of keys were actually there. Unsetting a key that isn't
// set is a no-op success, matching heroku config:unset's idempotence —
// unsetting from a bundle that does not EXIST is not (see applyAt).
func claimRawUnset(ctx context.Context, s release.Store, acct, app string, keys []string) (int, error) {
	r, err := apply(ctx, s, acct, app, DefaultBundle, "", nil, keys)
	return len(r.Unset), err
}

// SetExecDelivery writes (`file`) or clears (`""`) the DEFAULT bundle's
// exec_delivery field — issue #18's TCP-addr exec route opt-in (see
// Manifest.ExecDelivery). The app-level door, unchanged in behaviour and
// signature; SetExecDeliveryAt is the general one.
func claimRawSetExecDelivery(ctx context.Context, s release.Store, acct, app, value string) error {
	return SetExecDeliveryAt(ctx, s, acct, app, "", value)
}

// SetExecDeliveryAt writes or clears exec_delivery in ONE bundle: the
// default bundle (envName == "") or a named environment's, via the same
// CAS read-modify-write path SetEnv/SetSecret/Unset use. value must be
// ValidExecDelivery; anything else is refused here, before it ever reaches
// the bucket, mirroring applyAt's var-name/var-value validation.
//
// Environment scope is issue #195 (ruled 2026-08-16). The app-level flag
// answered "does this APP get files", so opting one relay route in wrote a
// file for every router route of the same app too — a fleet-wide switch
// thrown to deliver one service's credential. The flag now lives wherever
// the route's config comes from, and clearing it in a named bundle means
// INHERIT the app default, never "off": a bundle that says nothing has not
// asked for delivery to stop. Route scope is still refused — see
// Manifest.ExecDelivery.
//
// Turning the field off against a bundle that does not exist is refused,
// not silently turned into a create — the same "unset-only against a
// nonexistent object" refusal applyAt documents, for the same reason:
// minting an empty bundle just to hold an absent flag would satisfy
// `carlos route -environment`'s existence rail and Sync's "configured,
// then fully unset" state for nothing the operator asked for.
func claimRawSetExecDeliveryAt(ctx context.Context, s release.Store, acct, app, envName, value string) error {
	if !release.ValidAccount(acct) {
		return fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return fmt.Errorf("config: invalid app %q", app)
	}
	if !ValidExecDelivery(value) {
		return fmt.Errorf("config: invalid exec_delivery %q — want %q or \"\" (off/inherit)", value, ExecDeliveryFile)
	}
	key, label := Key(acct, app), "default"
	if envName != "" {
		if !ValidEnvironmentName(envName) {
			return fmt.Errorf("config: invalid environment name %q", envName)
		}
		key, label = EnvironmentKey(acct, app, envName), envName
	}
	m, etag, found, err := getForWriteAt(ctx, s, key, app)
	if err != nil {
		return err
	}
	if !found && value == "" {
		return fmt.Errorf("config: %s has no %s bundle — nothing to turn off", app, label)
	}
	m.ExecDelivery = value
	if _, _, err := putManifestAt(ctx, s, key, app, &m, etag); err != nil {
		return err
	}
	// The opt-in flag changes what SyncExec delivers for this app's routes,
	// so it is a config change like any other and earns the same fast
	// convergence — see apply's comment for why the touch cannot fail this
	// call. The generation object is per-APP, not per-bundle
	// (generation.go), so an environment-scoped write signals through the
	// same key an app-level one does — which is why the fast loop needs no
	// new bundle awareness for this half.
	touchLogged(ctx, s, acct, app)
	return nil
}
func SetEnv(ctx context.Context, s release.Store, acct, app string, kv map[string]string) (claimResult0 error) {
	claimResult0 = release.WithAppMutation(ctx, s, acct, app, "appconfig.SetEnv", func(claimContext context.Context) error {
		claimResult0 = claimRawSetEnv(claimContext, s, acct, app, kv)
		return claimResult0
	})
	return
}
func SetExecDelivery(ctx context.Context, s release.Store, acct, app, value string) (claimResult0 error) {
	claimResult0 = release.WithAppMutation(ctx, s, acct, app, "appconfig.SetExecDelivery", func(claimContext context.Context) error {
		claimResult0 = claimRawSetExecDelivery(claimContext, s, acct, app, value)
		return claimResult0
	})
	return
}
func SetExecDeliveryAt(ctx context.Context, s release.Store, acct, app, envName, value string) (claimResult0 error) {
	claimResult0 = release.WithAppMutation(ctx, s, acct, app, "appconfig.SetExecDeliveryAt", func(claimContext context.Context) error {
		claimResult0 = claimRawSetExecDeliveryAt(claimContext, s, acct, app, envName, value)
		return claimResult0
	})
	return
}
func SetSecret(ctx context.Context, s release.Store, acct, app string, sealed map[string]Var) (claimResult0 error) {
	claimResult0 = release.WithAppMutation(ctx, s, acct, app, "appconfig.SetSecret", func(claimContext context.Context) error {
		claimResult0 = claimRawSetSecret(claimContext, s, acct, app, sealed)
		return claimResult0
	})
	return
}
func Unset(ctx context.Context, s release.Store, acct, app string, keys []string) (claimResult0 int, claimResult1 error) {
	claimResult1 = release.WithAppMutation(ctx, s, acct, app, "appconfig.Unset", func(claimContext context.Context) error {
		claimResult0, claimResult1 = claimRawUnset(claimContext, s, acct, app, keys)
		return claimResult1
	})
	return
}
