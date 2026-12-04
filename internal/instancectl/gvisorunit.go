package instancectl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/systemdshow"
)

const gvisorDropInName = "50-carlos-gvisor.conf"
const gvisorProbeUnit = "carlos-instance-gvisor-probe.service"
const gvisorProbeOutput = "/run/carlos-control/gvisor-probe.out"

type gvisorCommand struct {
	Args   []string
	Ignore bool
}

func gvisorCommands(pin execsandbox.RunscPin, host string, role Role) (map[string][]gvisorCommand, error) {
	id, err := GVisorID(host, role, 0)
	if err != nil {
		return nil, err
	}
	run, err := execsandbox.RunscRunArgs(pin, id)
	if role == RoleRun {
		// F9: the guest's stdout and stderr are the log socket, which
		// OpenFile= gives ExecStart as fd 3 (gvisorDropIn).
		run, err = execsandbox.RunscRunGuestLogArgs(pin, id)
	}
	if err != nil {
		return nil, err
	}
	runsc := execsandbox.RunscPath(pin)
	root := execsandbox.RunscRoot(id)
	commands := map[string][]gvisorCommand{
		"ExecStartPre": {{Args: []string{runsc, root, "delete", "-force", id}, Ignore: true}},
		"ExecStart":    {{Args: run}},
		"ExecStop":     {{Args: []string{runsc, root, "kill", id, "TERM"}, Ignore: true}},
		"ExecStopPost": {{Args: []string{runsc, root, "delete", "-force", id}}},
	}
	if role == RoleRun {
		commands["ExecStopPost"] = append([]gvisorCommand{{Args: []string{SystemBinary, "instance-exit", "--sandbox=gvisor", "run", provision.InstanceID(host)}}}, commands["ExecStopPost"]...)
	}
	return commands, nil
}

// gvisorGuestLog is the run's log socket, the activator's listener for
// the guest's stdout and stderr (provision.LogSocket). systemd shows an
// OpenFile= entry with no name and no options as its bare path.
func gvisorGuestLog(host string) string {
	return provision.LogSocket(host, string(RoleRun))
}

// gvisorView is the unit's allowlisted host view (F4 rounds 1 and 2,
// execsandbox.GVisorView): the pinned runsc set, its own runsc state,
// bundle and skeleton, the source of every bind in its bundle's layout
// (the platform binary, the app's resolved executable, its prepared live
// directory and its two instance directories), and, for a run, the
// platform binary its exit hook runs.
func gvisorView(pin execsandbox.RunscPin, host string, role Role, layout execsandbox.MountLayout) (execsandbox.GVisorView, error) {
	id, err := GVisorID(host, role, 0)
	if err != nil {
		return execsandbox.GVisorView{}, err
	}
	var hooks []string
	if role == RoleRun {
		hooks = []string{SystemBinary}
	}
	return execsandbox.NewGVisorView(id, pin, layout, hooks)
}

// gvisorLayout is the bundle layout root derives for the unit now, the
// same derivation the bundle's writer and verifier use.
func (s *Server) gvisorLayout(host string, role Role) (execsandbox.MountLayout, error) {
	layout := s.gvisorBundleLayout
	if s.gvisorBundleTestOps != nil {
		layout = s.gvisorBundleTestOps.layout
	}
	_, l, err := layout(host, role, 0)
	return l, err
}

