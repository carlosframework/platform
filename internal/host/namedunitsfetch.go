// Root's named-units step (spec 2026-11-19-named-units-from-parameters,
// "What root does each pass"): read this box's declaration parameter,
// gate it the way both readers of the file would, and install it under
// the config-sync flock, unless the release path may still compare the
// current file's identity. The step never touches the file when the
// parameter is absent, a read fails, the value is refused or the bytes are
// equal. Its outcome is a status record the agent reports; nothing reads
// the record as authority.
package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/namedunits"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootstate"
	"github.com/carlosframework/platform/internal/status"
)

// namedUnitsStatusDir is the public root store the step's record lands in
// (status.json), the /var/lib/carlos-swap-status convention: root-owned,
// world-readable, replaced atomically.
const namedUnitsStatusDir = "/var/lib/carlos-named-units"

// namedUnitsReadTimeout bounds opening the parameter store and the one
// GetParameter, so an unreachable SSM costs a pass at most this.
const namedUnitsReadTimeout = 10 * time.Second

// The step's outcomes, as the record and the journal spell them.
const (
	namedUnitsInstalled  = "installed"
	namedUnitsUnchanged  = "unchanged"
	namedUnitsNotFound   = "not-found"
	namedUnitsUnreadable = "unreadable"
	namedUnitsInvalid    = "invalid"
	namedUnitsHeld       = "held"
	namedUnitsSkipped    = "skipped"
	// namedUnitsFailed: the config-sync lock could not be taken, or the
	// value passed every gate and the hold and the write itself failed (a
	// full disk, say). Not in the spec's list, which has no word for it.
	namedUnitsFailed = "failed"
)

// namedUnitsFetch is the step with every effect injected; production
// wiring is productionNamedUnitsFetch.
type namedUnitsFetch struct {
	skip     func() string // non-empty: skip, with this reason, before any network call
	identity func(ctx context.Context) (iid, region string, err error)
	open     func(ctx context.Context, region string) (hostenv.NamedUnitsStore, error)
	lock     func() (func(), error)
	dst      string
	// openDst opens dst for reading: rootstate.OpenTrustedFile in
	// production, the reader the release path uses for the same file.
	openDst func(path string) (*os.File, error)
	// inUse is declarationBindingInUse, bound to the box's stores.
	inUse func(host string) (bool, error)
	// guardHost is consoleGuardHost(release.OptDir()); an error refuses
	// the value (invalid). unguarded, when set, is the record's Reason for
	// a value installed or unchanged on a box that can hold no guard.
	guardHost func() (host string, ok bool, unguarded string, err error)
	now       func() time.Time
}

// run is one pass of the step. It never writes the status record; its
// caller does, so a later stage can add the pass's delivery outcomes.
func (f namedUnitsFetch) run(ctx context.Context) status.NamedUnitsStatus {
	st := status.NamedUnitsStatus{At: f.now().UTC()}
	if reason := f.skip(); reason != "" {
		return f.settle(st, namedUnitsSkipped, reason)
	}
	iid, region, err := f.identity(ctx)
	if err == nil && (iid == "" || region == "") {
		err = errors.New("the identity document has no instance ID or region")
	}
	if err != nil {
		return f.settle(st, namedUnitsSkipped, fmt.Sprintf("no EC2 identity: %v", err))
	}
	st.InstanceID, st.Region = iid, region
	param, err := hostenv.NamedUnitsParameter(iid)
	if err != nil {
		return f.settle(st, namedUnitsSkipped, err.Error())
	}
	st.Parameter = param

	raw, version, err := f.read(ctx, region, iid)
	if errors.Is(err, hostenv.ErrNoParameter) {
		return f.settle(st, namedUnitsNotFound, "")
	}
	if err != nil {
		return f.settle(st, namedUnitsUnreadable, err.Error())
	}
	st.Version = version
	if err := validateForInstall(raw); err != nil {
		return f.settle(st, namedUnitsInvalid, err.Error())
	}
	entries, err := namedunits.Decode(raw)
	if err != nil {
		return f.settle(st, namedUnitsInvalid, err.Error())
	}

	unlock, err := f.lock()
	if err != nil {
		return f.settle(st, namedUnitsFailed, fmt.Sprintf("config-sync lock: %v", err))
	}
	defer unlock()
	return f.installLocked(st, raw, entries)
}

// read opens the store and gets the parameter within namedUnitsReadTimeout.
func (f namedUnitsFetch) read(ctx context.Context, region, iid string) ([]byte, int64, error) {
	ctx, cancel := context.WithTimeout(ctx, namedUnitsReadTimeout)
	defer cancel()
	store, err := f.open(ctx, region)
	if err != nil {
		return nil, 0, err
	}
	return store.Get(ctx, iid)
}

