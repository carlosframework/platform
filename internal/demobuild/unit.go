package demobuild

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/instancefs"
)

var unitRoot = "/run/systemd/system"
var buildCgroupRoot = "/sys/fs/cgroup/carlos.slice/carlos-demo.slice/carlos-demo-builds.slice"

type buildLayout struct{ dir, work, cache, unit, workMount, cacheMount string }

func layout(dir string) (buildLayout, error) { return layoutIn(BuildRoot, dir) }

func layoutIn(root, dir string) (buildLayout, error) {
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
	c := exec.CommandContext(ctx, "/usr/bin/systemctl", args...)
	c.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "SYSTEMD_COLORS=0", "SYSTEMD_PAGER="}
	var b limitedLog
	c.Stdout = &b
	c.Stderr = &b
	err := c.Run()
	return string(b.b), err
}

type limitedLog struct{ b []byte }

func (b *limitedLog) Write(p []byte) (int, error) {
	n := len(p)
	if room := 128*1024 - len(b.b); room > 0 {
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

func (w *Worker) prepareUnit(ctx context.Context, dir string, src Source) (func() error, error) {
	l, err := layoutIn(w.root, dir)
	if err != nil {
		return nil, err
	}
	r, err := instancefs.OpenRootBeneath(w.root, ".")
	if err != nil {
		return nil, err
	}
	defer r.Close()
	rel, _ := filepath.Rel(w.root, dir)
	if err = r.Mkdir(filepath.Dir(rel), 0700); err != nil {
		return nil, err
	}
	cleanup := func() error {
		end := time.Now().Add(BuildStopSeconds * time.Second)
		if deadline, ok := ctx.Deadline(); ok && deadline.Add(BuildStopSeconds*time.Second).Before(end) {
			end = deadline.Add(BuildStopSeconds * time.Second)
		}
		cleanCtx, cancel := context.WithDeadline(context.Background(), end)
		defer cancel()
		return w.cleanUnit(cleanCtx, l)
	}
	if err = r.Mkdir(rel, 0700); err != nil {
		return cleanup, err
	}
	if err = r.Mkdir(rel+"/work", 0700); err != nil {
		return cleanup, err
	}
	content := fmt.Sprintf("[Unit]\nBindsTo=carlos-instance-control.service\nAfter=carlos-instance-control.service\n[Mount]\nWhat=tmpfs\nWhere=%s\nType=tmpfs\nOptions=size=%d,mode=0755,nosuid,nodev,noexec\nTimeoutSec=5\n", l.work, WorkMax)
	if err = writeUnit(l.workMount, content); err != nil {
		return cleanup, err
	}
	if _, err = systemctl(ctx, "daemon-reload"); err != nil {
		return cleanup, err
	}
	if _, err = systemctl(ctx, "start", l.workMount); err != nil {
		return cleanup, err
	}
	if err = verifyWorkMount(l.work, WorkMax); err != nil {
		return cleanup, err
	}
	wr, err := instancefs.OpenRootBeneath(l.work, ".")
	if err != nil {
		return cleanup, err
	}
	defer wr.Close()
	for _, d := range []string{"out", "tmp", "home", "cache", "cache-upper", "cache-work"} {
		mode := os.FileMode(0700)
		if d == "out" || d == "tmp" || d == "home" {
			mode = 0777
		}
		if err = wr.Mkdir(d, mode); err != nil {
			return cleanup, err
		}
		if err = wr.Chmod(d, mode); err != nil {
			return cleanup, err
		}
	}
	if err = extractSource(l.work, src); err != nil {
		return cleanup, err
	}
	d, err := instancefs.OpenBeneath(l.work, "diagnostics", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return cleanup, err
	}
	d.Close()
	content = fmt.Sprintf("[Unit]\nBindsTo=%s\nAfter=%s\n[Mount]\nWhat=overlay\nWhere=%s\nType=overlay\nOptions=lowerdir=%s/cache,upperdir=%s/cache-upper,workdir=%s/cache-work,nosuid,nodev,noexec\nTimeoutSec=5\n", l.workMount, l.workMount, l.cache, w.cfg.ToolchainDir, l.work, l.work)
	if err = writeUnit(l.cacheMount, content); err != nil {
		return cleanup, err
	}
	if _, err = systemctl(ctx, "daemon-reload"); err != nil {
		return cleanup, err
	}
	if _, err = systemctl(ctx, "start", l.cacheMount); err != nil {
		return cleanup, err
	}
	// Only directories copy up. Seed bytes stay on the root-owned lower
	// mount; every writable cache file belongs to this private upper tree.
	if err = filepath.WalkDir(l.cache, func(p string, de fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if de.Type()&os.ModeSymlink != 0 {
			return ErrBuild
		}
		if de.IsDir() {
			return os.Chmod(p, 0777)
		}
		return nil
	}); err != nil {
		return cleanup, err
	}
	ur, err := instancefs.OpenRootBeneath(unitRoot, ".")
	if err != nil {
		return cleanup, err
	}
	defer ur.Close()
	if err = ur.Mkdir(l.unit+".d", 0755); err != nil {
		return cleanup, err
	}
	drop := fmt.Sprintf("[Unit]\nBindsTo=%s %s carlos-instance-control.service\nAfter=%s %s carlos-instance-control.service\n[Service]\nBindPaths=%s:/work\nBindReadOnlyPaths=%s:/opt/carlos/demo-toolchain %s/src:/work/src\nStandardOutput=truncate:%s/diagnostics\nStandardError=inherit\n", l.workMount, l.cacheMount, l.workMount, l.cacheMount, l.work, w.cfg.ToolchainDir, l.work, l.work)
	f, err := instancefs.OpenBeneath(unitRoot, l.unit+".d/50-job.conf", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return cleanup, err
	}
	_, err = f.WriteString(drop)
	err = errors.Join(err, f.Close())
	if err != nil {
		return cleanup, err
	}
	if _, err = systemctl(ctx, "daemon-reload"); err != nil {
		return cleanup, err
	}
	if err = w.assertUnit(ctx, l); err != nil {
		return cleanup, err
	}
	return cleanup, nil
}

func (w *Worker) runUnit(ctx context.Context, dir string, lock Lock) (BuildOutput, error) {
	l, err := layoutIn(w.root, dir)
	if err != nil {
		return BuildOutput{}, err
	}
	i := &runInvocation{dir: l.work, startWait: func(ctx context.Context) error {
		if err := w.assertUnit(ctx, l); err != nil {
			return err
		}
		if _, err := systemctl(ctx, "start", "--no-block", l.unit); err != nil {
			return err
		}
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
				out, e := systemctl(ctx, "show", l.unit, "-p", "ActiveState,SubState,Result,ExecMainStatus,ExecMainStartTimestampMonotonic")
				if e != nil {
					return e
				}
				m := showProperties(out)
				if m["ActiveState"] == "failed" {
					return ErrBuild
				}
				if m["SubState"] == "exited" && m["ExecMainStartTimestampMonotonic"] != "0" && m["ExecMainStartTimestampMonotonic"] != "" {
					if m["Result"] != "success" || m["ExecMainStatus"] != "0" {
						return ErrBuild
					}
					return nil
				}
			}
		}
	}, stop: func() error { return stopBuild(l) }}
	return Run(context.WithValue(ctx, runContextKey{}, i), l.work, lock)
}