func gvisorUnitProperties(host string, role Role) map[string]string {
	p := execsandbox.GVisorHardening()
	// F4 round 1: no IP allow of the unit's own, and no systemd-made
	// runtime directory (each container's runsc state is root's
	// execsandbox.StateDir, bound by the view).
	for k, v := range map[string]string{"User": "root", "Group": "root", "Type": "exec", "KillMode": "mixed", "KillSignal": "18", "Restart": "no", "TimeoutStopUSec": "20s", "NeedDaemonReload": "no", "RuntimeDirectory": "", "IPAddressAllow": "", "OOMPolicy": "kill"} {
		p[k] = v
	}
	p["ProtectHome"] = "yes"
	// F9: runsc and every hook write to the journal; only ExecStart gets
	// the tenant's log socket, through OpenFile=, for the guest.
	p["StandardOutput"] = "journal"
	p["StandardError"] = "journal"
	p["OpenFile"] = gvisorGuestLog(host)
	p["Slice"] = SliceName(host)
	p["BindsTo"] = "carlos-edge.service"
	p["Requires"] = "data-instances.mount run-carlos-instances.mount run-carlos-logs.mount"
	p["After"] = "carlos-edge.service data-instances.mount run-carlos-instances.mount run-carlos-logs.mount"
	if role == roleProbe {
		p["Slice"] = "carlos-instances.slice"
		p["BindsTo"] = ""
		p["Requires"] = "data-instances.mount run-carlos-instances.mount"
		p["After"] = p["Requires"]
		p["RuntimeMaxUSec"] = "30s"
		p["StandardOutput"] = "append"
		p["OpenFile"] = ""
	}
	small, _ := cgroup.SizeByName("small")
	physical := execsandbox.Physical(small.Limit)
	p["MemoryMax"] = strconv.FormatInt(physical.MemoryMax, 10)
	p["MemoryHigh"] = strconv.FormatInt(cgroup.HighOf(physical.MemoryMax), 10)
	p["MemorySwapMax"] = p["MemoryMax"]
	p["TasksMax"] = strconv.FormatInt(execsandbox.PhysicalTasks(256), 10)
	p["CPUWeight"] = "50"
	p["CPUQuotaPerSecUSec"] = "500ms"
	p["IOWeight"] = "50"
	return p
}

func gvisorDropIn(pin execsandbox.RunscPin, host string, role Role, layout execsandbox.MountLayout) (string, error) {
	commands, err := gvisorCommands(pin, host, role)
	if err != nil {
		return "", err
	}
	view, err := gvisorView(pin, host, role, layout)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("[Service]\n")
	if role == roleProbe {
		b.WriteString("StandardOutput=append:" + gvisorProbeOutput + "\nStandardError=journal\n")
	} else {
		b.WriteString("StandardOutput=journal\nStandardError=journal\nOpenFile=" + gvisorGuestLog(host) + "\n")
	}
	b.WriteString(view.DropIn())
	for _, key := range []string{"ExecStartPre", "ExecStart", "ExecStop", "ExecStopPost"} {
		fmt.Fprintf(&b, "%s=\n", key)
		for _, cmd := range commands[key] {
			prefix := ""
			if cmd.Ignore {
				prefix = "-"
			}
			fmt.Fprintf(&b, "%s=%s%s\n", key, prefix, strings.Join(cmd.Args, " "))
		}
	}
	small, _ := cgroup.SizeByName("small")
	b.WriteString(tierLines(execsandbox.Physical(small.Limit)))
	fmt.Fprintf(&b, "TasksMax=%d\nCPUWeight=50\nCPUQuota=50%%\nIOWeight=50\n", execsandbox.PhysicalTasks(256))
	return b.String(), nil
}

// systemctl encodes one command as a record. Paths and arguments in this
// contract contain no whitespace or escapes; reject either in the readback.
func parseGVisorCommands(raw string) ([]gvisorCommand, error) {
	var result []gvisorCommand
	for strings.TrimSpace(raw) != "" {
		raw = strings.TrimSpace(raw)
		if !strings.HasPrefix(raw, "{ ") {
			return nil, execsandbox.ErrRunsc
		}
		end := strings.Index(raw, " }")
		if end < 0 {
			return nil, execsandbox.ErrRunsc
		}
		fields := strings.Split(raw[2:end], " ; ")
		if len(fields) < 3 {
			return nil, execsandbox.ErrRunsc
		}
		path, ok := strings.CutPrefix(fields[0], "path=")
		if !ok {
			return nil, execsandbox.ErrRunsc
		}
		argv, ok := strings.CutPrefix(fields[1], "argv[]=")
		if !ok || strings.ContainsAny(argv, "\\\"'\t\n\r") {
			return nil, execsandbox.ErrRunsc
		}
		args := strings.Split(argv, " ")
		if len(args) == 0 || args[0] != path || slices.Contains(args, "") {
			return nil, execsandbox.ErrRunsc
		}
		ignore, ok := strings.CutPrefix(fields[2], "ignore_errors=")
		if !ok || (ignore != "yes" && ignore != "no") {
			return nil, execsandbox.ErrRunsc
		}
		result = append(result, gvisorCommand{Args: args, Ignore: ignore == "yes"})
		raw = raw[end+2:]
	}
	return result, nil
}