// installLocked is the half of the step that runs under the config-sync
// flock: the box's guard rule (its read under the same lock as the write),
// the current file, the hold, and the write.
func (f namedUnitsFetch) installLocked(st status.NamedUnitsStatus, raw []byte, entries []namedunits.Entry) status.NamedUnitsStatus {
	guarded, armed, unguarded, err := f.guardHost()
	if err != nil {
		return f.settle(st, namedUnitsInvalid, fmt.Sprintf("console guard marker: %v", err))
	}
	// Held, failed and invalid outcomes set their own Reason over this.
	st.Reason = unguarded
	if err := checkGuardRule(entries, guarded, armed); err != nil {
		return f.settle(st, namedUnitsInvalid, err.Error())
	}
	// A current file root can't read safely is held, not replaced: root
	// can't tell which hosts' bindings it is part of.
	current, exists, err := f.readDst()
	if err != nil {
		st.Outcome, st.Reason = namedUnitsHeld, fmt.Sprintf("cannot read the installed file %s: %v", f.dst, err)
		return st
	}
	if exists && bytes.Equal(current, raw) {
		st.Outcome, st.Digest = namedUnitsUnchanged, namedUnitsDigest(current)
		return st
	}
	// The hosts whose binding the file's identity may be part of: every
	// host the current file names, and the guarded console host even when
	// no file names it, since the release path synthesises its entry and
	// binds the file's identity all the same (proofnamed.go). A current
	// file the release path can't decode binds nothing.
	var affected []string
	if exists {
		if prior, err := namedunits.Decode(current); err == nil {
			affected = namedunits.Hosts(prior)
		}
	}
	if armed && !slices.Contains(affected, guarded) {
		affected = append(affected, guarded)
	}
	for _, host := range affected {
		inUse, err := f.inUse(host)
		if err != nil {
			st.Outcome, st.Reason = namedUnitsHeld, fmt.Sprintf("cannot tell whether a recorded rollback of %s needs the current declarations: %v", host, err)
		} else if inUse {
			st.Outcome, st.Reason = namedUnitsHeld, fmt.Sprintf("a recorded rollback of %s needs the current declarations", host)
		} else {
			continue
		}
		if exists {
			st.Digest = namedUnitsDigest(current)
		}
		return st
	}
	if err := installNamedUnitsLocked(f.dst, raw); err != nil {
		return f.settle(st, namedUnitsFailed, err.Error())
	}
	st.Outcome, st.Digest = namedUnitsInstalled, namedUnitsDigest(raw)
	return st
}

// settle sets the outcome and the digest of the file as it stands, read
// best-effort: the record only reports.
func (f namedUnitsFetch) settle(st status.NamedUnitsStatus, outcome, reason string) status.NamedUnitsStatus {
	st.Outcome, st.Reason = outcome, reason
	if raw, exists, err := f.readDst(); err == nil && exists {
		st.Digest = namedUnitsDigest(raw)
	}
	return st
}

// readDst is the current file through openDst, capped as the release path
// caps it. Absent is (nil, false, nil).
func (f namedUnitsFetch) readDst() ([]byte, bool, error) {
	file, err := f.openDst(f.dst)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, rootstate.MaxRecord+1))
	if err != nil {
		return nil, false, err
	}
	if len(raw) > rootstate.MaxRecord {
		return nil, false, os.ErrPermission
	}
	return raw, true, nil
}

func namedUnitsDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// productionNamedUnitsFetch is the step as root runs it.
func productionNamedUnitsFetch() namedUnitsFetch {
	return namedUnitsFetch{
		skip: func() string { return namedUnitsSkipReason("/etc", os.Getenv) },
		identity: func(context.Context) (string, string, error) {
			iid, _, region, err := readIdentity(haIMDSClient, imdsBase)
			return iid, region, err
		},
		open:    hostenv.OpenNamedUnitsStore,
		lock:    func() (func(), error) { return lockConfigSync(appconfig.DefaultEnvDir + "/.sync") },
		dst:     appconfig.DefaultNamedUnitsPath,
		openDst: rootstate.OpenTrustedFile,
		inUse: func(host string) (bool, error) {
			return productionDeclarationBindingInUse(host, time.Now())
		},
		guardHost: func() (string, bool, string, error) { return consoleGuardHost(release.OptDir()) },
		now:       time.Now,
	}
}

// namedUnitsSkipReason: boxes that can't take a per-box declaration skip
// the step without a network call, rather than fail every pass with
// AccessDenied. A group-launched box has /etc/carlos/group.json; a managed
// fleet box's identity resolves. A box whose CARLOS_FLEET is set but
// invalid is not skipped: it reads as usual, and what the read meets shows
// in the record rather than a skip that hides the misconfiguration.
func namedUnitsSkipReason(etc string, getenv func(string) string) string {
	if groupMarkerPresent(etc) {
		return "a group-launched box takes no per-box declaration"
	}
	if _, err := resolveFleetIdentity(getenv); err == nil {
		return "a managed-fleet box takes no per-box declaration"
	}
	return ""
}

