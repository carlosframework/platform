package demobuild

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/systemdshow"
)

func (w *Worker) buildMountLayout(l buildLayout) (execsandbox.MountLayout, error) {
	expected, err := layoutFor(w.root, l.dir, execsandbox.FamilyGVisor)
	if err != nil || expected != l {
		return execsandbox.MountLayout{}, ErrBuild
	}
	return execsandbox.NewMountLayout(gvisorBuildBinds(l, w.cfg.ToolchainDir))
}

// gvisorBuildBinds is what the build guest mounts: the toolchain and the
// source read-only, the workspace's four directories read-write.
func gvisorBuildBinds(l buildLayout, toolchain string) []execsandbox.BindMount {
	binds := []execsandbox.BindMount{{Destination: "/opt/carlos/demo-toolchain", Source: toolchain, ReadOnly: true}, {Destination: "/work/src", Source: l.work + "/src", ReadOnly: true}}
	for _, name := range []string{"out", "tmp", "home", "cache"} {
		binds = append(binds, execsandbox.BindMount{Destination: "/work/" + name, Source: l.work + "/" + name})
	}
	return binds
}

func (w *Worker) gvisorBuildBundle(l buildLayout) ([]byte, error) {
	mounts, err := w.buildMountLayout(l)
	if err != nil {
		return nil, err
	}
	mask := uint32(0077)
	spec := execsandbox.Spec{Version: "1.0.2", Root: execsandbox.Root{Path: execsandbox.RootfsDir(l.id), Readonly: true}, Mounts: mounts.Mounts, Linux: execsandbox.Linux{Namespaces: execsandbox.PrivateNamespaces()}, Process: execsandbox.Process{
		User: execsandbox.User{UID: 65534, GID: 65534, AdditionalGids: []uint32{}, Umask: &mask},
		Args: []string{"/opt/carlos/demo-toolchain/bin/go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-o", "/work/out/app", "."},
		Env:  append(BuildEnvironment(), "GOMEMLIMIT=966367638"), Cwd: "/work/src", Capabilities: execsandbox.EmptyCapabilities(), NoNewPrivileges: true,
		Rlimits: []execsandbox.Rlimit{{Type: "RLIMIT_FSIZE", Soft: 33554432, Hard: 33554432}},
	}}
	return json.Marshal(spec)
}

func (w *Worker) writeGVisorBuildBundle(l buildLayout) error {
	mounts, err := w.buildMountLayout(l)
	if err != nil {
		return err
	}
	raw, err := w.gvisorBuildBundle(l)
	if err != nil {
		return err
	}
	if err = execsandbox.WriteRootfs(l.id, mounts); err != nil {
		return err
	}
	if err = execsandbox.WriteBundle(l.id, raw); err != nil {
		return err
	}
	return execsandbox.EnsureStateDir(l.id)
}

// gvisorBuildView is the build unit's allowlisted host view (F4 rounds 1
// and 2, execsandbox.GVisorView): the pinned runsc set, its own runsc
// state, bundle and skeleton, and the sources its guest mounts (the
// workspace's four writable directories, its source and the toolchain).
// No other job's workspace, nothing else under /opt, /run or /var.
func gvisorBuildView(l buildLayout, toolchain string) (execsandbox.GVisorView, error) {
	pin, err := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	if err != nil {
		return execsandbox.GVisorView{}, err
	}
	layout, err := execsandbox.NewMountLayout(gvisorBuildBinds(l, toolchain))
	if err != nil {
		return execsandbox.GVisorView{}, err
	}
	return execsandbox.NewGVisorView(l.id, pin, layout, nil)
}

// Only directories in the mounted view receive guest ownership. Never walk the
// backing trees or chown cache files: doing so would copy the warm cache up.
func ownBuildDirectories(l buildLayout, chown func(*os.File, int, int) error) error {
	own := func(path string) error {
		f, err := instancefs.OpenDirBeneath(l.work, strings.TrimPrefix(path, l.work+"/"))
		if err != nil {
			return err
		}
		defer f.Close()
		if err = chown(f, 65534, 65534); err != nil {
			return err
		}
		return f.Chmod(0700)
	}
	for _, name := range []string{"out", "tmp", "home"} {
		if err := own(filepath.Join(l.work, name)); err != nil {
			return err
		}
	}
	return filepath.WalkDir(l.cache, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return ErrBuild
		}
		if d.IsDir() {
			return own(path)
		}
		return nil
	})
}

