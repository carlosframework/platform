package host

// Root's pre-claim egress source (#328, spec §4.3 "before claims"): the
// agent converges each app's signed policy into its instance rows'
// egress_allow and policy_expires_at columns (plan 1), and root reads
// those columns from the registry, read-only, to assert each host slice's
// IPAddressAllow. This adds no trust the agent does not already hold: the
// same registry decides which build a nested generation runs
// (instanceRegistryHostApp). One extra rail: a box where a process may run
// as the agent's user, and so may be able to write registry.db, gets no
// allow at all. The rail decides from what root can trust (railEvidence:
// systemd's unit table, the agent's cgroup subtree, the registry's
// permissions), since a flat tenant can rewrite the rows (final review F2),
// and the rows (boxWhollyNested) can only refuse further.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/systemd"
)

// boxWhollyNested: no row is a sidecar member (IsSidecar, Kind "sidecar":
// outside the layout pass and run flat, spec §4.3 rev 8), and every
// activator.ActivatorManaged row classifies LayoutNested under Classify with
// the layout journal; reason names the first row that fails.
//
// The rail is for one thing (plan 2 ruling on Task 5): a process running
// as the agent's user may be able to write registry.db, the file this
// source trusts. The rows are that file's own records, which such a
// process can rewrite, so this check can only refuse; what decides is
// root's own evidence (railEvidence, final review F2), which the source
// asks after the rows pass. A row counts against the box when it is
//   - a sidecar member (it runs flat, as the agent's user);
//   - an activator-managed exec child that is not nested (flat, fenced,
//     foreign or conflict: the activator spawns it as the agent's user);
//   - backed by a named systemd unit (Route.Unit) that unitAsAgent says
//     runs as the agent's user, or whose user it cannot read; or
//   - a forward row that is not InertForward (fleet public routes spec
//     §4.15); or
//   - a kind or backing this code does not know (fail closed, ruling C14).
//
// Rows with no local process of the agent's user do not count: carlos-app@
// unit tenants (DynamicUser), tunnel-served, addr-only, unflagged socket
// rows run by another supervisor, static rows, service rows (each still
// subject to the named-unit check), and an inert forward row, which the hub
// serves only over a fleet tunnel. A forward row skips only itself. A rootfs app's row is an
// ordinary managed nested row; this check never reads Route.Runtime.
func boxWhollyNested(rows []registry.Route, dataDir string, unitAsAgent func(unit string) (bool, error)) (ok bool, reason string) {
	in := activator.LayoutInputs{
		DataDir: dataDir,
		Journal: func(host string) bool { return layout.JournalPresent(dataDir, host) },
	}
	for _, rt := range rows {
		// The registry is the agent's file and does not validate Host, and
		// Classify's journal check builds <dataDir>/layout/<host>.json from
		// it: a host that is not a host name is refused first, with no
		// filesystem access, and the reason names neither it nor a path
		// built from it (census hardening).
		if !provision.ValidHostShape(rt.Host) {
			return false, "a row's host is not a valid host name"
		}
		if rt.IsSidecar() {
			return false, rt.Host + " is a sidecar member, which runs flat"
		}
		if rt.Unit != "" {
			asAgent, err := unitAsAgent(rt.Unit)
			if err != nil {
				return false, fmt.Sprintf("%s runs as %s, whose user could not be read: %v", rt.Host, rt.Unit, err)
			}
			if asAgent {
				return false, fmt.Sprintf("%s runs as %s, which runs as the agent's user", rt.Host, rt.Unit)
			}
		}
		switch {
		case rt.Backing != "" && rt.Backing != registry.BackingUnit:
			return false, fmt.Sprintf("%s has backing %q, which this check does not know", rt.Host, rt.Backing)
		case rt.Kind == "static" || rt.Kind == "service":
			continue
		case rt.Kind == registry.KindForward:
			// A forward row (fleet public routes spec §4.15) runs nothing on
			// this box: the hub forwards it over a fleet tunnel. An inert one
			// skips only itself. One with any column a local process would
			// need is refused, never skipped.
			if rt.InertForward() {
				continue
			}
			return false, rt.Host + " is a forward row with a local backend"
		case rt.Kind != "instance":
			return false, fmt.Sprintf("%s is a %q row, which this check does not know", rt.Host, rt.Kind)
		case activator.ActivatorManaged(rt):
			l, why := activator.Classify(rt, in)
			if l == activator.LayoutNested {
				continue
			}
			if why != "" {
				return false, fmt.Sprintf("%s is %s: %s", rt.Host, l, why)
			}
			return false, fmt.Sprintf("%s is %s", rt.Host, l)
		}
		// An instance row the activator does not spawn: a carlos-app@ unit,
		// tunnel-served, addr-only, or an unflagged socket.
	}
	return true, ""
}