// productionDeclarationBindingInUse opens the restart journal and the root
// history read-only, as their owners lay them out (rootRestartState;
// release.RootHistoryDir, as openRootHistory opens it but without
// creating it). A store that doesn't exist holds nothing.
func productionDeclarationBindingInUse(host string, now time.Time) (bool, error) {
	attempts, err := rootstate.Open(rootRestartState, false, false)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer attempts.Close()
	var history *release.RootHistory
	s, err := rootstate.Open(release.RootHistoryDir, false, false)
	switch {
	case err == nil:
		defer s.Close()
		history = &release.RootHistory{Store: s}
	case !errors.Is(err, os.ErrNotExist):
		return false, err
	}
	return declarationBindingInUse(attempts, history, host, now)
}

// adoptNamedUnitsStep is the step runAdoptUnderRootRelease runs; a
// variable so a test can drive the real pass with the step injected.
var adoptNamedUnitsStep = func(ctx context.Context) status.NamedUnitsStatus {
	return productionNamedUnitsFetch().run(ctx)
}

// runNamedUnitsStep is the named-units step as runAdoptUnderRootRelease
// runs it: the step, its journal line, then its record written, before the
// pass goes on. It returns the record, which config sync completes.
func runNamedUnitsStep(ctx context.Context) status.NamedUnitsStatus {
	st := adoptNamedUnitsStep(ctx)
	log.Print(namedUnitsLogLine(st))
	if err := writeNamedUnitsStatus(st); err != nil {
		log.Printf("adopt: named-units status: %v", err)
	}
	return st
}

// writeNamedUnitsStatus replaces status.json in namedUnitsStatusDir.
func writeNamedUnitsStatus(st status.NamedUnitsStatus) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	s, err := rootstate.Open(namedUnitsStatusDir, true, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.Write("status.json", raw)
}

// adoptConfigSync is runAdoptUnderRootRelease's config sync (inert until
// the box holds CARLOS_SECRETS_KEY, read with the KEM key through getenv)
// and the record's second write: ops gets an Outcome that appends each
// declared unit's state to st.Units, and once sync returns st is written
// again, the fetch outcome with the units beside it. Without a usable
// CARLOS_SECRETS_KEY nothing syncs and nothing is written; the step's own
// record stands. Never fatal.
func adoptConfigSync(getenv func(string) string, st status.NamedUnitsStatus, ops *appconfig.UnitOps, sync func(keys appconfig.Keys, ops *appconfig.UnitOps) error, write func(status.NamedUnitsStatus) error) {
	keys, err := appconfig.LoadKeys(getenv)
	if err != nil {
		log.Printf("adopt: config sync disabled: %v", err)
		return
	}
	if problem := keys.KEMProblem(); problem != nil {
		log.Printf("adopt: config sync: %v", problem)
	}
	if keys.P256() == nil {
		return
	}
	st.Units = nil
	ops.Outcome = func(host, unit, state, reason string) {
		st.Units = append(st.Units, status.NamedUnitDelivery{Host: host, Unit: unit, State: state, Reason: reason})
	}
	if err := sync(keys, ops); err != nil {
		log.Printf("adopt: config sync: %v", err)
	}
	if err := write(st); err != nil {
		log.Printf("adopt: named-units status: %v", err)
	}
}

// namedUnitsLogLine is the step's one journal line per pass.
func namedUnitsLogLine(st status.NamedUnitsStatus) string {
	switch st.Outcome {
	case namedUnitsUnreadable:
		if st.Parameter != "" {
			return fmt.Sprintf("named-units: parameter %s unreadable: %s; the installed declarations stand", st.Parameter, st.Reason)
		}
		return fmt.Sprintf("named-units: unreadable: %s; the installed declarations stand", st.Reason)
	case namedUnitsInstalled:
		return fmt.Sprintf("named-units: installed %s version %d from %s (sha256 %s)", appconfig.DefaultNamedUnitsPath, st.Version, st.Parameter, st.Digest) + reasonSuffix(st.Reason)
	case namedUnitsNotFound:
		return fmt.Sprintf("named-units: no parameter %s; the installed declarations stand", st.Parameter)
	case namedUnitsUnchanged:
		return fmt.Sprintf("named-units: %s version %d unchanged", st.Parameter, st.Version) + reasonSuffix(st.Reason)
	default:
		if st.Parameter != "" {
			return fmt.Sprintf("named-units: %s version %d %s: %s", st.Parameter, st.Version, st.Outcome, st.Reason)
		}
		return fmt.Sprintf("named-units: %s: %s", st.Outcome, st.Reason)
	}
}

// reasonSuffix is an installed or unchanged line's note (the unguarded
// reason), "" when there is none.
func reasonSuffix(reason string) string {
	if reason == "" {
		return ""
	}
	return "; " + reason
}
