package host

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/execsandbox"
)

var errExecSandboxFloor = fmt.Errorf("%w: exec-sandbox floor", errSystemRefused)

func sandboxHostEnvironment() (func(string) string, error) {
	return sandboxHostEnvironmentAt("/etc/carlos/host.env")
}

func sandboxHostEnvironmentAt(path string) (func(string) string, error) {
	f, err := openSandboxHostEnvironment(path)
	if errors.Is(err, os.ErrNotExist) {
		return func(string) string { return "" }, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > 1<<20 {
		return nil, execsandbox.ErrConfig
	}
	return sandboxEnvironmentValues(raw), nil
}

func RunSystemExecSandboxAllowsPrev(args []string) {
	if len(args) != 1 || args[0] != "/opt/carlos/carlos.prev" {
		log.Fatal(execsandbox.ErrConfig)
	}
	if err := sandboxAllowsPrev(sandboxHostEnvironment, args[0]); err != nil {
		log.Fatal(err)
	}
}

func sandboxAllowsPrev(read func() (func(string) string, error), path string) error {
	a := systemApplier{sandboxEnvironment: read}
	return a.sandboxAllows(path)
}

func verifiedSandboxCandidate(src io.Reader, size int64, wantSHA string, effective execsandbox.Effective) ([]byte, error) {
	if size < 0 || size > systemArtifactLimit {
		return nil, fmt.Errorf("candidate: invalid size %d (limit %d)", size, systemArtifactLimit)
	}
	raw := make([]byte, int(size))
	if _, err := io.ReadFull(src, raw); err != nil {
		return nil, err
	}
	var extra [1]byte
	if n, err := src.Read(extra[:]); n != 0 || err != io.EOF {
		return nil, errors.New("candidate: size changed or EOF check failed")
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(raw)); got != wantSHA {
		return nil, fmt.Errorf("candidate: sha256 %s does not match the signed %s", got, wantSHA)
	}
	if effective == execsandbox.EffectiveSystemd {
		return raw, nil
	}
	if effective != execsandbox.EffectiveGVisor {
		return nil, execsandbox.ErrConfig
	}
	protocol, err := execsandbox.ScanProtocol(bytes.NewReader(raw), int64(len(raw)))
	if err != nil || protocol < execsandbox.Protocol {
		return nil, errExecSandboxFloor
	}
	return raw, nil
}
func (a *systemApplier) sandboxMode() (execsandbox.Effective, error) {
	read := a.sandboxEnvironment
	if read == nil {
		read = sandboxHostEnvironment
	}
	getenv, err := read()
	if err != nil {
		return execsandbox.EffectiveGVisor, fmt.Errorf("%w: %v", errExecSandboxFloor, err)
	}
	_, effective, err := execsandbox.ResolveFromEnv(getenv)
	if err != nil {
		return execsandbox.EffectiveGVisor, fmt.Errorf("%w: %v", errExecSandboxFloor, err)
	}
	return effective, nil
}
func (a *systemApplier) sandboxAllows(path string) error {
	// Configuration uncertainty restricts recovery; it does not disable it.
	effective, _ := a.sandboxMode()
	if err := execsandbox.AllowsBinary(effective, path); err != nil {
		return fmt.Errorf("%w: %v", errExecSandboxFloor, err)
	}
	return nil
}

func checkExecSandboxBaseline(optDir, unitDir string, recovery []byte) error {
	return checkExecSandboxBaselineAt(optDir, unitDir, "/var/lib/carlos-claims/authority/exec/census.json", recovery)
}
func checkExecSandboxBaselineAt(optDir, unitDir, census string, recovery []byte) error {
	for _, path := range []string{filepath.Join(optDir, "system/router/journal.json"), filepath.Join(optDir, "system/guard/carlos"), census, filepath.Join(optDir, "system/guard/moves")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("EXEC-SANDBOX-BASELINE: %s: present or unreadable", path)
		}
	}
	path := filepath.Join(unitDir, systemRecoverUnit)
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("EXEC-SANDBOX-BASELINE: %s", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(raw, recovery) {
		return fmt.Errorf("EXEC-SANDBOX-BASELINE: %s", path)
	}
	return nil
}

func ensureSandboxDirectories(root, optDir string) error {
	if err := bootstrapMakeDir(filepath.Join(root, "var/lib/carlos/oci-rootfs"), 0700); err != nil {
		return err
	}
	return bootstrapMakeDir(filepath.Join(optDir, "runsc"), 0755)
}

// controlProcess reads one process instance's cgroup and mount table
// through a single /proc/<pid> directory descriptor: both files come from
// the process that descriptor was opened on, and if it has exited the
// reads fail (ESRCH) even when the PID has been reused since. A seam for
// tests.
var controlProcess = func(pid string) (cgroup, mountinfo []byte, err error) {
	dir, err := os.OpenRoot(filepath.Join("/proc", pid))
	if err != nil {
		return nil, nil, err
	}
	defer dir.Close()
	if cgroup, err = dir.ReadFile("cgroup"); err != nil {
		return nil, nil, err
	}
	if mountinfo, err = dir.ReadFile("mountinfo"); err != nil {
		return nil, nil, err
	}
	return cgroup, mountinfo, nil
}

// controlInvocation is what systemd says runs a unit now.
type controlInvocation struct{ pid, invocation, group string }

// readControlInvocation asks systemd for unit's MainPID, InvocationID and
// ControlGroup. Any error, a stopped service, or a value out of shape is
// not an answer.
func readControlInvocation(probe func(args ...string) (string, error), unit string) (controlInvocation, bool) {
	out, err := probe("show", "-p", "MainPID,InvocationID,ControlGroup", unit)
	if err != nil {
		return controlInvocation{}, false
	}
	var c controlInvocation
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		if seen[k] {
			return controlInvocation{}, false
		}
		seen[k] = true
		switch k {
		case "MainPID":
			c.pid = v
		case "InvocationID":
			c.invocation = v
		case "ControlGroup":
			c.group = v
		}
	}
	if c.pid == "" || c.pid == "0" || strings.Trim(c.pid, "0123456789") != "" || c.invocation == "" ||
		!strings.HasPrefix(c.group, "/") || !strings.HasSuffix(c.group, "/"+unit) {
		return controlInvocation{}, false
	}
	return c, true
}