func stopBuild(l buildLayout) error {
	ctx, cancel := context.WithTimeout(context.Background(), BuildStopSeconds*time.Second)
	defer cancel()
	return stopBuildContext(ctx, l)
}

func stopBuildContext(ctx context.Context, l buildLayout) error {
	if _, err := systemctl(ctx, "stop", "--no-block", l.unit); err != nil {
		out, e := systemctl(ctx, "show", l.unit, "-p", "LoadState")
		if e != nil || showProperties(out)["LoadState"] != "not-found" {
			return ErrBuild
		}
	}
	// Disposable compilers have no shutdown protocol. Kill descendants now;
	// systemd's stop job still owns reaping and the final inactive transition.
	_, _ = systemctl(ctx, "kill", "--kill-whom=all", "--signal=SIGKILL", l.unit)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		out, err := systemctl(ctx, "show", l.unit, "-p", "ActiveState,MainPID,ControlPID,LoadState")
		m := showProperties(out)
		inactive := m["LoadState"] == "not-found" || (m["ActiveState"] == "inactive" || m["ActiveState"] == "failed") && m["MainPID"] == "0" && m["ControlPID"] == "0"
		if err == nil && inactive && emptyBuildCgroup(l.unit) == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ErrBuild
		case <-tick.C:
		}
	}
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
	if !strings.Contains("\n"+string(b[:n])+"\n", "\npopulated 0\n") {
		return ErrBuild
	}
	return nil
}

func (w *Worker) cleanUnit(ctx context.Context, l buildLayout) error {
	if err := stopBuildContext(ctx, l); err != nil {
		return err
	}
	for _, unit := range []string{l.cacheMount, l.workMount} {
		out, err := systemctl(ctx, "show", unit, "-p", "LoadState,ActiveState")
		if err != nil {
			return err
		}
		if showProperties(out)["LoadState"] != "not-found" {
			if _, err = systemctl(ctx, "stop", unit); err != nil {
				return err
			}
		}
	}
	if mountedAt(l.work) || mountedAt(l.cache) {
		return ErrBuild
	}
	r, err := instancefs.OpenRootBeneath(w.root, ".")
	if err != nil {
		return err
	}
	defer r.Close()
	rel, _ := filepath.Rel(w.root, l.dir)
	if err = r.RemoveAll(rel); err != nil {
		return err
	}
	if err = r.Remove(filepath.Dir(rel)); err != nil && !os.IsNotExist(err) {
		return err
	}
	ur, err := instancefs.OpenRootBeneath(unitRoot, ".")
	if err != nil {
		return err
	}
	defer ur.Close()
	for _, p := range []string{l.unit + ".d/50-job.conf", l.unit + ".d", l.cacheMount, l.workMount} {
		if err = ur.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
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
	if m["MemoryMax"] != strconv.FormatInt(int64(n)*MemoryMax, 10) || m["MemorySwapMax"] != "0" || m["TasksMax"] != strconv.Itoa(n*int(TasksMax)) || m["CPUQuotaPerSecUSec"] != quotaString(n) {
		return ErrBuild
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