// registryEgressSource is root's pre-claim EgressSource. It answers from
// a read of the registry (read-only): no row for the host, or a row with
// no allow, is no policy; an allow on a box that is not wholly nested is
// closed EgressNotNested; an allow whose recorded expiry is missing,
// unreadable or not after now() is closed EgressExpired (ruling C1);
// otherwise the column split on spaces. It writes nothing: not to the
// registry, not to the layout tree.
//
// The asserter's sweep asks for every populated slice in turn: the source
// reads the registry once per sweep (instancectl.EgressSweep) and answers
// every host of that sweep, and the rail, from that read or from any newer
// one. Any other Assert (a start path, POST /egress) reads afresh, and its
// read supersedes the sweep's: every read takes a generation when it
// starts, the newest finished read is kept, and a sweep answers from it.
// So once an Assert has applied a newer read to a host (a revoke, say), a
// sweep still running on an older read cannot re-open it.
//
// A registry that cannot be opened or listed is returned as an error, and
// the asserter keeps the last policy it read, but only until the expiry
// that allow was read under: the source remembers it per host, and past
// it answers EgressExpired instead of the error (Astra plan R1-3).
//
// The registry is a local file: no store read.
func registryEgressSource(dataDir string, now func() time.Time) instancectl.EgressSource {
	path := filepath.Join(dataDir, "registry.db")
	return newRegistrySource(dataDir, now, func() ([]registry.Route, error) { return listRegistryReadOnly(path) }, systemctlOutput).read
}

// registrySource is registryEgressSource's state. list, systemctl,
// lookupUID and cgroupRoot are seams: production's read the registry
// read-only, run systemctl, read the user database and read cgroupfs at
// /sys/fs/cgroup.
type registrySource struct {
	dataDir    string
	now        func() time.Time
	list       func() ([]registry.Route, error)
	systemctl  func(ctx context.Context, args ...string) (string, error)
	lookupUID  func(name string) (uid string, found bool, err error)
	cgroupRoot string

	mu           sync.Mutex
	allowedUntil map[string]time.Time // host -> the expiry its last allow was read under

	snapMu  sync.Mutex
	gen     uint64          // the last generation a read took
	latest  *egressSnapshot // the finished read with the highest generation
	sweepID uint64          // the sweep latest serves; 0 before any
}

// egressSnapshot is one read of the registry and, once asked, its rail.
// A snapshot is shared once it is latest, so the rail is behind railMu.
type egressSnapshot struct {
	gen  uint64
	rows []registry.Route
	err  error

	railMu   sync.Mutex
	railDone bool
	nested   bool
	reason   string
}

func newRegistrySource(dataDir string, now func() time.Time, list func() ([]registry.Route, error), systemctl func(context.Context, ...string) (string, error)) *registrySource {
	return &registrySource{dataDir: dataDir, now: now, list: list, systemctl: systemctl, lookupUID: userUID, cgroupRoot: "/sys/fs/cgroup",
		allowedUntil: map[string]time.Time{}}
}

// snapshot is the read to answer from. Outside a sweep it reads afresh. In
// a sweep it reads once, at the sweep's first ask, and after that answers
// from the newest finished read, which a fresher read outside the sweep
// may have replaced since.
func (s *registrySource) snapshot(ctx context.Context) *egressSnapshot {
	id, inSweep := instancectl.EgressSweep(ctx)
	if inSweep {
		s.snapMu.Lock()
		if s.sweepID == id && s.latest != nil {
			snap := s.latest
			s.snapMu.Unlock()
			return snap
		}
		s.snapMu.Unlock()
	}
	s.snapMu.Lock()
	s.gen++
	snap := &egressSnapshot{gen: s.gen}
	s.snapMu.Unlock()
	snap.rows, snap.err = s.list()
	s.snapMu.Lock()
	defer s.snapMu.Unlock()
	if s.latest == nil || snap.gen > s.latest.gen {
		s.latest = snap
	}
	if inSweep {
		s.sweepID = id
	}
	// A read that started later and finished first is at least as fresh.
	return s.latest
}

func (s *registrySource) read(ctx context.Context, host string) (instancectl.EgressPolicy, error) {
	snap := s.snapshot(ctx)
	now := s.now()
	if snap.err != nil {
		s.mu.Lock()
		until, ok := s.allowedUntil[host]
		s.mu.Unlock()
		if ok && !until.After(now) {
			return instancectl.EgressPolicy{Closed: instancectl.EgressExpired, Detail: expiredDetail(until)}, nil
		}
		return instancectl.EgressPolicy{}, snap.err
	}
	pol, until := s.policyFrom(ctx, snap, host, now)
	s.mu.Lock()
	if until.IsZero() {
		delete(s.allowedUntil, host)
	} else {
		s.allowedUntil[host] = until
	}
	s.mu.Unlock()
	return pol, nil
}

