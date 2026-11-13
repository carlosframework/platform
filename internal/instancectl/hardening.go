package instancectl

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/hairpin"
	"github.com/carlosframework/platform/internal/provision"
)

// What the control service does beyond start and stop, so the isolation
// the templates promise holds (#214, #178): it lays out each instance's
// view of its own build, re-opens the box's DNS resolver through the
// egress fence, and keeps tenants from filling the shared data disk.

// Paths the instance units and the probe bind from (#214 item 2). The
// templates name them literally; the units test pins both sides.
const (
	// LiveDir is where the adopt pass keeps each host's live link, and
	// where an instance finds its own build inside its namespace.
	LiveDir = "/opt/carlos/live"
	// SystemBinary is the platform binary every instance unit runs as
	// ExecStart=; the probe's stand-in build.
	SystemBinary = "/opt/carlos/carlos"
	// InstancesSlice is the parent of every per-host slice and of the
	// probe: an IPAddressAllow= on it reaches every instance unit.
	InstancesSlice = "carlos-instances.slice"
)

// ensureExe writes the two sources an instance unit binds over its empty
// /opt/carlos (#214 item 2), under root/<iid>/:
//
//	app            -> target (the host's live link; the probe's: the platform binary)
//	live/<name>    -> ../app
//
// PID 1 chases app to the build when it binds it at /opt/carlos/app, and
// binds live/ at /opt/carlos/live, so inside the namespace
// /opt/carlos/live/<host> resolves to the build and nothing else of the
// version store exists. Both are links, never copies: a deploy repoints
// the host's live link and the next start binds the new build, exactly as
// before. Only root writes under root, so nothing here can be planted;
// anything else found in live/ is removed all the same, because live/ is
// bound into a tenant.
func ensureExe(root, iid, target, name string) error {
	return ensureExeAs(root, iid, target, name, "app", "live")
}

