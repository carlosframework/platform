//go:build linux && rootrunner

package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/managedboot/roottest"
)

// managedServiceUID stands in for the carlos service user: a second real
// uid with no rights over root's files.
const managedServiceUID = 64000

// requireManagedRoot: the rootrunner build tag is the gate (ruling T3-Q1);
// without real uid 0 and a usable second uid the witness fails, never
// skips.
func requireManagedRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("this witness must run as uid 0")
	}
	if !asService(t, "true") {
		t.Fatalf("the second real uid %d cannot run a command", managedServiceUID)
	}
}

// asService runs a shell command as managedServiceUID and reports whether
// it succeeded.
func asService(t *testing.T, script string) bool {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: managedServiceUID, Gid: managedServiceUID}}
	out, err := cmd.CombinedOutput()
	t.Logf("as uid %d: %s: err=%v %s", managedServiceUID, script, err, bytes.TrimSpace(out))
	return err == nil
}

// productionDoor is the root door with production's hooks over root.
func productionDoor(root string) http.Handler {
	s := &instancectl.Server{
		ManagedAdmit:     func(w []byte) error { return managedboot.CommitAdmission(root, w) },
		ManagedAdmission: func() (bool, bool, error) { return managedboot.RootAdmission(root) },
	}
	return s.Handler()
}

func startsRefused(t *testing.T, root string) bool {
	t.Helper()
	h := productionDoor(root)
	for _, p := range []string{"/start?host=shop.example.com", "/cmd?host=shop.example.com"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, p, nil))
		if w.Code != http.StatusConflict {
			return false
		}
	}
	return managedRootGate(root)() != nil
}