// policyFrom is host's policy from snap at now, and, when it is an allow,
// the expiry it holds until (zero otherwise).
func (s *registrySource) policyFrom(ctx context.Context, snap *egressSnapshot, host string, now time.Time) (instancectl.EgressPolicy, time.Time) {
	var row *registry.Route
	for i := range snap.rows {
		if snap.rows[i].Host == host {
			row = &snap.rows[i]
			break
		}
	}
	if row == nil {
		return instancectl.EgressPolicy{}, time.Time{}
	}
	// The row's tenant goes with every answer about it (final review F3).
	who := func(p instancectl.EgressPolicy) instancectl.EgressPolicy {
		p.Account, p.App = row.Account, row.App
		return p
	}
	// Ordinary roots reuse this snapshot to refuse former demo rows.
	if row.IsDemo() {
		return who(instancectl.EgressPolicy{Closed: demo.ErrPolicy.Error()}), time.Time{}
	}
	if strings.TrimSpace(row.EgressAllow) == "" {
		return who(instancectl.EgressPolicy{}), time.Time{}
	}
	snap.railMu.Lock()
	if !snap.railDone {
		// The rows first (their reasons name a host), then root's own
		// evidence, which a tenant cannot rewrite: either refuses.
		snap.nested, snap.reason = boxWhollyNested(snap.rows, s.dataDir, func(unit string) (bool, error) {
			return unitRunsAsAgent(ctx, s.systemctl, s.lookupUID, unit)
		})
		if snap.nested {
			snap.nested, snap.reason = railEvidence{cgroupRoot: s.cgroupRoot, dataDir: s.dataDir, systemctl: s.systemctl, lookupUID: s.lookupUID}.check(ctx)
		}
		snap.railDone = true
	}
	nested, reason := snap.nested, snap.reason
	snap.railMu.Unlock()
	if !nested {
		return who(instancectl.EgressPolicy{Closed: instancectl.EgressNotNested, Detail: reason}), time.Time{}
	}
	secs, err := strconv.ParseInt(row.PolicyExpiresAt, 10, 64)
	if err != nil || secs <= 0 {
		// '' (none recorded), '0' and anything that is not a time: the
		// agent writes no allow without an expiry, so none is honoured.
		return who(instancectl.EgressPolicy{Closed: instancectl.EgressExpired, Detail: "no expiry recorded"}), time.Time{}
	}
	until := time.Unix(secs, 0)
	if !until.After(now) {
		return who(instancectl.EgressPolicy{Closed: instancectl.EgressExpired, Detail: expiredDetail(until)}), time.Time{}
	}
	return who(instancectl.EgressPolicy{Allow: strings.Fields(row.EgressAllow)}), until
}

func expiredDetail(until time.Time) string {
	return "the policy expired at " + until.UTC().Format(time.RFC3339)
}

// unitRunsAsAgent reads a named unit's User and DynamicUser through
// systemctl and reports whether it runs as the agent's user (serviceUser).
// The configured User decides, whatever DynamicUser says: systemd runs a
// DynamicUser=yes unit as an existing static user of that name. So a User
// that is the agent's by name, or that resolves to the agent's uid (a
// number, or another name for that uid), counts. Exempt: no User (root
// with DynamicUser=no, a fresh dynamic user with yes), another user, and a
// User with no static account under DynamicUser=yes (systemd allocates
// one). Anything it cannot read or resolve is an error, which the rail
// counts against the box. The unit name reaches systemctl only as one
// argument, and only when it is a valid unit name.
func unitRunsAsAgent(ctx context.Context, systemctl func(context.Context, ...string) (string, error), lookup func(string) (string, bool, error), unit string) (bool, error) {
	if unit == "" || !registry.ValidUnitName(unit) || strings.HasPrefix(unit, "-") {
		return false, errors.New("not a unit name")
	}
	out, err := systemctl(ctx, "show", "-p", "User", "-p", "DynamicUser", unit)
	if err != nil {
		return false, fmt.Errorf("systemctl show: %s: %v", strings.TrimSpace(out), err)
	}
	var unitUser, dynamic string
	var sawUser, sawDynamic bool
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		switch {
		case ok && k == "User":
			unitUser, sawUser = v, true
		case ok && k == "DynamicUser":
			dynamic, sawDynamic = v, true
		}
	}
	if !sawUser || !sawDynamic {
		return false, fmt.Errorf("systemctl show answered %q", strings.TrimSpace(out))
	}
	return userIsAgent(unitUser, dynamic, lookup)
}

