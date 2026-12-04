package demobuild

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/systemd"
)

var unitRoot = "/run/systemd/system"
var buildCgroupRoot = "/sys/fs/cgroup/carlos.slice/carlos-demo.slice/carlos-demo-builds.slice"

type buildLayout struct {
	dir, work, cache, unit, workMount, cacheMount, id string
	family                                            execsandbox.Family
}

func layout(dir string) (buildLayout, error) { return layoutIn(BuildRoot, dir) }

func layoutIn(root, dir string) (buildLayout, error) {
	return layoutFor(root, dir, execsandbox.FamilySystemd)
}

func layoutFor(root, dir string, family execsandbox.Family) (buildLayout, error) {
	if family != execsandbox.FamilySystemd && family != execsandbox.FamilyGVisor {
		return buildLayout{}, ErrBuild
	}
	rel, err := filepath.Rel(root, dir)
	p := strings.Split(rel, string(filepath.Separator))
	if err != nil || len(p) != 2 || !ValidJobID(p[0]) {
		return buildLayout{}, ErrBuild
	}
	n, err := strconv.ParseUint(p[1], 10, 32)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != p[1] || filepath.Join(root, rel) != dir {
		return buildLayout{}, ErrBuild
	}
	id, _ := base64.RawURLEncoding.DecodeString(p[0])
	key := hex.EncodeToString(id) + "_" + p[1]
	l := buildLayout{dir: dir, work: dir + "/work", cache: dir + "/work/cache", unit: "carlos-demo-build@" + key + ".service"}
	l.family = family
	l.id = "build-" + key
	if family == execsandbox.FamilyGVisor {
		l.unit = "carlos-demo-build-gvisor@" + key + ".service"
	}
	l.workMount = mountName(l.work)
	l.cacheMount = mountName(l.cache)
	return l, nil
}

func mountName(p string) string {
	var b strings.Builder
	for _, c := range []byte(strings.TrimPrefix(p, "/")) {
		switch {
		case c == '/':
			b.WriteByte('-')
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "\\x%02x", c)
		}
	}
	return b.String() + ".mount"
}

var systemctl = func(ctx context.Context, args ...string) (string, error) {
	var b limitedLog
	c := systemd.Command(systemd.SystemctlAbsolute, args...)
	c.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "SYSTEMD_COLORS=0", "SYSTEMD_PAGER="}
	err := c.Run(ctx, &b, &b)
	if err != nil {
		err = fmt.Errorf("systemctl %v: %w: %s", args, err, strings.TrimSpace(string(b.b)))
	}
	return string(b.b), err
}

// systemctlCaptureLimit caps what the systemctl wrapper keeps of its
// output. Output of exactly this length may have been cut short.
const systemctlCaptureLimit = 128 * 1024

type limitedLog struct{ b []byte }

func (b *limitedLog) Write(p []byte) (int, error) {
	n := len(p)
	if room := systemctlCaptureLimit - len(b.b); room > 0 {
		b.b = append(b.b, p[:min(room, len(p))]...)
	}
	return n, nil
}

