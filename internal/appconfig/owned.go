// Owned environments: the named bundles a team credential's scope holds
// (implementation/team-scoped-credentials.md §3, §5). An owned bundle carries
// owner_scope and is written as schema 2; it renders standalone
// (loadMergedETags) and inherits nothing from the default bundle
// (standaloneDefault). The console decides WHO may write one (its scope
// check); this file is the writes themselves, each a CAS read-modify-write
// like every other manifest write here, with the ownership re-checked inside
// the write so a concurrent adopt or release cannot be raced.
package appconfig

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/release"
)

// ErrEnvironmentMissing is a write that names an environment bundle that
// does not exist, where the caller asked for an existing one (adopt,
// release, fork's source).
var ErrEnvironmentMissing = errors.New("config: no such environment")

// ErrEnvironmentExists is a create that names an environment bundle that
// already exists (fork's target, an owned create).
var ErrEnvironmentExists = errors.New("config: environment already exists")

// ErrNotOwnedBy is a scoped write against a bundle the scope does not own:
// unowned, or owned by another scope. The console answers both as the
// not-found of an unknown environment (§4).
var ErrNotOwnedBy = errors.New("config: environment is not owned by this scope")

// ErrOwnedElsewhere is an adopt or fork whose source is owned by a
// different scope. Cross-scope transfer is not in this slice (§9).
var ErrOwnedElsewhere = errors.New("config: environment is owned by another scope")

// ForkFormatError is a fork refused because the new bundle would retain a
// CSB3 envelope, which nothing may write before the deployment activates
// the format (PQ secrets spec decision 12). Only names that pass
// ValidVarName are ever kept, printed or logged: a stored name that fails
// it (written by hand, or by a binary with looser rules) could carry a
// line break or a terminal escape, so it is counted instead.
type ForkFormatError struct {
	Vars    []string // sorted names of retained CSB3 vars that pass ValidVarName; only these are ever printed
	Invalid int      // retained CSB3 vars whose stored name fails ValidVarName; counted, never printed
}

// ForkFormatBadNames follows the list of names in a fork refusal when
// some retained CSB3 vars have stored names that fail ValidVarName and at
// least one passes. {count} is ForkFormatError.Invalid. When none passes,
// the console words the whole refusal itself (fork.sealedformat.allbadnames).
//
// fork.sealedformat.badnames (approved by Paul, review
// eqi3vvcitroy2gbx5rotjn7nee)
const ForkFormatBadNames = "and {count} more whose stored names aren't valid variable names"

// Names is the refusal's list: the valid names, comma-separated, then
// ForkFormatBadNames when Invalid > 0. It is "" when no name is valid:
// there is no list to name, and the caller uses its own sentence.
func (e *ForkFormatError) Names() string {
	if len(e.Vars) == 0 {
		return ""
	}
	names := strings.Join(e.Vars, ", ")
	if e.Invalid == 0 {
		return names
	}
	return names + " " + strings.ReplaceAll(ForkFormatBadNames, "{count}", strconv.Itoa(e.Invalid))
}

func (e *ForkFormatError) Error() string {
	const lead = "config: the fork would retain secrets sealed in a format this deployment does not accept yet (CSB3)"
	if len(e.Vars) == 0 {
		return fmt.Sprintf("%s: %d, none with a valid stored name", lead, e.Invalid)
	}
	return lead + ": " + e.Names()
}

// standaloneDefault is the default-bundle thunk an owned environment
// resolves through: there is none. resolveExecDelivery and AwaitingRestart
// take it in place of the real read, so an owned bundle's opt-in is its own
// and never inherited (§3: "nothing inherited, exec_delivery included").
func standaloneDefault() (*Manifest, bool, error) { return nil, false, nil }

// GetEnvironment reads app's envName bundle with the two bits the console's
// scope check and capture rules need and LoadEnvironment folds away: whether
// the object exists, and its etag. A missing bundle is (nil, "", false, nil).
func GetEnvironment(ctx context.Context, s release.Store, acct, app, envName string) (*Manifest, string, bool, error) {
	if !release.ValidAccount(acct) {
		return nil, "", false, fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return nil, "", false, fmt.Errorf("config: invalid app %q", app)
	}
	if !ValidEnvironmentName(envName) {
		return nil, "", false, fmt.Errorf("config: invalid environment name %q", envName)
	}
	return getIfExistsAtETag(ctx, s, EnvironmentKey(acct, app, envName))
}

