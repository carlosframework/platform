package host

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/rootstate"
)

func claimReservedDropin(s claimUnitShape) []byte {
	source := filepath.Join("/run/carlos-control/exe/.claim", provision.InstanceID(s.Host))
	instance := provision.InstanceID(s.Host)
	if s.Unit == instancectl.UnitName(instancectl.RoleRun, s.Host) {
		instance = "%I"
	}
	return []byte("[Service]\nBindReadOnlyPaths=" + source + "/launch.json:" + filepath.Join(provision.InstanceDir("/data", s.Host), instancectl.LaunchFileName(instancectl.RoleRun)) + "\nBindReadOnlyPaths=" + source + "/exec.sock:" + instancectl.ClaimExecSocket + "\nBindReadOnlyPaths=" + source + "/permit.json:" + instancectl.ClaimExecSnapshot + "\nBindReadOnlyPaths=/proc/sys/kernel/random/boot_id:" + instancectl.ClaimExecBootID + "\nExecStart=\nExecStart=" + instancectl.SystemBinary + " instance-exec -claim-reservation=" + instancectl.ClaimExecSnapshot + " run " + instance + "\n")
}

type claimEffectiveRefusal struct {
	field string
	cause error
}

func (e claimEffectiveRefusal) Error() string { return e.cause.Error() }
func (e claimEffectiveRefusal) Unwrap() error { return e.cause }

// claimInstanceTemplate is the installed template every ordinary run unit
// loads; systemd reports it as the unit's FragmentPath.
const claimInstanceTemplate = "/etc/systemd/system/carlos-instance@.service"

// readClaimInstanceTemplate reads the installed template at path through
// rootstate.OpenTrustedFile (root-owned, not group- or world-writable, one
// link). It is a variable only so a test can hand the effective-unit check
// a copy of the embedded template, which a file the test writes cannot
// pass the trust check with.
var readClaimInstanceTemplate = func(path string) ([]byte, error) {
	f, err := rootstate.OpenTrustedFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, rootstate.MaxRecord+1))
}