func writeUnit(name, content string) error {
	if strings.ContainsAny(name, "/\x00\r\n") {
		return ErrBuild
	}
	f, err := instancefs.OpenBeneath(unitRoot, name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

func (w *Worker) prepareUnit(ctx context.Context, dir string, src Source) (cleanup func() error, err error) {
	step := "layout"
	defer func() { err = buildFailure("prepareUnit."+step, err) }()
	l, err := layoutFor(w.root, dir, w.SandboxFamily())
	if err != nil {
		return nil, err
	}
	step = "open-root"
	r, err := instancefs.OpenRootBeneath(w.root, ".")
	if err != nil {
		return nil, err
	}
	defer r.Close()
	rel, _ := filepath.Rel(w.root, dir)
	step = "mkdir-job"
	if err = r.Mkdir(filepath.Dir(rel), 0700); err != nil {
		return nil, err
	}
	cleanup = func() error {
		cleanCtx, cancel := context.WithTimeout(context.Background(), BuildStopSeconds*time.Second)
		defer cancel()
		return w.cleanUnit(cleanCtx, l)
	}
	step = "mkdir-attempt"
	if err = r.Mkdir(rel, 0700); err != nil {
		return cleanup, err
	}
	step = "mkdir-work"
	if err = r.Mkdir(rel+"/work", 0700); err != nil {
		return cleanup, err
	}
	content := fmt.Sprintf("[Unit]\nBindsTo=carlos-instance-control.service\nAfter=carlos-instance-control.service\n[Mount]\nWhat=tmpfs\nWhere=%s\nType=tmpfs\nOptions=size=%d,mode=0755,nosuid,nodev,noexec\nTimeoutSec=5\n", l.work, WorkMax)
	step = "write-work-mount"
	if err = writeUnit(l.workMount, content); err != nil {
		return cleanup, err
	}
	step = "reload"
	if _, err = systemctl(ctx, "daemon-reload"); err != nil {
		return cleanup, err
	}
	step = "start-work-mount"
	if _, err = systemctl(ctx, "start", l.workMount); err != nil {
		return cleanup, err
	}
	step = "verify-work-mount"
	if err = verifyWorkMount(l.work, WorkMax); err != nil {
		return cleanup, err
	}
	step = "open-work"
	wr, err := instancefs.OpenRootBeneath(l.work, ".")
	if err != nil {
		return cleanup, err
	}
	defer wr.Close()
	step = "mkdir-work-directories"
	for _, d := range []string{"out", "tmp", "home", "cache", "cache-upper", "cache-work"} {
		mode := os.FileMode(0700)
		if l.family == execsandbox.FamilySystemd && (d == "out" || d == "tmp" || d == "home") {
			mode = 0777
		}
		if err = wr.Mkdir(d, mode); err != nil {
			return cleanup, err
		}
		if err = wr.Chmod(d, mode); err != nil {
			return cleanup, err
		}
	}
	step = "mkdir-cache-upper"
	if l.family == execsandbox.FamilyGVisor {
		if err = wr.Mkdir("cache-upper/view", 0700); err != nil {
			return cleanup, err
		}
	}
	step = "extract-source"
	if err = extractSource(l.work, src); err != nil {
		return cleanup, err
	}
	step = "create-diagnostics"
	d, err := instancefs.OpenBeneath(l.work, "diagnostics", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return cleanup, err
	}
	d.Close()
	content = fmt.Sprintf("[Unit]\nBindsTo=%s\nAfter=%s\n[Mount]\nWhat=overlay\nWhere=%s\nType=overlay\nOptions=lowerdir=%s/cache,upperdir=%s,workdir=%s/cache-work,nosuid,nodev,noexec\nTimeoutSec=5\n", l.workMount, l.workMount, l.cache, w.cfg.ToolchainDir, cacheUpperDir(l), l.work)
	step = "write-cache-mount"
	if err = writeUnit(l.cacheMount, content); err != nil {
		return cleanup, err
	}
	step = "reload"
	if _, err = systemctl(ctx, "daemon-reload"); err != nil {
		return cleanup, err
	}
	step = "start-cache-mount"
	if _, err = systemctl(ctx, "start", l.cacheMount); err != nil {
		return cleanup, err
	}
	// Only directories copy up. Seed bytes stay on the root-owned lower
	// mount; every writable cache file belongs to this private upper tree.
	step = "own-cache-directories"
	if l.family == execsandbox.FamilyGVisor {
		err = ownBuildDirectories(l, func(f *os.File, uid, gid int) error { return f.Chown(uid, gid) })
		if err == nil {
			step = "write-bundle"
			err = w.writeGVisorBuildBundle(l)
		}
		if err != nil {
			return cleanup, err
		}
	} else if err = chmodCacheDirs(l.cache, 0777); err != nil {
		return cleanup, err
	}
	step = "open-unit-root"
	ur, err := instancefs.OpenRootBeneath(unitRoot, ".")
	if err != nil {
		return cleanup, err
	}
	defer ur.Close()
	step = "mkdir-dropin"
	if err = ur.Mkdir(l.unit+".d", 0755); err != nil {
		return cleanup, err
	}
	drop := fmt.Sprintf("[Unit]\nBindsTo=%s %s carlos-instance-control.service\nAfter=%s %s carlos-instance-control.service\n[Service]\nBindPaths=%s:/work\nBindReadOnlyPaths=%s:/opt/carlos/demo-toolchain %s/src:/work/src\nStandardOutput=truncate:%s/diagnostics\nStandardError=inherit\n", l.workMount, l.cacheMount, l.workMount, l.cacheMount, l.work, w.cfg.ToolchainDir, l.work, l.work)
	if l.family == execsandbox.FamilyGVisor {
		step = "render-dropin"
		drop, err = gvisorBuildDropIn(l, w.cfg.ToolchainDir)
		if err != nil {
			return cleanup, err
		}
	}
	step = "create-dropin"
	f, err := instancefs.OpenBeneath(unitRoot, l.unit+".d/50-job.conf", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return cleanup, err
	}
	step = "write-dropin"
	_, err = f.WriteString(drop)
	err = errors.Join(err, f.Close())
	if err != nil {
		return cleanup, err
	}
	step = "reload"
	if _, err = systemctl(ctx, "daemon-reload"); err != nil {
		return cleanup, err
	}
	step = "assert-unit"
	if err = w.assertUnit(ctx, l); err != nil {
		return cleanup, err
	}
	return cleanup, nil
}

func (w *Worker) runUnit(ctx context.Context, dir string, lock Lock) (output BuildOutput, err error) {
	step := "layout"
	defer func() { err = buildFailure("runUnit."+step, err) }()
	l, err := layoutFor(w.root, dir, w.SandboxFamily())
	if err != nil {
		return BuildOutput{}, err
	}
	i := &runInvocation{family: l.family, dir: l.work, startWait: func(ctx context.Context) (err error) {
		step := "assert-unit"
		defer func() { err = buildFailure("runUnit."+step, err) }()
		if err := w.assertUnit(ctx, l); err != nil {
			return err
		}
		if l.family == execsandbox.FamilyGVisor {
			step = "runtime-proof"
			if err := w.proof(ctx); err != nil {
				return err
			}
			step = "open-work"
			r, err := instancefs.OpenRootBeneath(l.work, ".")
			if err != nil {
				return err
			}
			step = "remove-diagnostics"
			err = r.Remove("diagnostics")
			if err != nil && !os.IsNotExist(err) {
				r.Close()
				return err
			}
			// OpenFile= opens the file and never creates it (F9 R1):
			// the guest gets a fresh, empty one, root's own.
			step = "create-diagnostics"
			d, err := r.OpenFile("diagnostics", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			r.Close()
			if err != nil {
				return err
			}
			d.Close()
		}
		step = "start"
		if _, err := systemctl(ctx, "start", "--no-block", l.unit); err != nil {
			return err
		}
		step = "wait"
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
				out, e := systemctl(ctx, "show", l.unit, "-p", "ActiveState,SubState,Result,ExecMainCode,ExecMainStatus,ExecMainStartTimestampMonotonic")
				if e != nil {
					return e
				}
				m := showProperties(out)
				if m["ActiveState"] == "failed" {
					step = "result"
					return fmt.Errorf("%w: %s", ErrBuild, strings.TrimSpace(out))
				}
				if m["SubState"] == "exited" && m["ExecMainStartTimestampMonotonic"] != "0" && m["ExecMainStartTimestampMonotonic"] != "" {
					return buildExitShown(out, l.family)
				}
			}
		}
	}, stop: func() error { return stopBuild(l) }}
	step = "execute"
	return Run(context.WithValue(ctx, runContextKey{}, i), l.work, lock)
}

func stopBuild(l buildLayout) error {
	ctx, cancel := context.WithTimeout(context.Background(), BuildStopSeconds*time.Second)
	defer cancel()
	return stopBuildContext(ctx, l)
}

func stopBuildContext(ctx context.Context, l buildLayout) error {
	if l.family == execsandbox.FamilyGVisor && gvisorBuildNeverLoaded(ctx, l.unit) {
		return nil
	}
	out, err := systemctl(ctx, "show", l.unit, "-p", "ActiveState,SubState,MainPID,ControlPID,LoadState,Job")
	if err != nil {
		return fmt.Errorf("show %s: %w: %s", l.unit, err, out)
	}
	m := showProperties(out)
	if m["ActiveState"] != "inactive" || m["SubState"] != "dead" || !buildInactive(m) {
		if out, err := systemctl(ctx, "stop", "--no-block", l.unit); err != nil {
			return fmt.Errorf("stop %s: %w: %s", l.unit, err, out)
		}
		// Native compilers have no shutdown protocol. The gVisor unit owns
		// runtime deletion; an extra kill could hit that helper.
		if l.family == execsandbox.FamilySystemd {
			_, _ = systemctl(ctx, "kill", "--kill-whom=all", "--signal=SIGKILL", l.unit)
		}
	}
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		out, err := systemctl(ctx, "show", l.unit, "-p", "ActiveState,SubState,MainPID,ControlPID,LoadState,Job")
		if err != nil {
			return fmt.Errorf("show %s during stop: %w: %s", l.unit, err, out)
		}
		inactive := buildInactive(showProperties(out))
		var groupErr error
		if inactive {
			groupErr = emptyBuildCgroup(l.unit)
		}
		if inactive && groupErr == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("stop proof %s: %w; state=%q cgroup=%v", l.unit, ctx.Err(), out, groupErr)
		case <-tick.C:
		}
	}
}