type buildCommand struct {
	args   []string
	ignore bool
}

func gvisorBuildCommands(l buildLayout) (map[string][]buildCommand, error) {
	pin, err := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	if err != nil {
		return nil, err
	}
	// F9 R1: the guest's stdout and stderr are the diagnostics file, which
	// OpenFile= gives ExecStart alone as fd 3 (gvisorBuildDropIn).
	run, err := execsandbox.RunscRunGuestLogArgs(pin, l.id)
	if err != nil {
		return nil, ErrBuild
	}
	path := execsandbox.RunscPath(pin)
	root := execsandbox.RunscRoot(l.id)
	return map[string][]buildCommand{
		"ExecStartPre": {{[]string{path, root, "delete", "-force", l.id}, true}},
		"ExecStart":    {{run, false}},
		"ExecStopPost": {{[]string{path, root, "delete", "-force", l.id}, true}},
	}, nil
}

var buildCommandKeys = []string{"ExecCondition", "ExecStartPre", "ExecStart", "ExecStartPost", "ExecReload", "ExecStop", "ExecStopPost"}

func buildCommandLine(c buildCommand) string {
	prefix := ""
	if c.ignore {
		prefix = "-"
	}
	return prefix + strings.Join(c.args, " ")
}
func gvisorBuildDropIn(l buildLayout, toolchain string) (string, error) {
	commands, err := gvisorBuildCommands(l)
	if err != nil {
		return "", err
	}
	view, err := gvisorBuildView(l, toolchain)
	if err != nil {
		return "", ErrBuild
	}
	// The diagnostics file reaches the demo API's visitor, so only the
	// guest writes to it (F9 R1): runsc and its hooks write to the unit's
	// journal, and OpenFile= opens the file for ExecStart alone, for
	// appending (gvisorBuildOpenFile).
	var b strings.Builder
	fmt.Fprintf(&b, "[Unit]\nBindsTo=%s %s carlos-instance-control.service\nAfter=%s %s carlos-instance-control.service\n[Service]\nStandardOutput=journal\nStandardError=journal\nOpenFile=%s\n%s", l.workMount, l.cacheMount, l.workMount, l.cacheMount, gvisorBuildOpenFile(l), view.DropIn())
	for _, key := range buildCommandKeys {
		fmt.Fprintf(&b, "%s=\n", key)
		for _, cmd := range commands[key] {
			fmt.Fprintf(&b, "%s=%s\n", key, buildCommandLine(cmd))
		}
	}
	return b.String(), nil
}

// gvisorBuildDiagnostics is the build's diagnostics file, the guest's
// stdout and stderr.
func gvisorBuildDiagnostics(l buildLayout) string { return l.work + "/diagnostics" }

// gvisorBuildOpenFile is the unit's OpenFile= entry for the diagnostics
// file: no name, opened for appending (F9 R2, Fable P2). runsc imports the
// descriptor once for each of the guest's fds 1 and 2, each with its own
// offset, so without O_APPEND the guest's stdout and stderr write over
// each other; with it every write goes to the end. systemd shows the
// entry as it is written here.
func gvisorBuildOpenFile(l buildLayout) string { return gvisorBuildDiagnostics(l) + "::append" }

func gvisorBuildProperties(l buildLayout) map[string]string {
	p := execsandbox.GVisorHardening()
	for key, value := range map[string]string{
		"Type": "exec", "RemainAfterExit": "yes", "User": "root", "Group": "root", "DynamicUser": "no", "Restart": "no", "KillMode": "control-group", "RuntimeMaxUSec": "3min", "TimeoutStopUSec": "5s", "SendSIGKILL": "yes", "OOMPolicy": "kill",
		"MemoryMax": "1107296256", "MemoryHigh": "996566625", "MemorySwapMax": "0", "TasksMax": "192", "CPUQuotaPerSecUSec": "500ms", "CPUWeight": "10", "LimitFSIZE": "infinity", "LimitFSIZESoft": "infinity", "UMask": "0077",
		"Slice": "carlos-demo-builds.slice", "StandardInput": "null", "StandardOutput": "journal", "StandardError": "journal", "OpenFile": gvisorBuildOpenFile(l), "RuntimeDirectory": "", "NeedDaemonReload": "no",
		"IPAddressAllow": "", "RootDirectory": "", "RootImage": "",
	} {
		p[key] = value
	}
	return p
}