func claimEffectiveUnit(ctx context.Context, s claimUnitShape, ctl func(context.Context, ...string) (string, error)) error {
	if ctl == nil {
		return claimEffectiveRefusal{"unknown", os.ErrPermission}
	}
	ordinary := s.Unit == instancectl.UnitName(instancectl.RoleRun, s.Host)
	fragment := "/etc/systemd/system/" + s.Unit
	var definition []byte
	if ordinary {
		fragment = claimInstanceTemplate
		var err error
		definition, err = unitsFS.ReadFile("units/carlos-instance@.service")
		if err != nil {
			return err
		}
		body, err := readClaimInstanceTemplate(fragment)
		if err != nil {
			return err
		}
		if !bytes.Equal(body, definition) {
			return os.ErrPermission
		}
	} else {
		var err error
		definition, err = claimBoundUnitDefinition(s)
		if err != nil {
			return err
		}
	}
	scalar := map[string]string{"User": "carlos", "Group": "carlos", "NoNewPrivileges": "yes", "ProtectSystem": "strict", "ProtectHome": "yes", "PrivateTmp": "yes", "PrivateDevices": "yes", "PrivateIPC": "yes", "ProtectControlGroups": "yes", "ProtectProc": "invisible", "ProcSubset": "pid", "PrivatePIDs": "yes", "RestrictNamespaces": "yes", "CapabilityBoundingSet": "", "MemoryDenyWriteExecute": "yes", "ProtectKernelTunables": "yes", "ProtectKernelModules": "yes", "ProtectKernelLogs": "yes", "ProtectClock": "yes", "ProtectHostname": "yes", "RemoveIPC": "yes", "LockPersonality": "yes", "RestrictRealtime": "yes", "Restart": "no", "Slice": instancectl.SliceName(s.Host)}
	if s.Addr != "" {
		host, port, e := net.SplitHostPort(s.Addr)
		if e != nil {
			return e
		}
		family := "ipv4"
		if net.ParseIP(host).To4() == nil {
			family = "ipv6"
		}
		scalar["SocketBindAllow"] = family + ":tcp:" + port
		scalar["SocketBindDeny"] = "any"
	}
	keys := []string{"FragmentPath", "DropInPaths", "NeedDaemonReload", "ExecStart", "IPAddressAllow", "IPAddressDeny", "BindsTo", "PartOf"}
	for key := range scalar {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	raw, err := ctl(ctx, "show", "-p", strings.Join(keys, ","), s.Unit, "--all")
	if err != nil {
		return err
	}
	props := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			if _, seen := props[key]; seen {
				return claimEffectiveRefusal{"unknown", os.ErrPermission}
			}
			props[key] = value
		}
	}
	for _, key := range keys {
		if _, ok := props[key]; !ok {
			return claimEffectiveRefusal{"missing:" + key, os.ErrPermission}
		}
	}
	if props["FragmentPath"] != fragment || props["NeedDaemonReload"] != "no" {
		return claimEffectiveRefusal{"unknown", os.ErrPermission}
	}
	for key, want := range scalar {
		if props[key] != want && !(key == "SocketBindAllow" && props[key] == strings.Replace(want, ":tcp:", ":tcp", 1)) {
			return claimEffectiveRefusal{"value:" + key + "=" + props[key], os.ErrPermission}
		}
	}
	if !ordinary && (strings.Contains(props["BindsTo"], "carlos-edge.service") || strings.Contains(props["PartOf"], "carlos-edge.service")) {
		return claimEffectiveRefusal{"edge-coupling", os.ErrPermission}
	}
	executable := "/usr/bin/false"
	if ordinary {
		executable = instancectl.SystemBinary
	}
	// Root's egress nudge leaves one drop-in on a unit it ran on: accepted
	// exactly, and only that one (claimDropinsBesidesNudge).
	dropins, err := claimDropinsBesidesNudge(s.Unit, props["DropInPaths"])
	if err != nil {
		return err
	}
	if len(dropins) > 0 {
		path := filepath.Join("/run/systemd/system", s.Unit+".d", "60-claim-launch.conf")
		if len(dropins) != 1 || dropins[0] != path {
			return claimEffectiveRefusal{"dropins", os.ErrPermission}
		}
		f, err := openClaimUnitDropin(s.Unit)
		if err != nil {
			return claimEffectiveRefusal{"dropin-file", err}
		}
		body, err := io.ReadAll(io.LimitReader(f, rootstate.MaxRecord+1))
		f.Close()
		if err != nil {
			return err
		}
		if !bytes.Equal(body, claimReservedDropin(s)) {
			return claimEffectiveRefusal{"dropin-bytes", os.ErrPermission}
		}
		executable = instancectl.SystemBinary
	}
	if strings.Count(props["ExecStart"], "path=") != 1 || !strings.Contains(props["ExecStart"], "path="+executable+" ;") {
		return claimEffectiveRefusal{"unknown", os.ErrPermission}
	}
	for _, key := range []string{"IPAddressAllow", "IPAddressDeny"} {
		want := ""
		for _, line := range strings.Split(string(definition), "\n") {
			if strings.HasPrefix(line, key+"=") {
				want += " " + strings.TrimPrefix(line, key+"=")
			}
		}
		a, e := claimIPSet(want)
		if e != nil {
			return e
		}
		b, e := claimIPSet(props[key])
		if e != nil {
			return e
		}
		if !slices.Equal(a, b) {
			return claimEffectiveRefusal{"network:" + key, os.ErrPermission}
		}
	}
	return nil
}

