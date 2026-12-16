package instancectl

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Binary-app jit (#405; spec docs/superpowers/specs/2026-12-15-binary-jit-
// design.md rev 5, "The invariant"). A binary release whose root-staged
// manifest declares jit runs its host's nested binary units (run,
// generation, sidecar, seed, cmd, tty) with MemoryDenyWriteExecute=no,
// through the same per-unit drop-in rootfs units use (JITDropInName). The
// boundary is the app: root grants jit only for the host's own app, as its
// registry row records it, only from what root itself staged, and only for
// a start that names that staged build.
//
// Every binary start, in this order:
//   - reads the host's owner once and registers it (claimHostOwner), and
//     uses that one owner for its staged-exe check, its manifest, its stamp
//     and its decision, so a host reassigned mid-start cannot pair two
//     owners; a different owner's start or egress restart on the host
//     meanwhile is refused (409) until the registration is released, when
//     the start returns;
//   - refuses a named staged exe root cannot vouch for as the owner's own
//     (refuseStagedExe), before it reads any manifest;
//   - decides jit (resolveBinaryJIT) from the validated exe's version
//     alone: a start on the live link never gets jit (rule 6);
//   - on a demo box refuses a jit release (refuseJIT);
//   - passes the unit through jitOwnerGate, which writes the owner-stamped
//     drop-in (JITDropInFor) or strictly removes it, and reloads systemd
//     when anything changed or a reload is owed, before systemctl start;
//   - after the start, still registered, checks the MemoryDenyWriteExecute
//     systemd started the unit with against the decision (binaryPlaced for
//     run, sidecar and generation; the single-property show for cmd and
//     tty; and for the seed, whose start blocks, before each submission and
//     in its result show). A disagreement or a failed reading owes the
//     reload and stops the unit before the refusal (decision 8).
//
// Egress's try-restart of a running unit passes the same gate through
// restartGate, which keeps a drop-in only when it is the current owner's
// stamp. TestBinaryUnitStartsPassTheJITOwnerGate holds every start site
// to the gate or a named exemption.

// jitOwner is a host's owner as root's registry row records it: the raw
// account and app HostApp returns. It is read once per start.
type jitOwner struct{ Acct, App string }

// eligible reports whether the owner can hold jit at all: whether a start
// may grant it and whether a drop-in stamped for it may be kept (the one
// eligibility check jitOwnerGate applies to wantJIT and wantKeep alike,
// and resolveBinaryJIT before it builds any path). The app must be a valid
// app name (release.ValidApp, which holds no "/"), and the account the
// registry holds must be one stampAccount accepts. Both values are then
// free of the stamp's separator, so the owner line JITDropInFor writes
// names exactly one (account, app) pair (Astra branch review R3 P1-3): two
// registry rows whose raw values merely concatenate to the same text can
// never share a stamp. An owner that is not eligible never gets jit, and
// any drop-in its units hold is removed (decision 4).
func (o jitOwner) eligible() bool {
	return release.ValidApp(o.App) && stampAccount(o.Acct)
}

// stampAccount reports whether a registry account may be stamped: a valid
// account sqid, or a legacy account name (the migration's "ops" or
// "paul@keymail.dev", which RouteAccount maps to ops, a mapping kept
// here), or none. A legacy name must hold no "/" (the stamp's separator)
// and no control character (a line break would end the owner line).
func stampAccount(acct string) bool {
	if release.ValidAccount(acct) {
		return true
	}
	return !strings.ContainsFunc(acct, func(r rune) bool { return r == '/' || r < 0x20 || r == 0x7f })
}

// JITDropInFor is a binary unit's jit drop-in for owner o: the R11 body
// (JITDropIn) and a line naming the account and app it was written for.
// The bytes are constant per owner, so a rewrite for the same owner
// changes nothing (writeDropInIfChanged) and costs no reload.
func JITDropInFor(o jitOwner) string {
	return JITDropIn + "# owner " + o.Acct + "/" + o.App + "\n"
}

// errNoRegistryView is a service with no HostApp: it cannot know any
// host's owner.
var errNoRegistryView = errors.New("this service has no registry view")

// hostOwner reads host's owner from the registry. A host with no row, or
// a row with no app, is an error: such a start never gets jit, and a start
// naming a staged exe is refused. A start reads it only through
// claimHostOwner (TestBinaryUnitStartsPassTheJITOwnerGate).
func (s *Server) hostOwner(host string) (jitOwner, error) {
	if s.HostApp == nil {
		return jitOwner{}, errNoRegistryView
	}
	acct, app, err := s.HostApp(host)
	if err != nil || app == "" {
		return jitOwner{}, fmt.Errorf("%s has no app on this box (%v)", host, err)
	}
	return jitOwner{Acct: acct, App: app}, nil
}

// hostClaim is one instance's owner registrations (P1-1 ruling, option
// 1): the starts and egress restarts in flight on the instance, all for
// one owner. It is keyed by instance ID (provision.InstanceID), never by
// host name, because the units, the slice and the drop-ins are: an egress
// restart of a slice whose host it cannot name (a hashed id after a
// restart) and a start of the host that id belongs to always meet here
// (Paul's ruling on Astra's re-review, P1-1).
type hostClaim struct {
	// mu makes the owner read and the registration one step.
	mu      sync.Mutex
	owner   jitOwner // under mu: the owner registered while n > 0
	unknown bool     // under mu: the registered owner is unknown (an unnamed slice's restart)
	n       int      // under mu: registrations held
	refs    int      // under Server.hostClaimsMu: goroutines holding this hostClaim
}

// ownerConflictError refuses a start or an egress restart while a
// different owner's start or restart is in flight on the same instance.
// Its text names neither owner (it reaches the activator, and from there
// a member); the service's log does.
type ownerConflictError struct{ name string }

func (e *ownerConflictError) Error() string {
	return e.name + " has a start or restart in flight for another owner; retry once it ends"
}

// claimHostOwner reads host's owner (hostOwner) and registers it under
// host's instance ID, as one step under that instance's mutex, for a start
// or a named egress restart. When a different owner (the unknown owner of
// an unnamed slice's restart included) holds registrations on the instance
// it registers nothing and returns an *ownerConflictError, which a start
// answers with 409 and egress keeps due. Otherwise the owner (the zero
// owner when the read failed, oerr saying why) is registered beside any
// others of the same owner (same-owner starts run concurrently), and
// release, which is safe to call more than once, ends the registration. A
// start defers release, so it runs on every path out of the handler, after
// systemctl start.
func (s *Server) claimHostOwner(host string) (o jitOwner, oerr error, release func(), err error) {
	return s.claimOwner(provision.InstanceID(host), host, func() (jitOwner, error) { return s.hostOwner(host) })
}

// claimUnknownOwner registers the unknown owner under instance ID iid: an
// egress restart of a slice no host is known for, whose owner nobody can
// read. It conflicts with any named owner's registration, either way
// round, and with none of its own kind.
func (s *Server) claimUnknownOwner(iid string) (release func(), err error) {
	_, _, release, err = s.claimOwner(iid, iid, nil)
	return release, err
}

// claimOwner is the one registration step: under iid's mutex it reads the
// owner (read; nil is the unknown owner) and registers it, or refuses when
// a different owner is registered. name is for the refusal and the log.
func (s *Server) claimOwner(iid, name string, read func() (jitOwner, error)) (o jitOwner, oerr error, release func(), err error) {
	c := s.acquireHostClaim(iid)
	c.mu.Lock()
	unknown := read == nil
	if !unknown {
		o, oerr = read()
	}
	if c.n > 0 && (c.unknown != unknown || c.owner != o) {
		held, heldUnknown := c.owner, c.unknown
		c.mu.Unlock()
		s.dropHostClaim(iid, c)
		s.logf("instance-control: %s: refused for %s: a start or restart for %s is in flight", name, ownerText(o, unknown), ownerText(held, heldUnknown))
		return jitOwner{}, nil, func() {}, &ownerConflictError{name: name}
	}
	c.owner, c.unknown = o, unknown
	c.n++
	c.mu.Unlock()
	var once sync.Once
	return o, oerr, func() {
		once.Do(func() {
			c.mu.Lock()
			c.n--
			c.mu.Unlock()
			s.dropHostClaim(iid, c)
		})
	}, nil
}

// ownerText names an owner for the service's log.
func ownerText(o jitOwner, unknown bool) string {
	if unknown {
		return "an unknown owner (an unnamed slice's restart)"
	}
	return o.Acct + "/" + o.App
}

// acquireHostClaim returns iid's hostClaim, made on first use, and counts
// the caller as holding it until dropHostClaim.
func (s *Server) acquireHostClaim(iid string) *hostClaim {
	s.hostClaimsMu.Lock()
	defer s.hostClaimsMu.Unlock()
	if s.hostClaims == nil {
		s.hostClaims = map[string]*hostClaim{}
	}
	c := s.hostClaims[iid]
	if c == nil {
		c = &hostClaim{}
		s.hostClaims[iid] = c
	}
	c.refs++
	return c
}

// dropHostClaim ends a caller's hold on c; the last one out forgets it, so
// an instance with nothing in flight costs no memory.
func (s *Server) dropHostClaim(iid string, c *hostClaim) {
	s.hostClaimsMu.Lock()
	defer s.hostClaimsMu.Unlock()
	c.refs--
	if c.refs == 0 && s.hostClaims[iid] == c {
		delete(s.hostClaims, iid)
	}
}

// sliceInstanceID is the instance ID a host slice (or a capped worker's
// slice, through its copy's) is named by.
func sliceInstanceID(slice string) (string, bool) {
	esc, ok := strings.CutPrefix(CopySliceOf(slice), hostSlicePrefix)
	if !ok {
		return "", false
	}
	if esc, ok = strings.CutSuffix(esc, ".slice"); !ok {
		return "", false
	}
	iid, ok := Unescape(esc)
	return iid, ok && iid != ""
}

// resolveBinaryJIT decides whether a binary start for owner o gets jit,
// and the version it decided from ("" when it accepted none). Only a start
// that names a staged executable (x.Path set) can get jit (spec rule 6,
// Paul's rev 5): the version is x.Version once x.Path is exactly the
// owner's VersionPath for it, and the caller has already refused the start
// unless validateStagedExeFor proved that path and the attempt's digest
// (refuseStagedExe runs first, so no manifest is read for an exe root
// would refuse). A start on the live link never gets jit and reads nothing
// here: an adoption can repoint the link between this decision and the
// unit's bind, so the link cannot vouch for whose build the unit runs. jit
// is the staged manifest's, and false for everything else: no owner, no
// exe, or a missing, unreadable or rootfs-kind manifest (an unreadable one
// is logged).
//
// The manifest path is built from registry values, so the app must be a
// valid app name before it is built (Astra task review P1-3): an app
// holding a path component could otherwise point root's manifest read
// outside the version store. The account needs no check of its own:
// RouteAccount maps anything that is not a valid account to ops (the
// legacy mapping), so the account a path is built with is always valid.
func (s *Server) resolveBinaryJIT(o jitOwner, host string, x StagedExe) (version string, jit bool) {
	if s.OptDir == "" || x.Path == "" || !o.eligible() {
		return "", false
	}
	acct := release.RouteAccount(registry.Route{Account: o.Acct})
	if !release.ValidVersion(x.Version) || x.Path != release.VersionPath(s.OptDir, acct, x.Version, o.App) {
		return "", false
	}
	read := s.readStagedManifest
	if read == nil {
		read = release.ReadStagedManifest
	}
	m, err := read(s.OptDir, acct, x.Version, o.App)
	if err != nil {
		s.logf("instance-control: %s: jit: %s's staged manifest of %s: %v; starting without jit", host, o.App, x.Version, err)
		return x.Version, false
	}
	if m == nil || m.Kind == release.KindRootfs {
		return x.Version, false
	}
	return x.Version, m.JIT
}

// refuseJIT answers 403 demo.ErrPolicy for a jit release on a demo box
// (decision 7), before any layout and before gVisor preparation, and
// reports whether it did. Anonymous demo code always keeps
// MemoryDenyWriteExecute=yes.
func (s *Server) refuseJIT(w http.ResponseWriter, host, unit string, jit bool) bool {
	if !jit || !s.DemoBox {
		return false
	}
	s.logf("instance-control: %s: not starting %s: its release declares jit, which a demo box never runs", host, unit)
	http.Error(w, demo.ErrPolicy.Error(), http.StatusForbidden)
	return true
}

// jitWant is what jitOwnerGate makes of a unit's drop-in.
type jitWant int

const (
	// wantNone removes the drop-in: a start without jit.
	wantNone jitWant = iota
	// wantJIT writes the owner's stamped drop-in: a start with jit.
	wantJIT
	// wantKeep keeps the drop-in only when its bytes are exactly the
	// owner's stamp, and removes anything else (another owner's, an
	// unstamped one, one that cannot be read): an egress restart.
	wantKeep
)

// wantOf is a start's decision as the gate takes it.
func wantOf(jit bool) jitWant {
	if jit {
		return wantJIT
	}
	return wantNone
}

// binaryJITUnit reports whether unit is a binary instance unit this gate
// owns the jit drop-in of: a run, sidecar, seed, cmd or tty unit of the
// binary templates, or a binary generation. Rootfs units, workers, gVisor
// units and probes are not.
func binaryJITUnit(unit string) bool {
	if unit == "" || strings.ContainsAny(unit, "/\x00") || IsRootfsUnit(unit) {
		return false
	}
	if _, _, ok := ParseGenUnitName(unit); ok {
		return true
	}
	role, _, ok := ParseUnitName(unit)
	if !ok {
		return false
	}
	switch role {
	case RoleRun, RoleSidecar, RoleSeed, RoleCmd, RoleTTY:
		return true
	}
	return false
}

// jitOwnerGate is the one place that writes or removes a binary unit's jit
// drop-in before systemd (re)starts the unit (rule 4, decision 4):
//   - wantJIT writes JITDropInFor(o); an owner that is not eligible gets
//     wantNone instead;
//   - wantNone removes the drop-in;
//   - wantKeep keeps it only when its bytes are exactly JITDropInFor(o).
//
// Removal is strict (clearBinaryJITDropIn): anything but absence is an
// error. A unit that is not a binary instance unit (a gVisor run unit) has
// no drop-in of this gate's: wanting jit on one is an error, anything else
// does nothing, so a start path calls the gate unconditionally. It then
// reloads systemd when a file changed, a reload is owed (jitReloadOwed),
// or stale is set (the caller saw systemd hold the unit
// loaded from other files), and reports whether it reloaded. A reload
// that fails after a change leaves the reload owed. The caller refuses
// the start on any error.
func (s *Server) jitOwnerGate(ctx context.Context, host, unit string, o jitOwner, want jitWant, stale bool) (reloaded bool, err error) {
	if s.jitGateHook != nil {
		s.jitGateHook(host, unit)
	}
	if !binaryJITUnit(unit) {
		if want == wantJIT {
			return false, fmt.Errorf("jit drop-in: %s is not a binary instance unit", unit)
		}
		return false, nil
	}
	if want != wantNone && !o.eligible() {
		want = wantNone
	}
	var changed bool
	switch want {
	case wantJIT:
		if s.DropInDir == "" {
			return false, errors.New("jit drop-in: this service has no drop-in directory")
		}
		if changed, err = s.writeDropInIfChanged(unit, JITDropInName, JITDropInFor(o)); err != nil {
			return false, fmt.Errorf("jit drop-in: %w", err)
		}
	case wantKeep:
		// Kept only when it reads as exactly the owner's stamp. Anything
		// else goes, a failed read included: a dangling symlink reads as
		// absent but is an entry (Astra task review P2-6), and the strict
		// remover already treats a genuinely absent entry as no change.
		if s.DropInDir == "" {
			break
		}
		if cur, rerr := os.ReadFile(filepath.Join(s.DropInDir, unit+".d", JITDropInName)); rerr != nil || string(cur) != JITDropInFor(o) {
			if changed, err = s.clearBinaryJITDropIn(unit); err != nil {
				return false, err
			}
		}
	default:
		if changed, err = s.clearBinaryJITDropIn(unit); err != nil {
			return false, err
		}
	}
	if !changed && !stale && !s.jitReloadOwed() {
		return false, nil
	}
	if err := s.jitDaemonReload(ctx); err != nil {
		if changed {
			s.markJITReloadOwed()
		}
		return false, err
	}
	if changed && want == wantJIT {
		s.logf("instance-control: %s: %s: jit drop-in written for %s/%s", host, unit, o.Acct, o.App)
	} else if changed {
		s.logf("instance-control: %s: %s: jit drop-in removed", host, unit)
	}
	return true, nil
}

// clearBinaryJITDropIn removes a binary unit's jit drop-in, strictly:
// absence is no error, anything else that keeps the file is. It refuses a
// unit that is not a binary instance unit (a rootfs unit's drop-in goes
// only through the rootfs proof, removeJITDropIn). The removal owes the
// reload from before the file goes (beginJITRemoval), so systemd, which
// may hold the unit loaded with MemoryDenyWriteExecute=no, is reloaded
// before the next start or egress restart, whichever sees the file gone.
func (s *Server) clearBinaryJITDropIn(unit string) (removed bool, err error) {
	if !binaryJITUnit(unit) {
		return false, fmt.Errorf("jit drop-in: %s is not a binary instance unit", unit)
	}
	if s.DropInDir == "" {
		return false, nil
	}
	end := s.beginJITRemoval(unit)
	defer func() { end(removed) }()
	err = os.Remove(filepath.Join(s.DropInDir, unit+".d", JITDropInName))
	s.jitRemoved(unit)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("jit drop-in: %w", err)
	}
	return true, nil
}