func gvisorUnitShown(out, host string, role Role, pin execsandbox.RunscPin, layout execsandbox.MountLayout) error {
	got, parseErr := gvisorShow(out)
	if parseErr != nil {
		return parseErr
	}
	for _, key := range []string{"ExecCondition", "ExecStartPost", "ExecReload"} {
		if got[key] != "" {
			return fmt.Errorf("%w: unexpected %s", execsandbox.ErrRunsc, key)
		}
	}
	for key, want := range gvisorUnitProperties(host, role) {
		value, present := got[key]
		if !present && want != "" {
			return fmt.Errorf("%w: missing %s", execsandbox.ErrRunsc, key)
		}
		if key == "After" || key == "Requires" || key == "BindsTo" {
			// systemd adds implicit dependencies; every explicit dependency is required.
			dependencies, err := systemdshow.List(value)
			if err != nil {
				return fmt.Errorf("%w: %s: %v", execsandbox.ErrRunsc, key, err)
			}
			for _, dependency := range strings.Fields(want) {
				if !slices.Contains(dependencies, dependency) {
					return fmt.Errorf("%w: %s", execsandbox.ErrRunsc, key)
				}
			}
			if want == "" && value != "" {
				return fmt.Errorf("%w: %s", execsandbox.ErrRunsc, key)
			}
		} else if value != want && !(execsandbox.GVisorHardeningSet(key) && execsandbox.GVisorHardeningShown(key, value)) {
			// systemd reads the IP deny back in either order, and the
			// syscall filter is held to its contract, not one expansion.
			return fmt.Errorf("%w: %s", execsandbox.ErrRunsc, key)
		}
	}
	view, err := gvisorView(pin, host, role, layout)
	if err != nil {
		return err
	}
	if err = view.Shown(func(key string) string { return got[key] }); err != nil {
		return fmt.Errorf("%w: %v", execsandbox.ErrRunsc, err)
	}
	commands, err := gvisorCommands(pin, host, role)
	if err != nil {
		return err
	}
	for key, want := range commands {
		actual, err := parseGVisorCommands(got[key])
		if err != nil || len(actual) != len(want) {
			return fmt.Errorf("%w: %s", execsandbox.ErrRunsc, key)
		}
		for i := range want {
			if actual[i].Ignore != want[i].Ignore || !slices.Equal(actual[i].Args, want[i].Args) {
				return fmt.Errorf("%w: %s argv", execsandbox.ErrRunsc, key)
			}
		}
	}
	return nil
}

func (s *Server) prepareGVisorUnit(ctx context.Context, host string, role Role) error {
	if s.DropInDir == "" {
		return execsandbox.ErrConfig
	}
	pin, err := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	if err != nil {
		return err
	}
	unit := GVisorUnitName(host)
	if role == roleProbe {
		unit = gvisorProbeUnit
	}
	id, _, err := s.writeGVisorBundle(host, role, 0)
	if err != nil {
		return err
	}
	layout, err := s.gvisorLayout(host, role)
	if err != nil {
		return err
	}
	body, err := gvisorDropIn(pin, host, role, layout)
	if err != nil {
		return err
	}
	if s.gvisorBundleTestOps == nil {
		err = execsandbox.EnsureStateDir(id)
	} else if s.gvisorBundleTestOps.state != nil {
		err = s.gvisorBundleTestOps.state(id)
	}
	if err != nil {
		return err
	}
	if err = s.writeDropIn(unit, gvisorDropInName, body); err != nil {
		return err
	}
	_, err = s.Systemctl(ctx, "daemon-reload")
	return err
}