// EnvironmentOwners lists app's named environments with the scope each is
// owned by ("" for an unowned one): one listing and one read per bundle.
// The console's list filters and its "no bundle holds the name" capture
// rule read this.
func EnvironmentOwners(ctx context.Context, s release.Store, acct, app string) (map[string]string, error) {
	names, err := ListEnvironments(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(names))
	for _, name := range names {
		if !ValidEnvironmentName(name) {
			// A key under the prefix that is not a bundle name (a stray
			// object) is not an environment; it cannot be owned or
			// referenced, so it is left out rather than failing the list.
			continue
		}
		m, _, found, err := getIfExistsAtETag(ctx, s, EnvironmentKey(acct, app, name))
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		out[name] = m.OwnerScope
	}
	return out, nil
}

// ApplyEnvironmentOwned is ApplyEnvironment for a SCOPED writer: sets and
// unsets against app's envName bundle on behalf of scope. A bundle that does
// not exist is created owned by scope (schema 2), create-only, so two scopes
// racing to create one name see exactly one win. A bundle that exists must
// be owned by scope, checked on the very bytes the CAS write is made
// against, so a release or an adopt landing between the console's check
// and this write surfaces as ErrNotOwnedBy or ErrCASConflict rather than as
// a write into a bundle the scope no longer holds. The console's own capture
// rules (no record references the name, under the app's record lock) run
// before this; this function cannot see records.
func claimRawApplyEnvironmentOwned(ctx context.Context, s release.Store, acct, app, envName, scope string, sets map[string]Var, unsets []string) (int, error) {
	r, err := applyEnvironmentOwned(ctx, s, acct, app, envName, scope, "", sets, unsets)
	return len(r.Unset), err
}

// ApplyEnvironmentOwnedIf is ApplyEnvironmentOwned conditional on the
// bundle's version (config receipts spec §4.5), answering with a Receipt.
// ifVersion "" is the unconditional write ApplyEnvironmentOwned makes.
// Otherwise the ownership check comes first, so a scope that does not own
// the bundle hears ErrNotOwnedBy and learns nothing of its version; then a
// version other than the one read is ErrVersionMismatch, as is a write that
// loses a race to another writer. Nothing is written on any refusal.
//
// ifVersion "none" is refused outright (ErrConditionalCreateOwned), before
// anything is read, so the answer says nothing about whether the bundle
// exists: creating an owned environment is followed by minting its platform
// credentials in further writes, which one precondition cannot cover.
func claimRawApplyEnvironmentOwnedIf(ctx context.Context, s release.Store, acct, app, envName, scope, ifVersion string, sets map[string]Var, unsets []string) (Receipt, error) {
	return applyEnvironmentOwned(ctx, s, acct, app, envName, scope, ifVersion, sets, unsets)
}

// applyEnvironmentOwned is the owned write both doors share: expect "" for
// the unconditional one, a version for the conditional one. The ownership
// check, the version compare, the mutation and the receipt all come from
// the one read whose etag guards the write.
func applyEnvironmentOwned(ctx context.Context, s release.Store, acct, app, envName, scope, expect string, sets map[string]Var, unsets []string) (Receipt, error) {
	if !release.ValidAccount(acct) {
		return Receipt{}, fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return Receipt{}, fmt.Errorf("config: invalid app %q", app)
	}
	if !ValidEnvironmentName(envName) {
		return Receipt{}, fmt.Errorf("config: invalid environment name %q", envName)
	}
	if scope == "" {
		return Receipt{}, errors.New("config: an owned write needs a scope")
	}
	for k, v := range sets {
		if !ValidVarName(k) {
			return Receipt{}, fmt.Errorf("config: invalid var name %q", k)
		}
		if v.Kind == "env" {
			if err := ValidVarValue(v.Value); err != nil {
				return Receipt{}, fmt.Errorf("config: var %s: %w", k, err)
			}
		}
	}
	if expect == VersionNone {
		return Receipt{}, ErrConditionalCreateOwned
	}
	key := EnvironmentKey(acct, app, envName)
	m, etag, before, found, err := getForWriteAtVersion(ctx, s, key, app)
	if err != nil {
		return Receipt{}, err
	}
	if !found {
		if len(sets) == 0 {
			return Receipt{}, fmt.Errorf("config: %s has no %s bundle — nothing to unset", app, envName)
		}
		// A conditional write never reaches the create: "none" was refused
		// above, so any expected version here names an object that is not
		// there.
		if expect != "" {
			return Receipt{}, ErrVersionMismatch
		}
		m.OwnerScope = scope
	} else if m.OwnerScope != scope {
		return Receipt{}, ErrNotOwnedBy
	}
	if expect != "" && expect != before {
		return Receipt{}, ErrVersionMismatch
	}
	if err := checkUnboundSets(&m, sets); err != nil {
		return Receipt{}, err
	}
	r := applyToManifest(&m, sets, unsets)
	raw, _, err := putManifestAt(ctx, s, key, app, &m, etag)
	if err != nil {
		return Receipt{}, conditionalPutErr(expect, err)
	}
	r.VersionBefore, r.VersionAfter = before, Version(raw, true)
	r.Changed = r.VersionBefore != r.VersionAfter
	touchLogged(ctx, s, acct, app)
	return r, nil
}