// ensureExeAs is ensureExe with the two sources named: app and live under
// root/<iid>/. The cmd template binds its own pair (CmdExeApp, CmdExeLive;
// merge ruling M4), so a command's start and an instance's or sidecar's
// start never write a source the other is about to bind. Inside the
// namespace both pairs are bound at the same places, so the link in live
// is ../app either way.
func ensureExeAs(root, iid, target, name, app, liveName string) error {
	if root == "" {
		return errors.New("no exe root")
	}
	if iid == "" || strings.ContainsAny(iid, "/\x00") || iid == "." || iid == ".." ||
		name == "" || strings.ContainsAny(name, "/\x00") || name == "." || name == ".." {
		return fmt.Errorf("exe: %q/%q is not a name", iid, name)
	}
	dir := filepath.Join(root, iid)
	live := filepath.Join(dir, liveName)
	for _, d := range []string{root, dir, live} {
		if err := os.Mkdir(d, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		fi, err := os.Lstat(d)
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return fmt.Errorf("exe: %s is not a directory", d)
		}
	}
	if err := replaceLink(filepath.Join(dir, app), target); err != nil {
		return err
	}
	if err := replaceLink(filepath.Join(live, name), "../app"); err != nil {
		return err
	}
	entries, err := os.ReadDir(live)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() != name {
			if err := os.RemoveAll(filepath.Join(live, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// replaceLink points path at target, atomically: a temp link renamed over
// whatever was there, so a unit starting at that moment binds the old
// target or the new one, never nothing.
func replaceLink(path, target string) error {
	if cur, err := os.Readlink(path); err == nil && cur == target {
		return nil
	}
	tmp := path + ".tmp"
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// ensureHostExe is ensureExe for a host about to start.
func (s *Server) ensureHostExe(host string) error {
	return ensureExe(s.ExeRoot, provision.InstanceID(host), filepath.Join(LiveDir, host), host)
}

// ParseResolvers returns the nameserver addresses of a resolv.conf, in
// order, zones dropped. Lines it cannot read are skipped: the resolver
// library skips them too.
func ParseResolvers(b []byte) []netip.Addr {
	var out []netip.Addr
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 || f[0] != "nameserver" {
			continue
		}
		a, err := netip.ParseAddr(f[1])
		if err != nil {
			continue
		}
		out = append(out, a.WithZone("").Unmap())
	}
	return out
}

// ResolverAllowed says whether a nameserver may be re-opened through the
// instance egress fence (#214 item 3), and if not, why. IPAddressAllow=
// opens an address, not a port, and in both directions, so an allowed
// address must be one where nothing but a resolver can answer:
//
//   - no loopback address, systemd-resolved's stubs (127.0.0.53/54)
//     included: a tenant can bind the address itself and then reach every
//     listener on the box bound to all addresses through it. Instances
//     resolve through resolved's UPSTREAMS instead (the namespace binds
//     /run/systemd/resolve/resolv.conf over /etc/resolv.conf);
//   - no unspecified address, which means "this box";
//   - no metadata service;
//   - no link-local address but Amazon's resolver, 169.254.169.253. An
//     allow cannot carry a zone, so fe80::1 would open that address on
//     every link, and link-local v4 is where IMDS and the time service
//     live. Boxes resolve through the VPC resolver; a link-local one is
//     refused and the probe's dns line says so.
//
// Everything else is opened as a single address: the VPC resolver (VPC
// base + 2, inside RFC 1918), fd00:ec2::253, or a public one, unless it
// is one of the box's own addresses, which only the box can say:
// resolverAllow refuses those against localPrefixes, here, where the
// allow is written (#126).
func ResolverAllowed(a netip.Addr) (bool, string) {
	switch {
	case !a.IsValid():
		return false, "not an address"
	case a == netip.MustParseAddr("127.0.0.53"), a == netip.MustParseAddr("127.0.0.54"):
		return false, "systemd-resolved's stub is on loopback; instances use its upstreams"
	case a.IsLoopback():
		return false, "a loopback resolver shares its address with services on this box"
	case a.IsUnspecified():
		return false, "the unspecified address is this box"
	case a == netip.MustParseAddr("169.254.169.254"), a == netip.MustParseAddr("fd00:ec2::254"):
		return false, "the metadata service is not a resolver"
	case a == netip.MustParseAddr("169.254.169.253"):
		return true, ""
	case a.IsLinkLocalUnicast():
		return false, "a link-local resolver cannot be opened for one link only"
	}
	return true, ""
}

// resolverAllow is the IPAddressAllow= value for a resolv.conf: each
// allowed nameserver as a single-address prefix, sorted and deduplicated
// so the drop-in systemd writes does not churn. A nameserver inside one
// of the box's local prefixes is left out, and named in refused.
func resolverAllow(b []byte, local []netip.Prefix) (allow, refused []string) {
	seen := map[string]bool{}
	for _, a := range ParseResolvers(b) {
		if ok, _ := ResolverAllowed(a); !ok {
			continue
		}
		p := netip.PrefixFrom(a, a.BitLen()).String()
		if seen[p] {
			continue
		}
		seen[p] = true
		if lp, ok := isLocal(a, local); ok {
			refused = append(refused, fmt.Sprintf("%s is an address of this box (%s)", a, lp))
			continue
		}
		allow = append(allow, p)
	}
	sort.Strings(allow)
	return allow, refused
}

// ResolvedConf is systemd-resolved's list of its upstreams. When it
// exists, the namespace binds it over /etc/resolv.conf (the "-" bind in
// the templates), so it is what instances resolve through and what the
// allow must open.
const ResolvedConf = "/run/systemd/resolve/resolv.conf"

// resolverFile is the resolv.conf an instance sees: resolved's upstream
// list when there is one, the box's own otherwise. Mirrors the template.
func (s *Server) resolverFile() string {
	if s.ResolvedConf != "" {
		if _, err := os.Stat(s.ResolvedConf); err == nil {
			return s.ResolvedConf
		}
	}
	return s.ResolvConf
}

// allowResolvers re-opens the resolvers instances see on
// carlos-instances.slice. The empty assignment first resets the list, so
// a resolver that left the file is closed again. It runs before every
// probe, so the allow is in place before the first start and follows a
// resolver change within one probe period; the probe then checks the
// result from inside. It returns the nameservers it refused for being
// the box's own. When the box's addresses cannot be read, every resolver
// is closed and the error returned: an allow that might name the box
// itself is never written.
func (s *Server) allowResolvers(ctx context.Context) (refused []string, err error) {
	b, err := os.ReadFile(s.resolverFile())
	if err != nil {
		return nil, err
	}
	var allow []string
	local, lerr := s.localPrefixes()
	if lerr == nil {
		allow, refused = resolverAllow(b, local)
	}
	args := []string{"set-property", "--runtime", InstancesSlice, "IPAddressAllow="}
	if len(allow) > 0 {
		args = append(args, "IPAddressAllow="+strings.Join(allow, " "))
	}
	out, err := s.Systemctl(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %s", strings.TrimSpace(out), err)
	}
	if lerr != nil {
		return nil, fmt.Errorf("this box's addresses: %v; every resolver is closed", lerr)
	}
	return refused, nil
}

// denyLocalAddrs closes the box's own addresses to every nested unit
// (#367). The templates' IPAddressDeny= names loopback and the private and
// link-local ranges, but not an address of the box's that is globally
// routable (a public IPv4 on an interface, a global IPv6), and traffic to a
// local address never leaves the box: through one, an instance reaches
// every listener bound to all addresses, past any inbound firewall. So
// every prefix localPrefixes reads (the same set EgressAsserter.LocalAddrs
// reads for #328) is set as IPAddressDeny= on carlos-instances.slice, whose
// lists systemd merges into every unit below it, binary and rootfs alike.
//
// It is its own set-property call, after allowResolvers' (two calls, never
// one; preflight 2.21): the empty assignment resets the deny, the second
// sets it, sorted and deduplicated so the runtime drop-in does not churn.
// It names only IPAddressDeny=: the allow is allowResolvers' here and
// #328's on the per-host slices, and systemd keeps the two lists apart.
// Allow beats deny in the merged lists, so this holds only while no allow
// names a box address: resolverAllow refuses them, and #328 drops them from
// its own.
//
// When the addresses cannot be read, or read as none, it changes nothing
// (the last deny stands) and returns the error. What it applied is
// remembered in lastDeny, for denyLoop. denyMu runs one call at a time, so
// an older read can never be applied over a newer one.
//
// The edge fence (#990, edgefence.go) may exempt the box's global
// addresses from the deny, and only after its table reads back as loaded
// for exactly those addresses; every failure leaves the deny whole.
func (s *Server) denyLocalAddrs(ctx context.Context) error {
	return s.denyLocalAddrsWith(ctx, false)
}

// denyLocalAddrsWith is denyLocalAddrs; refresh is denyLoop's tick, which
// re-checks the fence but does not set an unchanged deny again (setting
// it re-attaches the slice's address filters under every instance).
func (s *Server) denyLocalAddrsWith(ctx context.Context, refresh bool) error {
	ctx, unlock, lockErr := hairpinLocked(ctx)
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	s.denyMu.Lock()
	defer s.denyMu.Unlock()
	return s.denyLocalAddrsLocked(ctx, refresh)
}

// denyLocalAddrsLocked is denyLocalAddrsWith under denyMu (and the hairpin
// lock, where there is one).
func (s *Server) denyLocalAddrsLocked(ctx context.Context, refresh bool) error {
	local, err := s.localPrefixes()
	if err != nil {
		// #990: the last deny stands, but if it exempts addresses for the
		// edge fence, that fence is checked from what was remembered:
		// reloaded, or the whole deny rebuilt (review round 1, P1).
		whole, fenceErr := s.fenceWithoutAddresses(ctx)
		if whole {
			return errors.Join(fmt.Errorf("this box's addresses: %v; the whole box-address deny applies", err), fenceErr)
		}
		return errors.Join(fmt.Errorf("this box's addresses: %v; the last deny stands", err), fenceErr)
	}
	local, hairpinErr := s.hairpinDeny(ctx, local)
	if hairpinErr != nil {
		return hairpinErr
	}
	deny, exempt, reason := s.edgeFenceDeny(ctx, local)
	if refresh {
		s.mu.Lock()
		unchanged := slices.Equal(denySet(deny), s.lastDeny)
		s.mu.Unlock()
		if unchanged {
			s.recordFence(exempt, reason)
			return nil
		}
	}
	if err := s.applyLocalDeny(ctx, deny, false); err != nil {
		return err
	}
	s.recordFence(exempt, reason)
	return nil
}

// The caller holds denyMu. A failed hairpin readback forces a full deny even
// when the last successful application already contained these addresses.
func (s *Server) applyLocalDeny(ctx context.Context, local []netip.Prefix, force bool) error {
	deny := denySet(local)
	if len(deny) == 0 {
		return errors.New("this box's addresses: none read; the last deny stands")
	}
	l, group := ctx.Value(hairpinLeaseKey{}).(*hairpin.Lease)
	s.mu.Lock()
	unchanged := slices.Equal(deny, s.lastDeny)
	if group && unchanged && !force {
		s.hairpinActive = l.State.Active
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	rendered := make([]string, len(deny))
	for i, p := range deny {
		rendered[i] = p.String()
	}
	out, err := s.Systemctl(ctx, "set-property", "--runtime", InstancesSlice, "IPAddressDeny=", "IPAddressDeny="+strings.Join(rendered, " "))
	if err != nil {
		return fmt.Errorf("%s: %s", strings.TrimSpace(out), err)
	}
	s.mu.Lock()
	s.lastDeny = deny
	s.hairpinActive = group && l.State.Active
	s.mu.Unlock()
	return nil
}

// denySet is local sorted by its string form, each prefix once: the deny
// as denyLocalAddrs renders it, and what denyLoop compares.
func denySet(local []netip.Prefix) []netip.Prefix {
	seen := map[netip.Prefix]bool{}
	var out []netip.Prefix
	for _, p := range local {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

// denyLoop is denyLoopWith on a ticker of DenyEvery. probeLoop starts it,
// and the same context stops both. A DenyEvery of 0 runs nothing.
func (s *Server) denyLoop(ctx context.Context) {
	if s.DenyEvery <= 0 {
		return
	}
	t := time.NewTicker(s.DenyEvery)
	defer t.Stop()
	s.denyLoopWith(ctx, t.C, nil)
}

// denyLoopWith re-reads the box's addresses on every tick and, when they
// differ from the deny last applied, applies them again, so an address
// that comes up (an IPv6 address, a new interface) is closed within one
// tick rather than at the next probe. A deny systemctl refuses is not
// remembered as applied, so the next tick tries again. A read error is
// logged once per change of its text and otherwise left to RunProbe,
// which fails the report on it at the probe's cadence. done, when set, is
// called after each tick is handled: the tests count ticks with it rather
// than sleeping (preflight 2.24).
func (s *Server) denyLoopWith(ctx context.Context, ticks <-chan time.Time, done func()) {
	var lastErr string
	logErr := func(err error) {
		if err == nil {
			lastErr = ""
			return
		}
		if err.Error() != lastErr {
			lastErr = err.Error()
			s.logf("instance-control: box addresses: %v", err)
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
		local, err := s.localPrefixes()
		if err != nil {
			// #990: an exempting fence is still checked when the addresses
			// cannot be read (fenceWithoutAddresses).
			s.mu.Lock()
			fence := len(s.fenceAddrs) > 0
			s.mu.Unlock()
			if fence {
				err = s.denyLocalAddrsWith(ctx, true)
			}
		}
		logErr(err)
		if err == nil {
			s.mu.Lock()
			previous := slices.Clone(s.lastDeny)
			unchanged := slices.Equal(denySet(local), previous)
			active := s.hairpinActive
			// #990: while the edge fence exempts, every tick re-reads it,
			// addresses changed or not; while it is off after a failure,
			// every tick tries it again.
			fence := len(s.fenceAddrs) > 0 || s.fenceRetry
			s.mu.Unlock()
			if !unchanged || active || fence {
				err := s.denyLocalAddrsWith(ctx, fence)
				logErr(err)
				if err == nil {
					s.mu.Lock()
					n := len(s.lastDeny)
					changed := !slices.Equal(previous, s.lastDeny)
					s.mu.Unlock()
					if changed {
						s.logf("instance-control: box addresses changed: %d prefixes", n)
					}
				}
				// #328: s.Egress.Sweep(ctx) here (nil-safe)
			}
		}
		if done != nil {
			done()
		}
	}
}

// localPrefixes is LocalAddrs, refusing when there is none.
func (s *Server) localPrefixes() ([]netip.Prefix, error) {
	if s.LocalAddrs == nil {
		return nil, errors.New("no way to list them")
	}
	return s.LocalAddrs()
}

// probeBoxAddrs is what a probe must find closed (#367): the address of
// every single-address local prefix (/32, /128) that is not loopback,
// link-local or unspecified, each once, sorted as strings. A wider local
// range (127.0.0.0/8) is the loopback lines' job. Link-local is dropped
// because the templates' IPAddressDeny= already names fe80::/10 and
// 169.254.0.0/16; #328's host-side boxAddrs keeps fe80 on purpose, since
// it filters what an allow may name rather than what a probe sends to.
func probeBoxAddrs(local []netip.Prefix) []netip.Addr {
	seen := map[netip.Addr]bool{}
	var out []netip.Addr
	for _, p := range local {
		a := p.Addr()
		if !p.IsSingleIP() || a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsUnspecified() || seen[a] {
			continue
		}
		seen[a] = true
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

// writeProbeBoxAddrs writes probeBoxAddrs of the box's addresses to
// dir/ProbeBoxAddrsName, one address a line, followed by " edge" where
// the edge fence exempts it (#990), 0644, through a temp file
// renamed into place (root's file; the probe binds it read-only). When
// the addresses cannot be read it writes nothing and returns the error.
func (s *Server) writeProbeBoxAddrs(dir string) error {
	local, err := s.localPrefixes()
	if err != nil {
		return fmt.Errorf("this box's addresses: %w", err)
	}
	fenced := s.EdgeFence().Addresses
	var b strings.Builder
	for _, a := range probeBoxAddrs(local) {
		b.WriteString(a.String())
		if slices.Contains(fenced, a) {
			b.WriteString(" " + BoxAddrFenceMark)
		}
		b.WriteString("\n")
	}
	return writeFileExcl(filepath.Join(dir, ProbeBoxAddrsName), []byte(b.String()), 0o644)
}

// resolverLocalLine is the verdict on allowResolvers' refusals, folded
// into the probe's report: the probe cannot make this check from inside
// its unit, which cannot list the box's addresses (#126).
func resolverLocalLine(refused []string) VerdictLine {
	if len(refused) > 0 {
		return VerdictLine{Check: "resolver-local", Verdict: "fail", Detail: strings.Join(refused, "; ")}
	}
	return VerdictLine{Check: "resolver-local", Verdict: "ok"}
}

// The data disk (#214 item 1). Every instance's directory, the registry,
// the activator's state and litestream's shadow WAL share one filesystem,
// /data, on the root volume. A per-tenant quota is not achievable there
// today: ext4 project quotas need the "project" and "quota" features,
// which tune2fs sets only on an unmounted filesystem, plus a prjquota
// mount, and the root filesystem is never unmounted on a running box.
// Every process that writes /data is uid carlos, so reserved blocks
// cannot tell a tenant from the agent either.
//
// Nor can this service attribute usage well enough to stop a tenant for
// it: space held by unlinked-but-open files appears in no directory, so
// the guilty tenant can look small while honest ones look large, and a
// stop from here bypasses the activator's fence and holds (a host mid-
// migration). So the guard refuses, it never stops: below the floor no
// instance starts or seeds, and a warning names the shortfall every
// DiskEvery while it lasts. Instances already awake keep running.

const minStartFloor = 1 << 30 // 1 GiB

// DiskFloor is the free space a start needs on a filesystem of total
// bytes: the larger of 1 GiB and 10%.
func DiskFloor(total uint64) uint64 { return max(minStartFloor, total/10) }

// ErrDiskFull is a start refused for disk space.
var ErrDiskFull = errors.New("data disk too full")

// diskRoom is nil when there is room to start an instance.
func (s *Server) diskRoom() error {
	if s.Statfs == nil {
		return nil
	}
	avail, total, err := s.Statfs(s.DataRoot)
	if err != nil {
		return fmt.Errorf("statfs %s: %w", s.DataRoot, err)
	}
	if floor := DiskFloor(total); avail < floor {
		return fmt.Errorf("%w: %s free, below the %s floor", ErrDiskFull, humanBytes(avail), humanBytes(floor))
	}
	return nil
}

// refuseStart answers a start the disk or the exe layout cannot take. exe
// lays out the unit's view of its build (ensureHostExe, or ensureGenExe
// for a generation). It reports whether it answered.
func (s *Server) refuseStart(w http.ResponseWriter, host, unit string, exe func() error) bool {
	if err := s.diskRoom(); err != nil {
		s.logf("instance-control: %s: not starting %s: %v", host, unit, err)
		status := http.StatusBadGateway
		if errors.Is(err, ErrDiskFull) {
			status = http.StatusInsufficientStorage
		}
		http.Error(w, "not starting "+unit+": "+err.Error(), status)
		return true
	}
	if s.ExeRoot != "" && exe != nil {
		if err := exe(); err != nil {
			http.Error(w, "exe: "+err.Error(), http.StatusBadGateway)
			return true
		}
	}
	return false
}

// warnIfFull logs the alert while the disk is below the floor. It reports
// whether it warned.
func (s *Server) warnIfFull() bool {
	err := s.diskRoom()
	if errors.Is(err, ErrDiskFull) {
		s.logf("instance-control: disk: %v; refusing every instance start until there is room (awake instances keep running)", err)
		return true
	}
	if err != nil {
		s.logf("instance-control: disk: %v", err)
	}
	return false
}

// diskLoop runs warnIfFull every DiskEvery.
func (s *Server) diskLoop(ctx context.Context) {
	if s.DiskEvery <= 0 {
		return
	}
	t := time.NewTicker(s.DiskEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.warnIfFull()
		}
	}
}

func humanBytes(n uint64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MiB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d bytes", n)
}