// restartGate is egress's gate before a try-restart of a running unit
// (decision 5, EgressAsserter.RestartGate). For a binary unit it registers
// the host's owner, read fresh (claimHostOwner), and keeps the unit's
// drop-in only when it is that owner's stamp, removing anything else and
// reloading first. The registration is held through the try-restart:
// egress calls release once it returns (P1-1 ruling, condition 2), so no
// other owner's start can rewrite the drop-in in between. While a
// different owner's start is in flight it refuses (*ownerConflictError),
// and egress keeps the revoke due.
//
// The registration is keyed by the slice's own instance ID. A named host
// (whose instance ID must be the slice's) registers its owner as read; a
// slice no host is known for (host "", a hashed id after a restart)
// registers the unknown owner, which conflicts with any start of the
// instance's host, so either side is refused (Paul's ruling on Astra's
// re-review, P1-1).
//
// Past the registration it is a no-op when the unit has no drop-in and no
// reload is owed (jitReloadOwed, which a restarted control service owes
// until its first reload: an earlier service's removal may have failed to
// reload before it exited, and the revoke it left due is retried here;
// Astra task review P1-2). A removal owes its reload from before its file
// goes (beginJITRemoval), so a file this check finds gone is never one
// whose debt is still unrecorded (Astra branch review R3 P1-1). A unit that is not a binary instance unit gets
// neither registration nor gate. A host with no owner (an unnamed slice's,
// a retired row) keeps nothing. On an error nothing is held and the
// restart must not run.
func (s *Server) restartGate(ctx context.Context, host, slice, unit string) (release func(), err error) {
	if !binaryJITUnit(unit) || s.DropInDir == "" {
		return func() {}, nil
	}
	iid, ok := sliceInstanceID(slice)
	if !ok {
		return func() {}, fmt.Errorf("jit drop-in: %s names no instance", slice)
	}
	var o jitOwner
	if host == "" {
		release, err = s.claimUnknownOwner(iid)
	} else if provision.InstanceID(host) != iid {
		return func() {}, fmt.Errorf("jit drop-in: %s is not %s's slice", slice, host)
	} else {
		o, _, release, err = s.claimHostOwner(host)
	}
	if err != nil {
		return func() {}, err
	}
	if _, err := os.Lstat(filepath.Join(s.DropInDir, unit+".d", JITDropInName)); errors.Is(err, os.ErrNotExist) && !s.jitReloadOwed() {
		return release, nil
	}
	if _, err := s.jitOwnerGate(ctx, host, unit, o, wantKeep, false); err != nil {
		release()
		return func() {}, err
	}
	return release, nil
}