// userIsAgent decides unitRunsAsAgent's question from a unit's User and
// DynamicUser as systemctl show prints them; the rail's batched read of
// every running service (railEvidence) asks it too.
func userIsAgent(unitUser, dynamic string, lookup func(string) (string, bool, error)) (bool, error) {
	if dynamic != "yes" && dynamic != "no" {
		return false, fmt.Errorf("DynamicUser is %q", dynamic)
	}
	switch unitUser {
	case "":
		return false, nil
	case serviceUser:
		return true, nil
	}
	agentUID, found, err := lookup(serviceUser)
	if err != nil || !found {
		return false, fmt.Errorf("User is %s and the agent's uid could not be read (found %v): %v", unitUser, found, err)
	}
	uid := unitUser
	if _, err := strconv.Atoi(unitUser); err != nil {
		var found bool
		uid, found, err = lookup(unitUser)
		switch {
		case err != nil:
			return false, fmt.Errorf("User %s could not be read: %v", unitUser, err)
		case !found && dynamic == "yes":
			return false, nil
		case !found:
			return false, fmt.Errorf("User %s is not an account on this box", unitUser)
		}
	}
	return uid == agentUID, nil
}

// userUID is the user database's uid for name; found is false when no
// such user exists.
func userUID(name string) (string, bool, error) {
	u, err := user.Lookup(name)
	var unknown user.UnknownUserError
	if errors.As(err, &unknown) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return u.Uid, true, nil
}

// systemctlOutput runs systemctl and returns its combined output.
func systemctlOutput(ctx context.Context, args ...string) (string, error) {
	out, err := systemd.Command(systemd.Systemctl, args...).CombinedOutput(ctx)
	return string(out), err
}

// listRegistryReadOnly opens the registry at path read-only (as
// instanceRegistryHostApp does), lists every row once and closes it.
func listRegistryReadOnly(path string) ([]registry.Route, error) {
	reg, err := openServiceRegistryReadOnly(path)
	if err != nil {
		return nil, err
	}
	defer reg.Close()
	return reg.List()
}

// registryEgressHosts names the box's hosts from the registry, read-only,
// for the asserter's Loop to name the slices it finds before any Assert
// has (instancectl.EgressAsserter.Hosts).
func registryEgressHosts(dataDir string) func() ([]string, error) {
	path := filepath.Join(dataDir, "registry.db")
	return func() ([]string, error) {
		rows, err := listRegistryReadOnly(path)
		if err != nil {
			return nil, err
		}
		hosts := make([]string, 0, len(rows))
		for _, rt := range rows {
			hosts = append(hosts, rt.Host)
		}
		return hosts, nil
	}
}

// claimsEgressDetail is the report's Detail under host claims; the REASON
// column renders it after "egress: ". It says what the state word (IP2-15,
// "not yet supported under claims") does not.
const claimsEgressDetail = "host claims are on, so this box did not apply the allow"

// claimsEgressSource is root's egress source under host claims (spec §0
// ruling 9). It answers every host EgressPolicy{Closed: EgressUnderClaims,
// Detail: claimsEgressDetail} and reads nothing: no store, no registry
// column, no file the agent writes. Under claims the agent is treated as
// compromised, so the pre-claim source (the agent-written registry
// column) is not trusted, and the source that would read and verify the
// signed policy itself is deferred to the thread ruling 9 names.
//
// Every assert's desired list is therefore empty. A slice holding an
// allow granted before claims were switched on is reset at its first
// start path, sweep or POST /egress, and that reset is what closes it; a
// slice holding nothing is never written.
func claimsEgressSource() instancectl.EgressSource {
	return func(context.Context, string) (instancectl.EgressPolicy, error) {
		return instancectl.EgressPolicy{Closed: instancectl.EgressUnderClaims, Detail: claimsEgressDetail}, nil
	}
}

// claimsEgressAsserter is root's production asserter under host claims:
// newEgressAsserter over claimsEgressSource, marked UnderClaims so every
// revoke restarts, the sweep's reset of an unnamed slice included. hosts
// only names slices.
func claimsEgressAsserter(hosts func() ([]string, error)) *instancectl.EgressAsserter {
	e := newEgressAsserter(claimsEgressSource(), hosts)
	e.UnderClaims = true
	return e
}

// newEgressAsserter is root's production asserter over src: the real
// systemctl, the box's own addresses from procfs, cgroupfs at
// /sys/fs/cgroup for the sweep, hosts to name slices, the log, and
// instancectl.EgressDueDir, where what a slice owes its running services
// outlives this control service (final review F1).
func newEgressAsserter(src instancectl.EgressSource, hosts func() ([]string, error)) *instancectl.EgressAsserter {
	return &instancectl.EgressAsserter{
		Systemctl:  systemctlOutput,
		Source:     src,
		LocalAddrs: instancectl.LocalAddresses,
		CgroupRoot: "/sys/fs/cgroup",
		Hosts:      hosts,
		Logf:       log.Printf,
		DueDir:     instancectl.EgressDueDir,
	}
}