// TestManagedRootAdmissionForgery: with real uid 0 as root and a second
// real uid as the service user, the service uid cannot create, replace,
// rename into or link root's admission files; pre-placed forgeries are
// doubt; a service-owned file elsewhere has no effect; and the root door
// and the root pass's gate refuse in every such case. Root runner only.
func TestManagedRootAdmissionForgery(t *testing.T) {
	requireManagedRoot(t)
	newRoot := func(t *testing.T) *roottest.ManagedRoot {
		dir, err := os.MkdirTemp("/var/tmp", "carlos-forgery-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		if err = os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		m := roottest.NewManagedRootIn(t, dir)
		if m.Owner != (managedboot.RootOwner{}) {
			t.Fatalf("fake root not root:root: %+v", m.Owner)
		}
		return m
	}
	t.Run("the service uid cannot write admission", func(t *testing.T) {
		m := newRoot(t)
		scratch, err := os.MkdirTemp("/var/tmp", "carlos-service-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(scratch)
		if err = os.Chown(scratch, managedServiceUID, managedServiceUID); err != nil {
			t.Fatal(err)
		}
		forged := filepath.Join(scratch, "forged")
		if !asService(t, "printf x > "+forged) {
			t.Fatal("the service uid cannot write its own scratch: the witness proves nothing")
		}
		dir := m.Path(managedboot.RootAdmissionDir)
		for _, attempt := range []string{
			"printf x > " + m.Path(managedboot.AdmissionPath),
			"printf x > " + m.Path(managedboot.AdmittedMarker),
			"ln -s " + forged + " " + m.Path(managedboot.AdmittedMarker),
			"ln " + forged + " " + m.Path(managedboot.AdmissionPath),
			"mv " + forged + " " + m.Path(managedboot.AdmissionPath),
			"mv " + dir + " " + dir + ".gone",
			"ls " + dir,
		} {
			if asService(t, attempt) {
				t.Errorf("service uid succeeded: %s", attempt)
			}
		}
		if managed, admitted, err := managedboot.RootAdmission(m.Root); !managed || admitted || err != nil {
			t.Fatalf("after service attempts: %v %v %v", managed, admitted, err)
		}
		if !startsRefused(t, m.Root) {
			t.Fatal("starts allowed on a joining box")
		}
		// The service uid's own files elsewhere claim nothing.
		for _, p := range []string{"admitted", "admission.json"} {
			_ = os.WriteFile(filepath.Join(scratch, p), m.Wire(t), 0o600)
		}
		if _, admitted, _ := managedboot.RootAdmission(m.Root); admitted {
			t.Fatal("a service-owned file elsewhere admitted the box")
		}
		// Root's verified commit admits.
		if err := managedboot.CommitAdmission(m.Root, m.Wire(t)); err != nil {
			t.Fatal(err)
		}
		if managed, admitted, err := managedboot.RootAdmission(m.Root); !managed || !admitted || err != nil {
			t.Fatalf("after commit: %v %v %v", managed, admitted, err)
		}
		if startsRefused(t, m.Root) {
			t.Fatal("starts refused after admission")
		}
		for _, attempt := range []string{"rm -f " + m.Path(managedboot.AdmittedMarker), "printf x >> " + m.Path(managedboot.AdmissionPath)} {
			if asService(t, attempt) {
				t.Errorf("service uid succeeded after admission: %s", attempt)
			}
		}
	})
	forgeries := map[string]func(t *testing.T, m *roottest.ManagedRoot){
		"symlinked record": func(t *testing.T, m *roottest.ManagedRoot) {
			p := m.Path(managedboot.AdmissionPath)
			_ = os.Rename(p, p+".real")
			_ = os.Symlink("admission.json.real", p)
		},
		"hard-linked record": func(t *testing.T, m *roottest.ManagedRoot) {
			_ = os.Link(m.Path(managedboot.AdmissionPath), m.Path(managedboot.RootAdmissionDir+"/second"))
		},
		"service-owned record": func(t *testing.T, m *roottest.ManagedRoot) {
			_ = os.Chown(m.Path(managedboot.AdmissionPath), managedServiceUID, managedServiceUID)
		},
		"service-owned marker": func(t *testing.T, m *roottest.ManagedRoot) {
			_ = os.Chown(m.Path(managedboot.AdmittedMarker), managedServiceUID, managedServiceUID)
		},
		"service-owned dir": func(t *testing.T, m *roottest.ManagedRoot) {
			_ = os.Chown(m.Path(managedboot.RootAdmissionDir), managedServiceUID, managedServiceUID)
		},
		"record mode 0644": func(t *testing.T, m *roottest.ManagedRoot) { _ = os.Chmod(m.Path(managedboot.AdmissionPath), 0o644) },
		"dir mode 0770":    func(t *testing.T, m *roottest.ManagedRoot) { _ = os.Chmod(m.Path(managedboot.RootAdmissionDir), 0o770) },
		"service-owned identity": func(t *testing.T, m *roottest.ManagedRoot) {
			_ = os.Chown(m.Path(managedboot.IdentityPath), managedServiceUID, managedServiceUID)
		},
	}
	for name, forge := range forgeries {
		t.Run(name, func(t *testing.T) {
			m := newRoot(t)
			if err := managedboot.CommitAdmission(m.Root, m.Wire(t)); err != nil {
				t.Fatal(err)
			}
			forge(t, m)
			if managed, admitted, err := managedboot.RootAdmission(m.Root); !managed || admitted || err == nil {
				t.Fatalf("forgery: managed %v admitted %v err %v", managed, admitted, err)
			}
			if !startsRefused(t, m.Root) {
				t.Fatal("a start was allowed over a forgery")
			}
		})
	}
}

// TestManagedControlCommitHelper is the process TestManagedControlCommitStrict
// starts inside a unit carrying carlos-instance-control.service's sandbox.
// It fails unless that test started it.
func TestManagedControlCommitHelper(t *testing.T) {
	path := os.Getenv("CARLOS_MANAGED_COMMIT_WIRE")
	if os.Getenv("CARLOS_MANAGED_COMMIT_HELPER") != "1" || path == "" {
		t.Fatal("helper only: started by TestManagedControlCommitStrict")
	}
	wire, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = managedboot.CommitAdmission("/", wire); err != nil {
		t.Fatal(err)
	}
}

// TestManagedControlCommitStrict: under real systemd as PID 1, a unit with
// carlos-instance-control.service's own [Service] sandbox
// (ProtectSystem=strict and the rest) commits admission at the real
// RootAdmissionDir only with the 60-carlos-managed-root.conf drop-in; the
// directory stays root:root 0700; a gated template instance started before
// the commit is condition-skipped and runs after it. Root runner only, on
// a throwaway instance: it writes the real /etc/carlos/managed-box.json and
// /var/lib/carlos-managed-root and removes both.
func TestManagedControlCommitStrict(t *testing.T) {
	requireManagedRoot(t)
	if comm, err := os.ReadFile("/proc/1/comm"); err != nil || strings.TrimSpace(string(comm)) != "systemd" {
		t.Fatalf("systemd must be PID 1: %q %v", comm, err)
	}
	for _, p := range []string{managedboot.IdentityPath, managedboot.RootAdmissionDir} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s already exists: not a throwaway runner (%v)", p, err)
		}
	}
	ctl := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("systemctl", args...).CombinedOutput()
		t.Logf("systemctl %s: %v %s", strings.Join(args, " "), err, bytes.TrimSpace(out))
		return strings.TrimSpace(string(out))
	}
	show := func(unit, prop string) string {
		return strings.TrimPrefix(ctl("show", "-p", prop, unit), prop+"=")
	}
	const (
		commitUnit = "carlos-managed-commit-test.service"
		gateUnit   = "carlos-managed-gate-test@.service"
		gateInst   = "carlos-managed-gate-test@shop.service"
		runDir     = "/run/systemd/system"
		work       = "/opt/carlos-managed-commit-test"
	)
	createdCarlos := false
	if _, err := os.Lstat("/etc/carlos"); errors.Is(err, os.ErrNotExist) {
		createdCarlos = true
	}
	// The control unit's mandatory ReadWritePaths need their directories,
	// or namespace setup fails before the helper runs.
	createdControl := false
	if _, err := os.Lstat("/run/carlos-control"); errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir("/run/carlos-control", 0o755); err != nil {
			t.Fatal(err)
		}
		createdControl = true
	}
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctl("stop", gateInst, commitUnit)
		ctl("reset-failed", gateInst, commitUnit)
		os.RemoveAll(filepath.Join(runDir, commitUnit))
		os.RemoveAll(filepath.Join(runDir, commitUnit+".d"))
		os.RemoveAll(filepath.Join(runDir, gateUnit))
		os.RemoveAll(filepath.Join(runDir, gateUnit+".d"))
		ctl("daemon-reload")
		os.RemoveAll(work)
		os.RemoveAll(managedboot.RootAdmissionDir)
		os.Remove(managedboot.IdentityPath)
		if createdCarlos {
			os.Remove("/etc/carlos")
		}
		if createdControl {
			os.Remove("/run/carlos-control")
		}
	})
	// The real managed layout the first boot's commit leaves.
	dir := t.TempDir()
	m := roottest.NewManagedRootIn(t, dir)
	body, err := managedboot.EncodeIdentity(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll("/etc/carlos", 0o755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(managedboot.IdentityPath, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(managedboot.RootAdmissionDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// The test binary and the wire where the sandbox can read them.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	bin, _ := os.ReadFile(exe)
	if err = os.WriteFile(filepath.Join(work, "x.test"), bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(work, "wire"), m.Wire(t), 0o600); err != nil {
		t.Fatal(err)
	}
	// The commit unit: the installed control unit's [Service] section, its
	// ExecStart replaced by the helper, Restart off.
	control, err := unitsFS.ReadFile("units/" + managedboot.ControlUnit)
	if err != nil {
		t.Fatal(err)
	}
	section := string(control[bytes.Index(control, []byte("[Service]")):])
	var service []string
	for _, line := range strings.Split(section, "\n") {
		if strings.HasPrefix(line, "ExecStart=") || strings.HasPrefix(line, "Restart") {
			continue
		}
		service = append(service, line)
	}
	unit := "[Unit]\nDescription=managed admission commit under the control sandbox\n\n" + strings.Join(service, "\n") +
		"\nType=oneshot\nExecStart=" + filepath.Join(work, "x.test") + " -test.run=^TestManagedControlCommitHelper$ -test.count=1\n" +
		"Environment=CARLOS_MANAGED_COMMIT_HELPER=1 CARLOS_MANAGED_COMMIT_WIRE=" + filepath.Join(work, "wire") + "\n"
	writeFileT(t, filepath.Join(runDir, commitUnit), unit)
	writeFileT(t, filepath.Join(runDir, gateUnit), "[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/true\n")
	writeFileT(t, filepath.Join(runDir, gateUnit+".d", managedboot.AdmissionDropInName), managedboot.AdmissionDropIn)
	ctl("daemon-reload")

	// Before the commit: the gated instance is condition-skipped.
	ctl("start", gateInst)
	if got := show(gateInst, "ActiveState"); got == "active" {
		t.Fatal("gated instance ran before admission")
	}
	if got := show(gateInst, "ConditionResult"); got != "no" {
		t.Fatalf("gated instance ConditionResult=%s", got)
	}
	// Without the drop-in, ProtectSystem=strict refuses the write: the
	// helper itself ran (its exit status 1, not systemd's 226 namespace
	// setup failure) and failed on a read-only file system.
	ctl("start", commitUnit)
	if show(commitUnit, "Result") == "success" {
		t.Fatal("committed under ProtectSystem=strict without the ReadWritePaths drop-in: the drop-in is not what makes it work")
	}
	if status := show(commitUnit, "ExecMainStatus"); status != "1" {
		t.Fatalf("the helper did not run to its own failure (ExecMainStatus=%s): a setup failure, not the write refusal", status)
	}
	_ = exec.Command("journalctl", "--sync").Run()
	journal, _ := exec.Command("journalctl", "-u", commitUnit, "-o", "cat", "--no-pager").CombinedOutput()
	if !bytes.Contains(bytes.ToLower(journal), []byte("read-only file system")) {
		t.Fatalf("the helper's failure is not the read-only refusal:\n%s", journal)
	}
	if _, err := os.Lstat(managedboot.AdmittedMarker); err == nil {
		t.Fatal("marker written without the drop-in")
	}
	ctl("reset-failed", commitUnit)
	writeFileT(t, filepath.Join(runDir, commitUnit+".d", managedboot.ControlDropInName), managedboot.ControlDropIn)
	ctl("daemon-reload")
	ctl("start", commitUnit)
	if got := show(commitUnit, "Result"); got != "success" {
		t.Fatalf("commit under the control sandbox with the drop-in: Result=%s", got)
	}
	var st syscall.Stat_t
	if err := syscall.Stat(managedboot.RootAdmissionDir, &st); err != nil || st.Uid != 0 || st.Gid != 0 || st.Mode&0o7777 != 0o700 {
		t.Fatalf("admission dir after commit: %+v %v", st, err)
	}
	if managed, admitted, err := managedboot.RootAdmission("/"); !managed || !admitted || err != nil {
		t.Fatalf("RootAdmission after commit: %v %v %v", managed, admitted, err)
	}
	// After the commit the same gated instance runs, with no reload.
	ctl("start", gateInst)
	if got := show(gateInst, "ActiveState"); got != "active" {
		t.Fatalf("gated instance after admission: ActiveState=%s", got)
	}
}

// TestManagedUnitTrustRoot (Astra R1 P1-3, the owner half): as real root,
// a matching admission drop-in the service uid owns is replaced by a
// root-owned one, and a service-owned declaration or drop-in directory is
// refused. Root runner only.
func TestManagedUnitTrustRoot(t *testing.T) {
	requireManagedRoot(t)
	newTree := func(t *testing.T) (string, string) {
		root, err := os.MkdirTemp("/var/tmp", "carlos-units-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(root) })
		if err = os.Chmod(root, 0o755); err != nil {
			t.Fatal(err)
		}
		stubManagedIdentity(t, root)
		etc := filepath.Join(root, "etc")
		writeFileT(t, filepath.Join(etc, "carlos/named-units.json"), `{"schema":1,"units":[{"host":"api.shop.example.com","app":"shop","unit":"shop-api.service"}]}`)
		if err = bootstrap(root, nil); err != nil {
			t.Fatal(err)
		}
		return root, etc
	}
	gate := func(root string) error {
		own, _ := unitNames()
		_, _, err := managedGateUnitsKnown(root, 0, own, nil, nil)
		return err
	}
	t.Run("service-owned matching drop-in is replaced", func(t *testing.T) {
		root, etc := newTree(t)
		p := filepath.Join(etc, "systemd/system/carlos-instance@.service.d", managedboot.AdmissionDropInName)
		if err := os.Chown(p, managedServiceUID, managedServiceUID); err != nil {
			t.Fatal(err)
		}
		if err := gate(root); err != nil {
			t.Fatal(err)
		}
		var st syscall.Stat_t
		if err := syscall.Lstat(p, &st); err != nil || st.Uid != 0 || st.Nlink != 1 || st.Mode&0o7777 != 0o644 {
			t.Fatalf("drop-in after the gate: %+v %v", st, err)
		}
	})
	for name, path := range map[string]string{
		"service-owned declaration":       "carlos/named-units.json",
		"service-owned drop-in directory": "systemd/system/carlos-instance@.service.d",
		"service-owned unit directory":    "systemd/system",
	} {
		t.Run(name+" is refused", func(t *testing.T) {
			root, etc := newTree(t)
			if err := os.Chown(filepath.Join(etc, path), managedServiceUID, managedServiceUID); err != nil {
				t.Fatal(err)
			}
			if err := gate(root); err == nil {
				t.Fatal("the gate trusted a service-owned path")
			}
		})
	}
}

// TestManagedHoldRootHelper is the process TestManagedHoldRootRunner
// starts inside a unit carrying carlos-instance-control.service's sandbox:
// production's hold door (ProductionManagedHold over "/") with the
// witness's required units. It fails unless the door answers the status
// the witness asks for, or (for a hold that commits) unless root's one
// systemctl call was a daemon-reload made before the held marker existed.
func TestManagedHoldRootHelper(t *testing.T) {
	wirePath, want := os.Getenv("CARLOS_MANAGED_HOLD_WIRE"), os.Getenv("CARLOS_MANAGED_HOLD_WANT")
	if os.Getenv("CARLOS_MANAGED_HOLD_HELPER") != "1" || wirePath == "" || want == "" {
		t.Fatal("helper only: started by TestManagedHoldRootRunner")
	}
	wire, err := os.ReadFile(wirePath)
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	s := &instancectl.Server{
		ManagedRequired: func() ([]string, error) { return strings.Fields(os.Getenv("CARLOS_MANAGED_HOLD_REQUIRED")), nil },
		ManagedHeld:     func() (string, bool, error) { return managedboot.RootHold("/") },
		Logf:            t.Logf,
	}
	s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		_, err := os.Lstat(managedboot.HeldMarker)
		calls = append(calls, fmt.Sprintf("%s held=%v", strings.Join(args, " "), err == nil))
		out, xerr := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
		return string(out), xerr
	}
	s.ManagedHold = s.ProductionManagedHold()
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, instancectl.ManagedHoldPath, bytes.NewReader(wire)))
	t.Logf("door: %d %s; systemctl %q", w.Code, bytes.TrimSpace(w.Body.Bytes()), calls)
	if fmt.Sprint(w.Code) != want {
		t.Fatalf("door answered %d, want %s", w.Code, want)
	}
	if w.Code == http.StatusOK && (len(calls) != 1 || calls[0] != "daemon-reload held=false") {
		t.Fatalf("root's systemctl calls %q, want one daemon-reload before the commit", calls)
	}
	if w.Code != http.StatusOK && len(calls) != 0 {
		t.Fatalf("a refused hold made systemctl calls %q, want none", calls)
	}
}

// TestManagedHoldRootRunner (managed fleets 2c-lite Task 1, Paul's rule
// 21): under real systemd as PID 1, root's hold, committed through the
// production door under the control unit's sandbox, makes systemd refuse
// every later start of a gated unit (ConditionResult=no) while a running
// one keeps running and a maintenance unit still starts; root reloads
// systemd itself before committing, so an instance loaded under the old
// one-line drop-in is refused too; a required template without its
// drop-in refuses the hold with nothing written; root's systemd count
// (held_active) sees a running instance with no registry row, one still
// activating and one queued, and reaches 0 once they are gone; a
// wrong-identity hold writes nothing; and the service uid cannot write,
// link or remove either hold file (planted forgeries:
// TestManagedHoldRootForgery). Root runner only, on a
// throwaway instance: it writes the real /etc/carlos/managed-box.json and
// /var/lib/carlos-managed-root and removes both.
func TestManagedHoldRootRunner(t *testing.T) {
	requireManagedRoot(t)
	if comm, err := os.ReadFile("/proc/1/comm"); err != nil || strings.TrimSpace(string(comm)) != "systemd" {
		t.Fatalf("systemd must be PID 1: %q %v", comm, err)
	}
	for _, p := range []string{managedboot.IdentityPath, managedboot.RootAdmissionDir} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s already exists: not a throwaway runner (%v)", p, err)
		}
	}
	ctl := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("systemctl", args...).CombinedOutput()
		t.Logf("systemctl %s: %v %s", strings.Join(args, " "), err, bytes.TrimSpace(out))
		return strings.TrimSpace(string(out))
	}
	show := func(unit, prop string) string {
		return strings.TrimPrefix(ctl("show", "-p", prop, unit), prop+"=")
	}
	const (
		runDir    = "/run/systemd/system"
		etcDir    = "/etc/systemd/system"
		work      = "/opt/carlos-managed-hold-test"
		helper    = "carlos-managed-hold-helper.service"
		gate      = "carlos-hold-gate-test@.service"
		slow      = "carlos-hold-slow-test@.service"
		queued    = "carlos-hold-queued-test@.service"
		other     = "carlos-hold-other-test@.service"
		blocker   = "carlos-hold-blocker-test.service"
		maint     = "carlos-hold-maint-test.service"
		ref       = "carlos-hold-ref-test.service"
		instA     = "carlos-hold-gate-test@a.service"
		instB     = "carlos-hold-gate-test@b.service"
		instC     = "carlos-hold-slow-test@c.service"
		instQ     = "carlos-hold-queued-test@q.service"
		holdFirst = "1111111111111111111111111111111111111111111111111111111111111111"
	)
	units := map[string]string{
		gate:    "[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/true\n",
		slow:    "[Service]\nType=oneshot\nExecStartPre=/bin/sleep 20\nExecStart=/bin/true\n",
		queued:  "[Unit]\nAfter=" + blocker + "\n[Service]\nType=oneshot\nExecStart=/bin/true\n",
		other:   "[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/true\n",
		blocker: "[Service]\nType=oneshot\nExecStart=/bin/sleep 20\n",
		maint:   "[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/true\n",
		ref:     "[Unit]\nAfter=" + instB + "\n[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/true\n",
	}
	createdCarlos := false
	if _, err := os.Lstat("/etc/carlos"); errors.Is(err, os.ErrNotExist) {
		createdCarlos = true
	}
	createdControl := false
	if _, err := os.Lstat("/run/carlos-control"); errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir("/run/carlos-control", 0o755); err != nil {
			t.Fatal(err)
		}
		createdControl = true
	}
	t.Cleanup(func() {
		ctl("stop", instA, instB, instC, instQ, blocker, maint, ref, helper)
		ctl("reset-failed", instA, instB, instC, instQ, blocker, maint, ref, helper)
		for u := range units {
			os.RemoveAll(filepath.Join(runDir, u))
			os.RemoveAll(filepath.Join(etcDir, u+".d"))
		}
		os.RemoveAll(filepath.Join(runDir, helper))
		os.RemoveAll(filepath.Join(runDir, helper+".d"))
		ctl("daemon-reload")
		os.RemoveAll(work)
		os.RemoveAll(managedboot.RootAdmissionDir)
		os.Remove(managedboot.IdentityPath)
		if createdCarlos {
			os.Remove("/etc/carlos")
		}
		if createdControl {
			os.Remove("/run/carlos-control")
		}
	})
	// The managed layout, admitted.
	m := roottest.NewManagedRootIn(t, t.TempDir())
	body, err := managedboot.EncodeIdentity(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll("/etc/carlos", 0o755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(managedboot.IdentityPath, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(managedboot.RootAdmissionDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = managedboot.CommitAdmission("/", m.Wire(t)); err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		t.Helper()
		entries, err := os.ReadDir(managedboot.RootAdmissionDir)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range entries {
			b, _ := os.ReadFile(filepath.Join(managedboot.RootAdmissionDir, e.Name()))
			out = append(out, e.Name()+"="+string(b))
		}
		return strings.Join(out, "\n")
	}
	// The helper unit, installed and loaded with everything else before
	// any drop-in changes (Astra r1 P2-3): the installed control unit's
	// [Service] section with the 60-carlos-managed-root.conf drop-in,
	// ExecStart the helper, its per-run settings in an EnvironmentFile
	// systemd reads at each start, so no later run needs a reload.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	bin, _ := os.ReadFile(exe)
	if err = os.WriteFile(filepath.Join(work, "x.test"), bin, 0o755); err != nil {
		t.Fatal(err)
	}
	control, err := unitsFS.ReadFile("units/" + managedboot.ControlUnit)
	if err != nil {
		t.Fatal(err)
	}
	var service []string
	for _, line := range strings.Split(string(control[bytes.Index(control, []byte("[Service]")):]), "\n") {
		if !strings.HasPrefix(line, "ExecStart=") && !strings.HasPrefix(line, "Restart") {
			service = append(service, line)
		}
	}
	writeFileT(t, filepath.Join(runDir, helper), "[Unit]\nDescription=managed hold under the control sandbox\n\n"+strings.Join(service, "\n")+
		"\nType=oneshot\nExecStart="+filepath.Join(work, "x.test")+" -test.run=^TestManagedHoldRootHelper$ -test.count=1 -test.v\n"+
		"Environment=CARLOS_MANAGED_HOLD_HELPER=1 CARLOS_MANAGED_HOLD_WIRE="+filepath.Join(work, "wire")+"\n"+
		"EnvironmentFile="+filepath.Join(work, "env")+"\n")
	writeFileT(t, filepath.Join(runDir, helper+".d", managedboot.ControlDropInName), managedboot.ControlDropIn)
	runHelper := func(wire []byte, want int, required ...string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, "wire"), wire, 0o600); err != nil {
			t.Fatal(err)
		}
		env := fmt.Sprintf("CARLOS_MANAGED_HOLD_WANT=%d\nCARLOS_MANAGED_HOLD_REQUIRED=\"%s\"\n", want, strings.Join(required, " "))
		if err := os.WriteFile(filepath.Join(work, "env"), []byte(env), 0o600); err != nil {
			t.Fatal(err)
		}
		ctl("reset-failed", helper)
		ctl("start", helper)
		if got := show(helper, "Result"); got != "success" {
			_ = exec.Command("journalctl", "--sync").Run()
			journal, _ := exec.Command("journalctl", "-u", helper, "-o", "cat", "--no-pager", "-n", "60").CombinedOutput()
			t.Fatalf("hold helper (want %d): Result=%s\n%s", want, got, journal)
		}
	}

	// The units: gated templates carry the admission drop-in in /etc (the
	// gate template the old one-line body for now; "other" none at all),
	// the blocker, the reference holder and the maintenance-style unit
	// carry none. This is the witness's only reload until the hold door's.
	for u, b := range units {
		writeFileT(t, filepath.Join(runDir, u), b)
	}
	old := "[Unit]\nConditionPathExists=" + managedboot.AdmittedMarker + "\n"
	writeFileT(t, filepath.Join(etcDir, gate+".d", managedboot.AdmissionDropInName), old)
	for _, u := range []string{slow, queued} {
		writeFileT(t, filepath.Join(etcDir, u+".d", managedboot.AdmissionDropInName), managedboot.AdmissionDropIn)
	}
	ctl("daemon-reload")
	ctl("start", instA)
	ctl("start", instB)
	if show(instA, "ActiveState") != "active" || show(instB, "ActiveState") != "active" {
		t.Fatal("the admitted box did not run its gated instances")
	}
	ctl("stop", instB)
	// B stays loaded, under the old drop-in: the active ref unit orders
	// after it, so systemd does not collect it.
	ctl("start", ref)
	if got := show(instB, "LoadState"); got != "loaded" {
		t.Fatalf("B is not loaded: LoadState=%s", got)
	}

	// Each refusal on its own, nothing written, no reload (the helper
	// fails if root made any systemctl call): the gate template on the
	// old body, then a required template with no drop-in at all.
	before := snapshot()
	runHelper(m.HoldWire(t, holdFirst), http.StatusForbidden, gate, slow, queued)
	if snapshot() != before {
		t.Fatal("a stale-drop-in refusal wrote into the admission directory")
	}
	runHelper(m.HoldWire(t, holdFirst), http.StatusForbidden, slow, queued, other)
	if snapshot() != before {
		t.Fatal("a missing-template refusal wrote into the admission directory")
	}
	// The gate template's drop-in rewritten on disk with no reload: B, still
	// loaded, carries the old condition until root reloads.
	writeFileT(t, filepath.Join(etcDir, gate+".d", managedboot.AdmissionDropInName), managedboot.AdmissionDropIn)
	if got := show(instB, "NeedDaemonReload"); got != "yes" {
		t.Fatalf("B after the rewrite: NeedDaemonReload=%s, want yes (loaded under the old drop-in)", got)
	}
	// Just before the commit: C still activating, Q queued behind the
	// blocker.
	ctl("start", "--no-block", instC)
	ctl("start", "--no-block", blocker)
	ctl("start", "--no-block", instQ)
	runHelper(m.HoldWire(t, holdFirst), http.StatusOK, gate, slow, queued)
	if id, held, err := managedboot.RootHold("/"); id != holdFirst || !held || err != nil {
		t.Fatalf("RootHold after the commit: %q %v %v", id, held, err)
	}
	if got := show(instB, "NeedDaemonReload"); got != "no" {
		t.Fatalf("B after root's reload: NeedDaemonReload=%s", got)
	}

	// After the commit: B (loaded under the old drop-in until root's own
	// reload) is refused, A keeps running, the maintenance unit starts.
	ctl("start", instB)
	if got := show(instB, "ActiveState"); got == "active" {
		t.Fatal("a gated instance started on a held box")
	}
	if got := show(instB, "ConditionResult"); got != "no" {
		t.Fatalf("held start of B: ConditionResult=%s", got)
	}
	if show(instA, "ActiveState") != "active" {
		t.Fatal("the hold stopped a running instance")
	}
	ctl("start", maint)
	if show(maint, "ActiveState") != "active" {
		t.Fatal("a maintenance unit did not start on a held box")
	}

	// Root's zero report, from systemd.
	// The door with production's hooks over "/", read through the
	// production client exactly as the heartbeat reads it
	// (ManagedHoldState, which asks for the hold), on a loopback server.
	door := &instancectl.Server{
		ManagedAdmission:  func() (bool, bool, error) { return managedboot.RootAdmission("/") },
		ManagedRequired:   func() ([]string, error) { return []string{gate, slow, queued}, nil },
		ManagedHeld:       func() (string, bool, error) { return managedboot.RootHold("/") },
		ManagedHeldMarker: func() (bool, error) { return managedboot.RootHeldMarker("/") },
		Systemctl: func(ctx context.Context, args ...string) (string, error) {
			out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
			return string(out), err
		},
		Logf: t.Logf,
	}
	door.ManagedHold = door.ProductionManagedHold()
	srv := httptest.NewServer(door.Handler())
	defer srv.Close()
	client := &instancectl.Client{Path: "control.sock", Dial: func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}
	heldActive := func() int {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		id, n, err := client.ManagedHoldState(ctx)
		if err != nil || id != holdFirst {
			t.Fatalf("ManagedHoldState: %q %d %v", id, n, err)
		}
		return n
	}
	// The unasked answer (the join's) still says held, and managed.
	{
		w := httptest.NewRecorder()
		door.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, instancectl.ManagedAdmissionPath, nil))
		var st instancectl.ManagedAdmissionState
		if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil || !st.Managed || !st.Admitted || !st.Held || st.HoldID != "" || st.HeldActive != nil {
			t.Fatalf("unasked GET %s: %d %s", instancectl.ManagedAdmissionPath, w.Code, w.Body)
		}
	}
	if n := heldActive(); n < 3 {
		t.Fatalf("held_active %d with A running, C activating and Q queued, want at least 3", n)
	}

	// A wrong-identity hold: refused, nothing written.
	before = snapshot()
	foreign := *m
	foreign.ID.Label = "box-9"
	w := httptest.NewRecorder()
	door.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, instancectl.ManagedHoldPath, bytes.NewReader(foreign.HoldWire(t, holdFirst))))
	if w.Code != http.StatusForbidden || snapshot() != before {
		t.Fatalf("wrong-identity hold: %d, directory changed %v", w.Code, snapshot() != before)
	}
	// The service uid cannot touch either hold file.
	scratch, err := os.MkdirTemp("/var/tmp", "carlos-service-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(scratch)
	if err = os.Chown(scratch, managedServiceUID, managedServiceUID); err != nil {
		t.Fatal(err)
	}
	forged := filepath.Join(scratch, "forged")
	if !asService(t, "printf x > "+forged) {
		t.Fatal("the service uid cannot write its own scratch: the witness proves nothing")
	}
	for _, attempt := range []string{
		"printf x > " + managedboot.HoldPath, "printf x > " + managedboot.HeldMarker,
		"rm -f " + managedboot.HeldMarker, "rm -f " + managedboot.HoldPath,
		"ln -s " + forged + " " + managedboot.HeldMarker, "ln " + forged + " " + managedboot.HoldPath,
		"mv " + forged + " " + managedboot.HoldPath,
	} {
		if asService(t, attempt) {
			t.Errorf("service uid succeeded: %s", attempt)
		}
	}
	if snapshot() != before {
		t.Fatal("the service uid changed the admission directory")
	}

	// Zero once A is stopped and C and Q are done. A start of a unit
	// whose start job is still running joins that job and waits for it, so
	// these return once the blocker, C and Q have finished (C and Q, if
	// their jobs are already done, are condition-skipped again).
	ctl("stop", instA)
	ctl("start", blocker)
	ctl("start", instC)
	ctl("start", instQ)
	if n := heldActive(); n != 0 {
		t.Fatalf("held_active %d once nothing runs, want 0", n)
	}
	if got := show(instQ, "ConditionResult"); got != "no" {
		t.Fatalf("the queued instance ran on a held box: ConditionResult=%s", got)
	}

}