// mdweFor is the MemoryDenyWriteExecute systemd shows for a unit started
// with jit, or without it.
func mdweFor(jit bool) string {
	if jit {
		return "no"
	}
	return "yes"
}

// binaryPostStartShow is the show after a binary run, sidecar or
// generation start: the invocation the start answers with, and the
// MemoryDenyWriteExecute systemd actually started the unit with.
const binaryPostStartShow = "show -p InvocationID,MemoryDenyWriteExecute"

// checkMDWE is the check every post-start (and the seed's pre-start)
// reading makes: got, the MemoryDenyWriteExecute systemd shows for unit,
// must be no when the start decided jit and yes otherwise. Anything else,
// an empty reading included, is the refusal rootfsPlaced has always
// answered with.
func checkMDWE(unit, got string, jit bool) error {
	if got != mdweFor(jit) {
		return fmt.Errorf("not serving %s: MemoryDenyWriteExecute is %q, the release's jit is %v", unit, got, jit)
	}
	return nil
}

// binaryPlaced is the post-start check of a binary run, sidecar or
// generation start (#405 decision 8): one show (binaryPostStartShow), whose
// MemoryDenyWriteExecute must match the start's decision. On a failed show
// or a mismatch it marks the reload owed (the loaded configuration was not
// the one the files and the gate settled, or nobody can tell) and then
// calls abandon with the reason, which stops the unit and answers: for a
// standing unit, abandonUnit with no files to remove, so its drop-in stays
// for the next start's gate; for a generation, abandonGen, whose proven
// kill takes the generation's files, the drop-in included, and whose
// unproven one keeps them. ok is false when abandon answered.
func (s *Server) binaryPlaced(ctx context.Context, w http.ResponseWriter, host, unit string, jit bool, abandon func(msg string)) (inv string, ok bool) {
	out, err := s.Systemctl(ctx, "show", "-p", strings.TrimPrefix(binaryPostStartShow, "show -p "), unit)
	if err != nil {
		s.markJITReloadOwed()
		abandon("show: " + err.Error())
		return "", false
	}
	m := parseShow(out)
	if err := checkMDWE(unit, m["MemoryDenyWriteExecute"], jit); err != nil {
		s.markJITReloadOwed()
		s.logf("instance-control: %s: %v; stopping it", host, err)
		abandon(err.Error())
		return "", false
	}
	return m["InvocationID"], true
}

// jitNote is a binary start line's mark for a unit started with jit.
func jitNote(jit bool) string {
	if jit {
		return " jit"
	}
	return ""
}

// fromVersion is a binary start line's "from <version>" part: the version
// the start decided jit from, or nothing when it accepted none (no owner,
// a start on the live link).
func fromVersion(version string) string {
	if version == "" {
		return ""
	}
	return " from " + version
}