// refreshControlSandboxRootfs restarts instance-control once when it runs
// gVisor but started before oci-rootfs existed. Its unit names that
// directory as an optional ReadWritePaths= (an update from v0.34.33 starts
// it before anything has created it), and systemd skips a missing optional
// path when it builds the service's namespace. Created later, the
// directory shows through ProtectSystem=strict read-only, so every gVisor
// start would fail writing its rootfs until the next restart.
//
// The mount table read must be the service's own (census R1 P1): a PID
// read from systemd can be reused by any process, an agent child under
// carlos-edge's read-only namespace among them. So the observation is
// bound to one invocation: MainPID, InvocationID and ControlGroup from
// systemd; cgroup and mountinfo through one /proc/<pid> descriptor, the
// cgroup exactly the unit's; then the same three again, unchanged. Any
// error, mismatch or exited process is unknown, and unknown never
// restarts. systemd mode never writes the directory and is left alone.
func refreshControlSandboxRootfs(etcDir string, a *systemApplier, systemctl, probe func(args ...string) (string, error), logf func(string, ...any)) {
	refreshControlSandboxRootfsUnit(etcDir, claimControlUnit, a, systemctl, probe, logf)
}

func refreshControlSandboxRootfsUnit(etcDir, unit string, a *systemApplier, systemctl, probe func(args ...string) (string, error), logf func(string, ...any)) {
	read := a.sandboxEnvironment
	if read == nil {
		read = func() (func(string) string, error) {
			return sandboxHostEnvironmentAt(filepath.Join(etcDir, "carlos", "host.env"))
		}
	}
	getenv, err := read()
	if err != nil {
		return
	}
	if _, effective, err := execsandbox.ResolveFromEnv(getenv); err != nil || effective != execsandbox.EffectiveGVisor {
		return
	}
	before, ok := readControlInvocation(probe, unit)
	if !ok {
		return
	}
	cgroup, raw, err := controlProcess(before.pid)
	if err != nil {
		logf("adopt: %s process %s: %v; leaving it", unit, before.pid, err)
		return
	}
	if strings.TrimSpace(string(cgroup)) != "0::"+before.group {
		logf("adopt: process %s is not %s's (cgroup %q); leaving it", before.pid, unit, strings.TrimSpace(string(cgroup)))
		return
	}
	if after, ok := readControlInvocation(probe, unit); !ok || after != before {
		logf("adopt: %s changed while its mount table was read; leaving it", unit)
		return
	}
	rootfs := filepath.Join(filepath.Dir(etcDir), "var/lib/carlos/oci-rootfs")
	writable, known := mountWritable(raw, rootfs)
	if !known {
		logf("adopt: %s mount table does not settle whether %s is writable; leaving it", unit, rootfs)
		return
	}
	if writable {
		return
	}
	logf("adopt: %s started before %s existed; restarting it so gVisor can write there", unit, rootfs)
	if _, err := systemctl("try-restart", unit); err != nil {
		logf("adopt: systemctl try-restart %s: %v", unit, err)
	}
}

// mountWritable judges path from the mount that contains it in a
// /proc/<pid>/mountinfo table: the entry with the longest mount point that
// is path or one of its parents, later entries winning ties (they are
// mounted over earlier ones). Its per-mount options say rw or ro. A
// writable parent with no mount point of the path's own is healthy:
// systemd drops a ReadWritePaths= entry a writable parent already covers.
// Any malformed line, or no containing mount, is unknown.
func mountWritable(table []byte, path string) (writable, known bool) {
	best := -1
	for _, line := range strings.Split(string(table), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Fields(line)
		sep := slices.Index(f, "-")
		if len(f) < 10 || sep < 6 || len(f) < sep+4 {
			return false, false
		}
		point, ok := unescapeMountinfo(f[4])
		if !ok || !strings.HasPrefix(point, "/") {
			return false, false
		}
		if point != "/" && point != path && !strings.HasPrefix(path, point+"/") {
			continue
		}
		if len(point) < best {
			continue
		}
		best = len(point)
		writable, known = false, false
		for _, opt := range strings.Split(f[5], ",") {
			switch opt {
			case "rw":
				writable, known = true, true
			case "ro":
				writable, known = false, true
			}
		}
	}
	return writable, known
}

// unescapeMountinfo undoes the kernel's \ooo octal escapes (space, tab,
// newline, backslash) in a mountinfo path field.
func unescapeMountinfo(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		if i+4 > len(s) {
			return "", false
		}
		v := 0
		for _, c := range s[i+1 : i+4] {
			if c < '0' || c > '7' {
				return "", false
			}
			v = v*8 + int(c-'0')
		}
		b.WriteByte(byte(v))
		i += 3
	}
	return b.String(), true
}

// Called by instance-control as root: the agent cannot read root's 0600 host.env.
func sandboxEnvironmentProblem(read func() (func(string) string, error)) error {
	getenv, err := read()
	if err == nil {
		_, _, err = execsandbox.ResolveFromEnv(getenv)
	}
	if err != nil {
		return fmt.Errorf("EXEC-SANDBOX-CONFIG: /etc/carlos/host.env: %v", err)
	}
	return nil
}