// SetEnvironmentOwner marks app's envName bundle as owned by scope (adopt:
// scope != "", written as schema 2) or releases it (scope == "", written
// back as schema 1). strip names the keys to drop in the same write — the
// platform-managed keys an adopt must not carry into a scope's reach (§5);
// the walks then mint the environment's own. The bundle must exist
// (ErrEnvironmentMissing); an adopt of a bundle another scope owns is
// ErrOwnedElsewhere, and adopting or releasing one already in that state is
// idempotent. Whether any record is bound to the bundle is the console's
// check, made under the app's record lock around this call.
func claimRawSetEnvironmentOwner(ctx context.Context, s release.Store, acct, app, envName, scope string, strip []string) error {
	if !release.ValidAccount(acct) {
		return fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return fmt.Errorf("config: invalid app %q", app)
	}
	if !ValidEnvironmentName(envName) {
		return fmt.Errorf("config: invalid environment name %q", envName)
	}
	key := EnvironmentKey(acct, app, envName)
	m, etag, found, err := getForWriteAt(ctx, s, key, app)
	if err != nil {
		return err
	}
	if !found {
		return ErrEnvironmentMissing
	}
	if scope != "" && m.OwnerScope != "" && m.OwnerScope != scope {
		return ErrOwnedElsewhere
	}
	m.OwnerScope = scope
	for _, k := range strip {
		delete(m.Vars, k)
	}
	if m.Vars == nil {
		m.Vars = map[string]Var{}
	}
	if _, _, err := putManifestAt(ctx, s, key, app, &m, etag); err != nil {
		return err
	}
	touchLogged(ctx, s, acct, app)
	return nil
}

// ForkEnvironment creates app's `to` bundle owned by scope from `from`'s
// OWN keys: never the default bundle's (from is a named environment, read
// alone), and never a key in strip (the platform-managed keys, §5). Secret
// envelopes are copied verbatim, not re-sealed: Binding is {Account, App}
// (crypto.go), so an envelope sealed for this app opens for any environment
// of it, and no key is needed here. exec_delivery is not copied: an owned
// bundle states its own, or none.
//
// The one exception to the store's v1 rule (checkUnboundSets: a v1
// envelope is accepted only where it already sits). A fork writes through
// putManifestAt, not a door's apply, so a v1 secret in from is copied into
// the new bundle as it is. That crosses no tenant boundary: acct and app
// are one pair for both keys, so the copy stays in the same account and
// app, and every var keeps its name (TestForkStaysInItsOwnAccountAndApp).
// A v1 envelope already opened for this (account, app); the fork lets it
// open for one more environment of it, which the sunset sweep re-seals
// with the rest.
//
// A CSB3 envelope is not copied: a fork that would retain one is refused
// with *ForkFormatError before the destination exists (forkRefuseCSB3).
//
// from must exist (ErrEnvironmentMissing) and must not be owned by another
// scope (ErrOwnedElsewhere; a source the same scope owns is fine, and so is
// an unowned one). The write is create-only: a `to` that exists, or that
// appears between the read and the write, is ErrEnvironmentExists. The
// console's capture rules for `to` (no record references it) run under the
// app's record lock around this call.
func claimRawForkEnvironment(ctx context.Context, s release.Store, acct, app, from, to, scope string, strip []string) error {
	if !release.ValidAccount(acct) {
		return fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return fmt.Errorf("config: invalid app %q", app)
	}
	if !ValidEnvironmentName(from) {
		return fmt.Errorf("config: invalid environment name %q", from)
	}
	if !ValidEnvironmentName(to) {
		return fmt.Errorf("config: invalid environment name %q", to)
	}
	if scope == "" {
		return errors.New("config: a fork needs a scope")
	}
	src, _, found, err := getIfExistsAtETag(ctx, s, EnvironmentKey(acct, app, from))
	if err != nil {
		return err
	}
	if !found {
		return ErrEnvironmentMissing
	}
	if src.OwnerScope != "" && src.OwnerScope != scope {
		return ErrOwnedElsewhere
	}
	skip := make(map[string]bool, len(strip))
	for _, k := range strip {
		skip[k] = true
	}
	dst := &Manifest{App: app, Vars: make(map[string]Var, len(src.Vars)), OwnerScope: scope}
	for k, v := range src.Vars {
		if !skip[k] {
			dst.Vars[k] = v
		}
	}
	if fe := forkRefuseCSB3(dst.Vars); fe != nil {
		return fe
	}
	_, _, err = putManifestAt(ctx, s, EnvironmentKey(acct, app, to), app, dst, "")
	if errors.Is(err, release.ErrCASConflict) {
		return ErrEnvironmentExists
	}
	if err != nil {
		return err
	}
	touchLogged(ctx, s, acct, app)
	return nil
}