// TestManagedHoldRootForgery (2c-lite Task 1, rule 21): as real root, a
// root-planted link at held or a held marker the service uid owns gives no
// hold id (the heartbeat carries none) and refuses a commit. Root runner
// only; fake roots under /var/tmp.
func TestManagedHoldRootForgery(t *testing.T) {
	requireManagedRoot(t)
	const holdFirst = "1111111111111111111111111111111111111111111111111111111111111111"
	for name, forge := range map[string]func(fm *roottest.ManagedRoot){
		"root-planted symlink at held": func(fm *roottest.ManagedRoot) {
			p := fm.Path(managedboot.HeldMarker)
			_ = os.Rename(p, p+".real")
			_ = os.Symlink("held.real", p)
		},
		"service-owned held": func(fm *roottest.ManagedRoot) {
			_ = os.Chown(fm.Path(managedboot.HeldMarker), managedServiceUID, managedServiceUID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir, err := os.MkdirTemp("/var/tmp", "carlos-hold-forgery-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(dir) })
			if err = os.Chmod(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			fm := roottest.NewManagedRootIn(t, dir)
			if id, err := managedboot.CommitHold(fm.Root, fm.HoldWire(t, holdFirst)); err != nil || id != holdFirst {
				t.Fatalf("commit: %q %v", id, err)
			}
			forge(fm)
			if id, held, err := managedboot.RootHold(fm.Root); id != "" || !held || err == nil {
				t.Fatalf("RootHold over a forgery: %q %v %v", id, held, err)
			}
			if id, err := managedboot.CommitHold(fm.Root, fm.HoldWire(t, holdFirst)); id != "" || !errors.Is(err, managedboot.ErrAdmissionRefused) {
				t.Fatalf("CommitHold over a forgery: %q %v", id, err)
			}
		})
	}
}