func claimIPSet(raw string) ([]string, error) {
	var out []string
	raw = strings.ReplaceAll(raw, "localhost", "127.0.0.0/8 ::1/128")
	raw = strings.ReplaceAll(raw, "multicast", "224.0.0.0/4 ff00::/8")
	for _, value := range strings.Fields(raw) {
		p, e := netip.ParsePrefix(value)
		if e != nil {
			return nil, os.ErrPermission
		}
		out = append(out, p.Masked().String())
	}
	slices.Sort(out)
	out = slices.Compact(out)
	// systemd removes redundant subnets when attaching the running unit's
	// filter. Compare address sets, including before and after that reduction.
	kept := make([]string, 0, len(out))
	for _, value := range out {
		p := netip.MustParsePrefix(value)
		covered := false
		for _, other := range out {
			q := netip.MustParsePrefix(other)
			if q.Bits() < p.Bits() && q.Contains(p.Addr()) {
				covered = true
				break
			}
		}
		if !covered {
			kept = append(kept, value)
		}
	}
	return kept, nil
}

// claimNudgeDropinPath is the drop-in systemd writes for root's egress
// nudge on unit: instancectl's nudgeRunning runs `systemctl set-property
// --runtime <unit> IPAddressAllow=` on every service running in a host
// slice after a change to the slice's allow (run 20261025T173953-8a3366),
// and systemd keeps it under /run/systemd/system.control until reboot.
func claimNudgeDropinPath(unit string) string {
	return filepath.Join(instancectl.RuntimeControlDir, unit+".d", "50-IPAddressAllow.conf")
}

// readClaimNudgeDropin reads a nudge drop-in through
// instancectl.TrustedDropinReader, root's egress start check's reader: no
// symlink at any step, root-owned, not group- or world-writable, one link.
// Not rootstate.OpenTrustedFile, whose component rule refuses the `\` in
// a unit name systemd escaped (carlos-instance@shop\x2da.example.com.service:
// every host with a dash), so the claim checks refused every such unit
// once root had nudged it (Task 15 review). A variable only so a test can
// answer for a path it cannot make trusted.
var readClaimNudgeDropin = func(path string) ([]byte, error) {
	return claimNudgeReader.ReadPath(path)
}

// claimNudgeReader is readClaimNudgeDropin's reader: systemd's runtime
// control directory, root's files. A variable only so a test can point it
// at another root-owned directory.
var claimNudgeReader = instancectl.TrustedDropinReader{}

// claimNudgeDropinBody is true when a nudge drop-in sets nothing but the
// empty IPAddressAllow= reset in the [Service] section: comments and
// blank lines aside, exactly those two lines. An empty reset of the
// unit's own allow cannot widen anything; any other content is refused.
func claimNudgeDropinBody(b []byte) bool {
	if len(b) > rootstate.MaxRecord {
		return false
	}
	var lines []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		lines = append(lines, line)
	}
	return slices.Equal(lines, []string{"[Service]", "IPAddressAllow="})
}

// claimDropinsBesidesNudge splits a unit's DropInPaths as systemctl show
// prints it (systemdShowList: a path under a unit name systemd escaped is
// quoted) and returns every drop-in but root's egress nudge, which it
// accepts only once, only at claimNudgeDropinPath and only with
// claimNudgeDropinBody's content (Task 14 review finding 1). The claim
// checks refuse whatever it returns, as they refused every extra drop-in
// before, and refuse a list systemd would not have printed.
func claimDropinsBesidesNudge(unit, dropins string) ([]string, error) {
	paths, err := systemdShowList(dropins)
	if err != nil {
		return nil, claimEffectiveRefusal{"dropins", os.ErrPermission}
	}
	nudge := claimNudgeDropinPath(unit)
	var rest []string
	seen := false
	for _, path := range paths {
		if path != nudge || seen {
			rest = append(rest, path)
			continue
		}
		seen = true
		body, err := readClaimNudgeDropin(path)
		if err != nil {
			return nil, claimEffectiveRefusal{"nudge-dropin", err}
		}
		if !claimNudgeDropinBody(body) {
			return nil, claimEffectiveRefusal{"nudge-dropin", os.ErrPermission}
		}
	}
	return rest, nil
}