// forkRefuseCSB3 is a fork's pre-activation rule (PQ secrets spec decision
// 12): the new bundle may not retain a CSB3 envelope, because nothing
// writes CSB3 before the deployment activates it. It reads the vars the
// destination would get, after strip, so a stripped CSB3 var is no
// obstacle; it runs inside the app mutation that read the source, before
// the destination is written. Any var carrying a CSB3 envelope counts,
// whatever its kind: the rule is about what gets written. CSB2 and v1 vars
// pass, as before. Slice 2 replaces this with the destination placement's
// write rule.
func forkRefuseCSB3(vars map[string]Var) *ForkFormatError {
	var fe ForkFormatError
	for k, v := range vars {
		if EnvelopeVersionOf(v.Envelope) != EnvelopeCSB3 {
			continue
		}
		if ValidVarName(k) {
			fe.Vars = append(fe.Vars, k)
		} else {
			fe.Invalid++
		}
	}
	if len(fe.Vars) == 0 && fe.Invalid == 0 {
		return nil
	}
	sort.Strings(fe.Vars)
	return &fe
}

// SortedKeys is m's var names, sorted: what a caller that must report or
// compare a bundle's keys without its values reads.
func (m *Manifest) SortedKeys() []string {
	keys := make([]string, 0, len(m.Vars))
	for k := range m.Vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func ApplyEnvironmentOwned(ctx context.Context, s release.Store, acct, app, envName, scope string, sets map[string]Var, unsets []string) (claimResult0 int, claimResult1 error) {
	claimResult1 = release.WithAppMutation(ctx, s, acct, app, "appconfig.ApplyEnvironmentOwned", func(claimContext context.Context) error {
		claimResult0, claimResult1 = claimRawApplyEnvironmentOwned(claimContext, s, acct, app, envName, scope, sets, unsets)
		return claimResult1
	})
	return
}
func SetEnvironmentOwner(ctx context.Context, s release.Store, acct, app, envName, scope string, strip []string) (claimResult0 error) {
	claimResult0 = release.WithAppMutation(ctx, s, acct, app, "appconfig.SetEnvironmentOwner", func(claimContext context.Context) error {
		claimResult0 = claimRawSetEnvironmentOwner(claimContext, s, acct, app, envName, scope, strip)
		return claimResult0
	})
	return
}
func ForkEnvironment(ctx context.Context, s release.Store, acct, app, from, to, scope string, strip []string) (claimResult0 error) {
	claimResult0 = release.WithAppMutation(ctx, s, acct, app, "appconfig.ForkEnvironment", func(claimContext context.Context) error {
		claimResult0 = claimRawForkEnvironment(claimContext, s, acct, app, from, to, scope, strip)
		return claimResult0
	})
	return
}
func ApplyEnvironmentOwnedIf(ctx context.Context, s release.Store, acct, app, envName, scope, ifVersion string, sets map[string]Var, unsets []string) (claimResult0 Receipt, claimResult1 error) {
	claimResult1 = release.WithAppMutation(ctx, s, acct, app, "appconfig.ApplyEnvironmentOwnedIf", func(claimContext context.Context) error {
		claimResult0, claimResult1 = claimRawApplyEnvironmentOwnedIf(claimContext, s, acct, app, envName, scope, ifVersion, sets, unsets)
		return claimResult1
	})
	return
}