func (s *Server) assertGVisorUnit(ctx context.Context, host, unit string) error {
	role := RoleRun
	if host == ProbeDirName && unit == gvisorProbeUnit {
		role = roleProbe
	} else if unit == "" || unit != GVisorUnitName(host) {
		return execsandbox.ErrRole
	}
	if err := s.gvisorPrerequisites(ctx); err != nil {
		return err
	}
	pin, err := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	if err != nil {
		return err
	}
	// The inherited IP policy first (F4 round 1): the unit's own
	// IPAddressAllow= is in its readback below, its slices' are here.
	slice := SliceName(host)
	if role == roleProbe {
		slice = InstancesSlice
	}
	if err := s.clearGVisorAllows(ctx, slice); err != nil {
		return err
	}
	properties := gvisorUnitProperties(host, role)
	keys := []string{"ExecStartPre", "ExecStart", "ExecStop", "ExecStopPost", "ExecCondition", "ExecStartPost", "ExecReload", "BindPaths", "BindReadOnlyPaths", "ReadWritePaths"}
	for key := range properties {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out, err := s.Systemctl(ctx, "show", unit, "-p", strings.Join(keys, ","))
	if err != nil {
		return err
	}
	layout, err := s.gvisorLayout(host, role)
	if err != nil {
		return err
	}
	if err = gvisorUnitShown(out, host, role, pin, layout); err != nil {
		return err
	}
	if s.gvisorBundleTestOps != nil {
		err = s.gvisorBundleTestOps.verify(host, role, 0)
	} else {
		err = s.verifyGVisorBundle(host, role, 0)
	}
	if err != nil {
		return err
	}
	source, err := s.Systemctl(ctx, "cat", "--no-pager", unit)
	if err != nil {
		return err
	}
	if err = gvisorCommandSource(source, host, role, pin); err != nil {
		return err
	}
	if role == roleProbe {
		return gvisorProbeOutputShown(source)
	}
	out, err = s.Systemctl(ctx, "show", SliceName(host), "-p", "MemoryMax,MemoryHigh,MemorySwapMax,TasksMax,CPUWeight,CPUQuotaPerSecUSec,IOWeight")
	if err != nil {
		return err
	}
	if err = demoSizeShown(out, execsandbox.FamilyGVisor); err != nil {
		return err
	}
	if _, err := s.Systemctl(ctx, "start", SliceName(host)); err != nil {
		return err
	}
	return s.demoCgroupReadback(host, unit, true)
}

// systemd 257 exposes the output mode over D-Bus, but not its file path.
// Check the final source directive after the successful daemon reload too.
func gvisorProbeOutputShown(source string) error {
	section, output := "", ""
	for _, line := range strings.Split(source, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasSuffix(line, "\\") {
			return errGVisorProbe
		}
		if strings.HasPrefix(line, "[") {
			section = line
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if ok && section == "[Service]" && strings.TrimSpace(key) == "StandardOutput" {
			output = strings.TrimSpace(value)
		}
	}
	if output != "append:"+gvisorProbeOutput {
		return errGVisorProbe
	}
	return nil
}

func (s *Server) finishPreviousGVisorRun(ctx context.Context, host, unit string) error {
	if s.DropInDir == "" {
		return execsandbox.ErrConfig
	}
	if _, err := os.Lstat(filepath.Join(s.DropInDir, unit+".d", gvisorDropInName)); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return s.stopAndProveRun(ctx, host, unit)
}

// systemctl prints one property line per command, including repeated keys.
func gvisorShow(out string) (map[string]string, error) {
	result := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if previous, present := result[key]; present {
			if !strings.HasPrefix(key, "Exec") {
				return nil, execsandbox.ErrRunsc
			}
			result[key] = previous + " " + strings.TrimSpace(value)
		} else {
			result[key] = strings.TrimSpace(value)
		}
	}
	return result, nil
}

// The textual argv[] display joins arguments with spaces. Checking the exact
// source directives too rejects quoting or expansion that loses boundaries there.
func gvisorCommandSource(source, host string, role Role, pin execsandbox.RunscPin) error {
	commands, err := gvisorCommands(pin, host, role)
	if err != nil {
		return err
	}
	actual := map[string][]string{}
	section := ""
	for _, line := range strings.Split(source, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasSuffix(line, "\\") || strings.HasPrefix(line, ".include") {
			return execsandbox.ErrRunsc
		}
		if strings.HasPrefix(line, "[") {
			section = line
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if !ok || section != "[Service]" || !strings.HasPrefix(key, "Exec") {
			continue
		}
		if value == "" {
			actual[key] = nil
		} else {
			actual[key] = append(actual[key], value)
		}
	}
	for _, key := range []string{"ExecStartPre", "ExecStart", "ExecStartPost", "ExecStop", "ExecStopPost", "ExecCondition", "ExecReload"} {
		var expected []string
		for _, command := range commands[key] {
			prefix := ""
			if command.Ignore {
				prefix = "-"
			}
			expected = append(expected, prefix+strings.Join(command.Args, " "))
		}
		if !slices.Equal(actual[key], expected) {
			return fmt.Errorf("%w: %s source", execsandbox.ErrRunsc, key)
		}
	}
	return nil
}

// clearGVisorAllows makes sure no IP allow reaches a gVisor unit from its
// slices (F4 round 1). Allows are added up a unit's slice chain and beat
// its IPAddressDeny=any, so a resolver allow the native probe left on
// carlos-instances.slice, or an egress allow on a host slice, from before a
// switch to gVisor, would open those addresses to runsc. The two slices
// the platform writes allows on are reset when they hold one; every other
// ancestor must hold none, and every one must read back empty.
//
// Drain first (round 2, ruling 1): those allows are the native family's
// own policy while any native unit still runs, so nothing is reset until
// that family is proven drained. An undrained box refuses here with no
// slice changed.
func (s *Server) clearGVisorAllows(ctx context.Context, slice string) error {
	if err := s.assertSandboxDrain(ctx); err != nil {
		return err
	}
	chain, err := execsandbox.SliceChain(slice)
	if err != nil {
		return err
	}
	for _, name := range chain {
		allow, err := s.sliceAllow(ctx, name)
		if err != nil {
			return err
		}
		if allow == "" {
			continue
		}
		owned := name == InstancesSlice || name == slice && strings.HasPrefix(name, "carlos-instances-")
		if !owned {
			return fmt.Errorf("%w: %s allows %s", execsandbox.ErrRunsc, name, allow)
		}
		if out, err := s.Systemctl(ctx, "set-property", "--runtime", name, "IPAddressAllow="); err != nil {
			return fmt.Errorf("%w: %s: set-property: %s %v", execsandbox.ErrRunsc, name, strings.TrimSpace(out), err)
		}
		s.logf("instance-control: gvisor: cleared IPAddressAllow=%s on %s", allow, name)
		if allow, err = s.sliceAllow(ctx, name); err != nil {
			return err
		}
		if allow != "" {
			return fmt.Errorf("%w: %s still allows %s", execsandbox.ErrRunsc, name, allow)
		}
	}
	return nil
}

// sliceAllow is one slice's own IPAddressAllow= (systemd shows a slice's
// own entries, never its parents'); -p always prints the line.
func (s *Server) sliceAllow(ctx context.Context, slice string) (string, error) {
	out, err := s.Systemctl(ctx, "show", "-p", "IPAddressAllow", "--", slice)
	if err != nil {
		return "", err
	}
	allow, ok := parseShow(out)["IPAddressAllow"]
	if !ok {
		return "", fmt.Errorf("%w: %s: no IPAddressAllow readback", execsandbox.ErrRunsc, slice)
	}
	return allow, nil
}