func (w *Worker) assertGVisorBuildUnit(ctx context.Context, l buildLayout) error {
	// The inherited IP policy (F4 round 1): an allow anywhere up the slice
	// chain beats the unit's IPAddressDeny=any. Nothing of the platform's
	// writes one here, so any is refused.
	chain, err := execsandbox.SliceChain(gvisorBuildProperties(l)["Slice"])
	if err != nil {
		return fmt.Errorf("slice-chain: %w", err)
	}
	for _, slice := range chain {
		out, err := systemctl(ctx, "show", "-p", "IPAddressAllow", "--", slice)
		if err != nil {
			return fmt.Errorf("systemctl-show: %w", err)
		}
		if strings.TrimSpace(out) != "IPAddressAllow=" {
			return fmt.Errorf("%w: %s IPAddressAllow readback %q", ErrBuild, slice, out)
		}
	}
	want := gvisorBuildProperties(l)
	keys := append([]string{}, buildCommandKeys...)
	keys = append(keys, "BindsTo", "After", "ReadWritePaths", "BindPaths", "BindReadOnlyPaths")
	for key := range want {
		keys = append(keys, key)
	}
	out, err := systemctl(ctx, "show", l.unit, "-p", strings.Join(keys, ","))
	if err != nil {
		return fmt.Errorf("systemctl-show: %w", err)
	}
	if err = gvisorBuildShown(out, l, w.cfg.ToolchainDir); err != nil {
		return fmt.Errorf("unit-readback: %w", err)
	}
	source, err := systemctl(ctx, "cat", "--no-pager", l.unit)
	if err != nil {
		return fmt.Errorf("systemctl-cat: %w", err)
	}
	if err = gvisorBuildSource(source, l); err != nil {
		return fmt.Errorf("unit-source: %w", err)
	}
	raw, err := execsandbox.ReadBundle(l.id)
	if err != nil {
		return fmt.Errorf("read-bundle: %w", err)
	}
	expected, err := w.gvisorBuildBundle(l)
	if err != nil {
		return fmt.Errorf("expected-bundle: %w", err)
	}
	if err = execsandbox.CompareBundle(raw, expected); err != nil {
		return fmt.Errorf("compare-bundle: %w", err)
	}
	mounts, err := w.buildMountLayout(l)
	if err != nil {
		return fmt.Errorf("mount-layout: %w", err)
	}
	return execsandbox.VerifyRootfs(l.id, mounts)
}

func gvisorBuildShown(out string, l buildLayout, toolchain string) error {
	got := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if _, present := got[key]; present {
			return fmt.Errorf("%w: duplicate property %s", ErrBuild, key)
		}
		got[key] = value
	}
	for key, want := range gvisorBuildProperties(l) {
		value, ok := got[key]
		// systemd reads the IP deny back in either order, and the syscall
		// filter is held to its contract, not one expansion.
		same := value == want || execsandbox.GVisorHardeningSet(key) && execsandbox.GVisorHardeningShown(key, value)
		if !ok && want != "" || !same {
			return fmt.Errorf("%w: %s got %q want %q present=%t", ErrBuild, key, value, want, ok)
		}
	}
	for _, key := range []string{"BindsTo", "After"} {
		dependencies, err := systemdshow.List(got[key])
		if err != nil {
			return fmt.Errorf("%w: %s: %v", ErrBuild, key, err)
		}
		for _, unit := range []string{l.workMount, l.cacheMount, "carlos-instance-control.service"} {
			if !slices.Contains(dependencies, unit) {
				return fmt.Errorf("%w: %s=%q missing %q", ErrBuild, key, got[key], unit)
			}
		}
	}
	view, err := gvisorBuildView(l, toolchain)
	if err != nil {
		return ErrBuild
	}
	if err = view.Shown(func(key string) string { return got[key] }); err != nil {
		return fmt.Errorf("%w: %v: BindPaths=%q BindReadOnlyPaths=%q ReadWritePaths=%q", ErrBuild, err, got["BindPaths"], got["BindReadOnlyPaths"], got["ReadWritePaths"])
	}
	commands, err := gvisorBuildCommands(l)
	if err != nil {
		return err
	}
	for _, key := range buildCommandKeys {
		raw, present := got[key]
		if !present && len(commands[key]) != 0 {
			return fmt.Errorf("%w: missing %s", ErrBuild, key)
		}
		for _, cmd := range commands[key] {
			ignore := "no"
			if cmd.ignore {
				ignore = "yes"
			}
			prefix := "{ path=" + cmd.args[0] + " ; argv[]=" + strings.Join(cmd.args, " ") + " ; ignore_errors=" + ignore + " ; "
			if !strings.HasPrefix(raw, prefix) {
				return fmt.Errorf("%w: %s got %q want prefix %q", ErrBuild, key, raw, prefix)
			}
			end := strings.Index(raw[len(prefix):], " }")
			if end < 0 {
				return fmt.Errorf("%w: %s unterminated command %q", ErrBuild, key, raw)
			}
			raw = strings.TrimSpace(raw[len(prefix)+end+2:])
		}
		if raw != "" {
			return fmt.Errorf("%w: %s extra command %q", ErrBuild, key, raw)
		}
	}
	return nil
}