// gvisorBuildNeverLoaded proves a carlos-demo-build-gvisor@ unit gone without
// naming it to systemd: its template's empty ExecStart= is filled only by the
// job drop-in, so a show or stop of a name never started makes systemd load
// it and log "Service has no ExecStart=... Refusing" (cleanUnit stops both
// families, so every build on a systemd-mode box did). The proof: no cgroup
// directory (the path emptyBuildCgroup reads), no job drop-in directory, and
// no listing among the units systemd holds, asked by family glob rather than
// by name. Any error, or a listing that may be truncated, is false and the
// full proof runs.
func gvisorBuildNeverLoaded(ctx context.Context, unit string) bool {
	for _, path := range []string{filepath.Join(buildCgroupRoot, unit), filepath.Join(unitRoot, unit+".d")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	out, err := systemctl(ctx, "list-units", "--all", "--plain", "--no-legend", "--no-pager", "carlos-demo-build-gvisor@*.service")
	// Absence needs the whole inventory: a listing the capture may have cut
	// at its limit keeps the full proof.
	if err != nil || len(out) >= systemctlCaptureLimit {
		return false
	}
	for _, line := range strings.Split(out, "\n") {
		for _, f := range strings.Fields(line) {
			if f == unit {
				return false
			}
		}
	}
	return true
}

func buildInactive(m map[string]string) bool {
	job := m["Job"]
	return (job == "" || job == "0") && (m["ActiveState"] == "inactive" || m["ActiveState"] == "failed") && (m["SubState"] == "dead" || m["SubState"] == "failed") && m["MainPID"] == "0" && m["ControlPID"] == "0"
}

func emptyBuildCgroup(unit string) error {
	p := filepath.Join(buildCgroupRoot, unit)
	f, absent, err := instancefs.OpenBeneathOrAbsent(p, "cgroup.events")
	if errors.Is(err, os.ErrNotExist) { // Missing cgroup directory means no descendants.
		if _, e := os.Lstat(p); os.IsNotExist(e) {
			return nil
		}
	}
	if err != nil || absent {
		return ErrBuild
	}
	defer f.Close()
	var b [4096]byte
	n, err := f.Read(b[:])
	if err != nil {
		return err
	}
	populated := ""
	for _, line := range strings.Split(string(b[:n]), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == "populated" {
			if len(fields) != 2 || populated != "" {
				return ErrBuild
			}
			populated = fields[1]
		}
	}
	if populated != "0" {
		return ErrBuild
	}
	return nil
}

func (w *Worker) cleanUnit(ctx context.Context, l buildLayout) (err error) {
	step := "layout"
	defer func() { err = buildFailure("cleanUnit."+step, err) }()
	expected, err := layoutFor(w.root, l.dir, l.family)
	if err != nil || expected != l {
		return ErrBuild
	}
	// Both families share these mounts. Never remove them after proving only one.
	var stopped error
	var layouts []buildLayout
	for _, family := range []execsandbox.Family{execsandbox.FamilySystemd, execsandbox.FamilyGVisor} {
		other, err := layoutFor(w.root, l.dir, family)
		if err != nil {
			return err
		}
		layouts = append(layouts, other)
		step = "stop-families"
		stopped = errors.Join(stopped, stopBuildContext(ctx, other))
	}
	if stopped != nil {
		return stopped
	}
	for _, unit := range []string{l.cacheMount, l.workMount} {
		step = "show-mount"
		out, err := systemctl(ctx, "show", unit, "-p", "LoadState,ActiveState")
		if err != nil {
			return err
		}
		if showProperties(out)["LoadState"] != "not-found" {
			step = "stop-mount"
			if _, err = systemctl(ctx, "stop", unit); err != nil {
				return err
			}
		}
	}
	step = "verify-unmounted"
	if mountedAt(l.work) || mountedAt(l.cache) {
		return ErrBuild
	}
	remove := w.removeSandbox
	if remove == nil {
		remove = execsandbox.RemoveRunFiles
	}
	step = "remove-sandbox"
	if err := remove(l.id); err != nil {
		return err
	}
	step = "open-root"
	r, err := instancefs.OpenRootBeneath(w.root, ".")
	if err != nil {
		return err
	}
	defer r.Close()
	rel, _ := filepath.Rel(w.root, l.dir)
	step = "remove-work"
	if err = r.RemoveAll(rel); err != nil {
		return err
	}
	step = "remove-job"
	if err = r.Remove(filepath.Dir(rel)); err != nil && !os.IsNotExist(err) && !errors.Is(err, syscall.ENOTEMPTY) {
		return err
	}
	step = "open-unit-root"
	ur, err := instancefs.OpenRootBeneath(unitRoot, ".")
	if err != nil {
		return err
	}
	defer ur.Close()
	paths := []string{l.cacheMount, l.workMount}
	for _, other := range layouts {
		paths = append(paths, other.unit+".d/50-job.conf", other.unit+".d")
	}
	step = "remove-unit-files"
	for _, p := range paths {
		if err = ur.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	step = "reload"
	_, err = systemctl(ctx, "daemon-reload")
	return err
}

func (w *Worker) recover(ctx context.Context) error {
	r, err := instancefs.OpenDirBeneath(w.root, ".")
	if err != nil {
		return err
	}
	defer r.Close()
	entries, err := r.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !ValidJobID(e.Name()) {
			continue
		}
		job, err := instancefs.OpenDirBeneath(w.root, e.Name())
		if err != nil {
			return err
		}
		attempts, err := job.ReadDir(-1)
		job.Close()
		if err != nil {
			return err
		}
		if len(attempts) == 0 {
			root, openErr := instancefs.OpenRootBeneath(w.root, ".")
			if openErr != nil {
				return openErr
			}
			removeErr := root.Remove(e.Name())
			root.Close()
			if removeErr != nil {
				return removeErr
			}
			continue
		}
		for _, attempt := range attempts {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			l, err := layoutIn(w.root, filepath.Join(w.root, e.Name(), attempt.Name()))
			if err != nil {
				return err
			}
			if err = w.cleanUnit(ctx, l); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *Worker) assertBudget(ctx context.Context) error {
	out, err := systemctl(ctx, "show", "carlos-demo-builds.slice", "-p", "MemoryMax,MemorySwapMax,TasksMax,CPUQuotaPerSecUSec")
	if err != nil {
		return err
	}
	m := showProperties(out)
	n := cap(w.slots)
	p := SlicePropertiesFor(n, w.SandboxFamily())
	if p == nil {
		return ErrBuild
	}
	if m["MemoryMax"] != strconv.FormatInt(p["MemoryMax"], 10) || m["MemorySwapMax"] != "0" || m["TasksMax"] != strconv.FormatInt(p["TasksMax"], 10) || m["CPUQuotaPerSecUSec"] != quotaString(n) {
		return fmt.Errorf("%w: build slice got %q want %v quota=%q", ErrBuild, out, p, quotaString(n))
	}
	return nil
}

func quotaString(n int) string {
	if n%2 == 0 {
		return strconv.Itoa(n/2) + "s"
	}
	if n == 1 {
		return "500ms"
	}
	return "1.500000s"
}

func (w *Worker) assertUnit(ctx context.Context, l buildLayout) error {
	if err := w.assertBudget(ctx); err != nil {
		return err
	}
	if l.family == execsandbox.FamilyGVisor {
		return w.assertGVisorBuildUnit(ctx, l)
	}
	want := map[string]string{"DynamicUser": "yes", "PrivateNetwork": "yes", "RestrictAddressFamilies": "AF_UNIX", "MemoryMax": "1073741824", "MemorySwapMax": "0", "LimitFSIZE": "33554432", "LimitFSIZESoft": "33554432", "TasksMax": "128", "CPUQuotaPerSecUSec": "500ms", "CPUWeight": "10", "RuntimeMaxUSec": "3min", "TimeoutStopUSec": "5s", "KillMode": "control-group", "MemoryDenyWriteExecute": "yes", "CapabilityBoundingSet": "", "AmbientCapabilities": "", "NoNewPrivileges": "yes", "ProtectSystem": "strict", "ProtectHome": "yes", "PrivateDevices": "yes", "PrivateIPC": "yes", "PrivatePIDs": "yes", "RestrictNamespaces": "yes", "ProtectControlGroups": "yes", "ProtectProc": "invisible", "ProcSubset": "pid", "NetworkNamespacePath": "", "JoinsNamespaceOf": "", "Slice": "carlos-demo-builds.slice", "WorkingDirectory": "/work/src", "IPAddressAllow": ""}
	keys := []string{}
	for k := range want {
		keys = append(keys, k)
	}
	keys = append(keys, "IPAddressDeny", "TemporaryFileSystem", "Environment", "BindPaths", "BindReadOnlyPaths")
	out, err := systemctl(ctx, "show", l.unit, "-p", strings.Join(keys, ","))
	if err != nil {
		return err
	}
	m := showProperties(out)
	for k, v := range want {
		if got, ok := m[k]; !ok || got != v {
			return ErrBuild
		}
	}
	deny := strings.Fields(m["IPAddressDeny"])
	if !(len(deny) == 1 && deny[0] == "any" || len(deny) == 2 && (deny[0] == "0.0.0.0/0" && deny[1] == "::/0" || deny[1] == "0.0.0.0/0" && deny[0] == "::/0")) {
		return ErrBuild
	}
	for _, p := range []string{"/data:ro", "/run:ro", "/var:ro", "/opt:ro", "/tmp:ro", "/dev/shm:ro", "/dev/mqueue:ro", "/dev/pts:ro"} {
		if !containsField(m["TemporaryFileSystem"], p) {
			return ErrBuild
		}
	}
	for _, e := range BuildEnvironment() {
		if !containsField(m["Environment"], e) {
			return ErrBuild
		}
	}
	// Bind readback can include rbind/norbind suffixes. Compare normalized
	// source/destination pairs and refuse every unexpected bind.
	if !bindsEqual(m["BindPaths"], []string{l.work + ":/work"}) || !bindsEqual(m["BindReadOnlyPaths"], []string{w.cfg.ToolchainDir + ":/opt/carlos/demo-toolchain", l.work + "/src:/work/src"}) {
		return ErrBuild
	}
	return nil
}

func containsField(s, want string) bool {
	for _, f := range strings.Fields(s) {
		if f == want {
			return true
		}
	}
	return false
}
func bindsEqual(raw string, want []string) bool {
	f := strings.Fields(raw)
	if len(f) != len(want) {
		return false
	}
	for _, v := range f {
		v = strings.TrimSuffix(strings.TrimSuffix(v, ":rbind"), ":norbind")
		found := false
		for _, w := range want {
			if w == v {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func buildExitShown(out string, family execsandbox.Family) error {
	m := showProperties(out)
	if m["Result"] != "success" || (family != execsandbox.FamilyGVisor && m["ExecMainStatus"] != "0") {
		return fmt.Errorf("%w: Result=%q ExecMainCode=%q ExecMainStatus=%q", ErrBuild, m["Result"], m["ExecMainCode"], m["ExecMainStatus"])
	}
	return nil
}

func buildFailure(step string, err error) error {
	if err == nil {
		return nil
	}
	log.Printf("demo-build: %s: %v", step, err)
	return ErrBuild
}

// beforeCacheChmod is a test seam: where a directory swapped for a link
// after the walk listed it would race a chmod by path.
var beforeCacheChmod = func(path string) {}

// chmodCacheDirs sets mode on every directory of the build cache. The walk
// refuses a link it lists, as before, but a listing is not the chmod: the
// previous build's tenant wrote this tree, and a directory it swaps for a
// link after the listing would take a chmod by path, as root, to wherever
// the link points. So each directory is opened beneath the cache with no
// link at any component (instancefs.OpenDirBeneath, as ownBuildDirectories
// does for the gVisor family) and chmodded through that descriptor. Linux
// only, like the systemd family that calls it; elsewhere OpenDirBeneath
// answers ErrUnsupported.
func chmodCacheDirs(cache string, mode os.FileMode) error {
	return filepath.WalkDir(cache, func(p string, de fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if de.Type()&os.ModeSymlink != 0 {
			return ErrBuild
		}
		if !de.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(cache, p)
		if err != nil {
			return err
		}
		beforeCacheChmod(p)
		f, err := instancefs.OpenDirBeneath(cache, rel)
		if err != nil {
			return err
		}
		defer f.Close()
		return f.Chmod(mode)
	})
}