// Check exact source arguments too: systemctl's argv display loses quoting.
// The source also says which StandardOutput= and OpenFile= lines are in
// force: the last StandardOutput= wins, and an empty OpenFile= clears the
// list before it, as systemd reads them.
func gvisorBuildSource(source string, l buildLayout) error {
	commands, err := gvisorBuildCommands(l)
	if err != nil {
		return err
	}
	actual := map[string][]string{}
	var files []string
	output, section := "", ""
	for _, line := range strings.Split(source, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasSuffix(line, "\\") || strings.HasPrefix(line, ".include") {
			return fmt.Errorf("%w: unsupported unit source line %q", ErrBuild, line)
		}
		if strings.HasPrefix(line, "[") {
			section = line
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || section != "[Service]" {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key == "StandardOutput" {
			output = value
		}
		if key == "OpenFile" {
			if value == "" {
				files = nil
			} else {
				files = append(files, value)
			}
		}
		if strings.HasPrefix(key, "Exec") {
			if value == "" {
				actual[key] = nil
			} else {
				actual[key] = append(actual[key], value)
			}
		}
	}
	if output != "journal" {
		return fmt.Errorf("%w: StandardOutput got %q want %q", ErrBuild, output, "journal")
	}
	if want := []string{gvisorBuildOpenFile(l)}; !slices.Equal(files, want) {
		return fmt.Errorf("%w: OpenFile got %q want %q", ErrBuild, files, want)
	}
	for _, key := range buildCommandKeys {
		var expected []string
		for _, cmd := range commands[key] {
			expected = append(expected, buildCommandLine(cmd))
		}
		if !slices.Equal(actual[key], expected) {
			return fmt.Errorf("%w: %s source got %q want %q", ErrBuild, key, actual[key], expected)
		}
		delete(actual, key)
	}
	if len(actual) != 0 {
		return fmt.Errorf("%w: unexpected source commands %v", ErrBuild, actual)
	}
	return nil
}

// Runtime log timestamps resemble file:line records. Keep compiler source
// records only, and retain the original raw-byte truncation signal. Since
// F9 R1 runsc and its hooks write to the unit's journal, not to this file;
// the filter stays as a second line.
func trimGVisorBuildDiagnostics(raw []byte) ([]Diagnostic, bool) {
	cut := len(raw) > diagnosticRawMax
	if cut {
		raw = raw[:diagnosticRawMax]
		if end := strings.LastIndexByte(string(raw), '\n'); end >= 0 {
			raw = raw[:end]
		} else {
			return nil, true
		}
	}
	var compiler strings.Builder
	for _, line := range strings.Split(string(raw), "\n") {
		file, _, ok := strings.Cut(line, ":")
		if ok && (strings.HasSuffix(file, ".go") || file == "go.mod" || file == "go.sum") {
			compiler.WriteString(line)
			compiler.WriteByte('\n')
		}
	}
	diagnostics, trimmed := TrimDiagnosticsWithStatus([]byte(compiler.String()))
	return diagnostics, cut || trimmed
}

// Overlay root attributes belong to the actual upper directory. Keep that
// directory inside a root-owned wrapper so chown of the mounted view cannot
// transfer ownership of cache-upper itself.
func cacheUpperDir(l buildLayout) string {
	upper := l.work + "/cache-upper"
	if l.family == execsandbox.FamilyGVisor {
		upper += "/view"
	}
	return upper
}
