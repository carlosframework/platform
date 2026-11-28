//go:build linux && rootrunner

package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"golang.org/x/sys/unix"
)

func TestRootGVisorMeasuredHardening(t *testing.T) {
	f := newGVisorFixture(t)
	for _, kind := range []string{"run", "probe", "build"} {
		if !t.Run(kind, func(t *testing.T) {
			caseFixture := *f
			f := &caseFixture
			f.t = t
			unit := f.start(kind)
			f.checkHardening(unit)
			f.exercise(kind, unit)
			f.stop(unit)
			f.assertRootfs()
		}) {
			t.Fatal("candidate hardening/guest contract refused; no property removed")
		}
	}
}

func TestRootGVisorMeasuredTrampoline(t *testing.T) {
	f := newGVisorFixture(t)
	unit := f.start("run")
	f.checkHardening(unit)
	f.exercise("run", unit)
	f.stop(unit)
	f.assertRootfs()
}

func (f *gvisorFixture) start(kind string) string {
	t := f.t
	t.Helper()
	f.serial++
	id := fmt.Sprintf("fixture-%s-%d", kind, f.serial)
	bundle := f.bundle(kind, id)
	unit := "carlos-gvisor-" + id + ".service"
	path := "/run/systemd/system/" + unit
	load, err := gvisorCommand(5*time.Second, "systemctl", "show", unit, "--property=LoadState", "--value")
	if err != nil || strings.TrimSpace(load) != "not-found" {
		t.Fatalf("fixture unit already loaded: %s %v", load, err)
	}
	skeleton := gvisorRunSkeleton
	if kind == "probe" {
		skeleton = gvisorProbeSkeleton
	}
	if kind == "build" {
		skeleton = gvisorBuildSkeleton
	}
	var lines []string
	for _, line := range strings.Split(skeleton, "\n") {
		if strings.HasPrefix(line, "BindsTo=") || strings.HasPrefix(line, "Requires=") || strings.HasPrefix(line, "After=") || strings.HasPrefix(line, "Before=") {
			continue
		}
		if strings.HasPrefix(line, "Slice=") {
			line = "Slice=carlos-gvisor-fixture.slice"
		}
		line = strings.ReplaceAll(line, "%I", gvisorFixtureHost)
		line = strings.ReplaceAll(line, "%i", gvisorFixtureHost)
		if strings.HasPrefix(line, "StandardOutput=") && kind == "run" {
			line = "StandardOutput=journal"
		}
		lines = append(lines, line)
	}
	// Test-only substitutions cover deployment dependencies, slice, log sink,
	// and the independent exit-environment witness. R-T2b selects overlay none.
	debugFlags := ""
	if kind == "build" {
		logDir := "/run/carlos-runsc/build-logs-" + id
		if err := os.Mkdir(logDir, 0700); err != nil {
			t.Fatal(err)
		}
		debugFlags = " --debug --debug-log=" + logDir + "/ --debug-log-format=text"
	}
	body := strings.Join(lines, "\n") + "\n" + gvisorCandidateHardening + "\nExecStartPre=-" + f.runtime + " --root=/run/carlos-runsc delete -force " + id + "\nExecStart=" + f.runtime + " --root=/run/carlos-runsc --ignore-cgroups --network=none --host-uds=create --overlay2=none " + execsandbox.RunscPlatform + " " + execsandbox.RunscDirectFS + debugFlags + " run --bundle " + bundle + " " + id + "\n"
	if kind != "build" {
		body += "ExecStop=-" + f.runtime + " --root=/run/carlos-runsc kill " + id + " TERM\n"
	}
	if kind == "run" {
		body += "ExecStopPost=/opt/carlos/carlos gvisor-test-exit-env " + id + "\n"
		body += "ExecStopPost=/opt/carlos/carlos instance-exit --sandbox=gvisor run " + gvisorFixtureHost + "\n"
	}
	body += "ExecStopPost=-" + f.runtime + " --root=/run/carlos-runsc delete -force " + id + "\n"
	if kind == "build" {
		body += "ReadWritePaths=/var/lib/carlos/work/out /var/lib/carlos/work/tmp /var/lib/carlos/work/home /var/lib/carlos/work/cache\nStandardOutput=append:/var/lib/carlos/work/diagnostics\nStandardError=inherit\n"
	}
	// Ancestors belong exclusively to this root fixture. Unlink never follows
	// the leaf, so stale output cannot survive into this invocation.
	output := map[string]string{"probe": "/run/carlos-control/gvisor-probe.out", "build": "/var/lib/carlos/work/diagnostics"}[kind]
	if output != "" {
		if err := unix.Unlink(output); err != nil && !errors.Is(err, unix.ENOENT) {
			t.Fatal(err)
		}
	}
	h, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.WriteString(body)
	cerr := h.Close()
	if err != nil || cerr != nil {
		t.Fatal(err, cerr)
	}
	t.Cleanup(func() {
		if t.Failed() {
			f.diagnostics(unit)
		}
		if out, err := gvisorCommand(30*time.Second, "systemctl", "stop", unit); err != nil {
			t.Errorf("cleanup stop: %s %v", out, err)
		}
		if err := os.Remove(path); err != nil {
			t.Error(err)
		}
		if out, err := gvisorCommand(10*time.Second, "systemctl", "daemon-reload"); err != nil {
			t.Errorf("reload cleanup: %s %v", out, err)
		}
		gvisorCommand(5*time.Second, "systemctl", "reset-failed", unit)
	})
	if out, err := gvisorCommand(10*time.Second, "systemctl", "daemon-reload"); err != nil {
		t.Fatalf("reload: %s %v", out, err)
	}
	if out, err := gvisorCommand(30*time.Second, "systemctl", "start", unit); err != nil {
		f.diagnostics(unit)
		t.Fatalf("start %s: %s %v", kind, out, err)
	}
	return unit
}

func (f *gvisorFixture) checkHardening(unit string) {
	t := f.t
	t.Helper()
	args := []string{"show", unit, "--property=LimitNOFILE", "--property=LimitNOFILESoft"}
	for name := range execsandbox.GVisorHardening() {
		args = append(args, "--property="+name)
	}
	out, err := gvisorCommand(5*time.Second, "systemctl", args...)
	if err != nil {
		t.Fatal(out, err)
	}
	t.Logf("effective %s:\n%s", unit, out)
	props := gvisorProperties(out)
	for name, want := range execsandbox.GVisorHardening() {
		got := props[name]
		// systemctl exposes these bool settings as yes/no; there is no generic
		// truthiness conversion that could hide a weaker setting.
		// Explicit systemctl readback normalization measured on this runner.
		wire := map[string]string{"yes": "yes", "strict": "strict", "native": "native"}[want]
		if wire == "" || got != wire {
			t.Errorf("%s=%q, candidate=%q", name, got, want)
		}
	}
	if props["LimitNOFILE"] != strconv.FormatUint(f.nofile.Max, 10) || props["LimitNOFILESoft"] != strconv.FormatUint(f.nofile.Cur, 10) {
		t.Fatalf("native NOFILE defaults differ: %s", out)
	}
}

func (f *gvisorFixture) diagnostics(unit string) {
	f.t.Helper()
	if strings.Contains(unit, "fixture-build-") {
		id := strings.TrimSuffix(strings.TrimPrefix(unit, "carlos-gvisor-"), ".service")
		logDir := "/run/carlos-runsc/build-logs-" + id
		for _, message := range f.bisectDebugErrors(logDir) {
			f.t.Logf("build runsc debug error: %s", message)
		}
		entries, err := os.ReadDir(logDir)
		if err != nil {
			f.t.Logf("build runsc debug directory: %v", err)
		}
		for i, entry := range entries {
			if i >= 8 {
				break
			}
			if !entry.Type().IsRegular() {
				continue
			}
			h, err := os.Open(filepath.Join(logDir, entry.Name()))
			if err != nil {
				f.t.Logf("build runsc debug open: %v", err)
				continue
			}
			if st, err := h.Stat(); err == nil && st.Size() > 16<<10 {
				h.Seek(-16<<10, io.SeekEnd)
			}
			b, readErr := io.ReadAll(io.LimitReader(h, 16<<10))
			h.Close()
			f.t.Logf("build runsc debug %s (last 16 KiB):\n%s\nread error: %v", entry.Name(), b, readErr)
		}
		h, err := os.Open("/var/lib/carlos/work/diagnostics")
		if err != nil {
			f.t.Logf("build diagnostics: %v", err)
		} else {
			b, readErr := io.ReadAll(io.LimitReader(h, 64<<10))
			h.Close()
			f.t.Logf("build diagnostics (first 64 KiB):\n%s\nread error: %v", b, readErr)
		}
	}
	out, _ := gvisorCommand(5*time.Second, "systemctl", "show", unit, "--property=ActiveState", "--property=SubState", "--property=Result", "--property=ExecMainStatus", "--property=InvocationID")
	f.t.Log(out)
	out, _ = gvisorCommand(5*time.Second, "journalctl", "-u", unit, "--no-pager", "-n", "35")
	f.t.Log(out)
	out, _ = gvisorCommand(5*time.Second, "journalctl", "-k", "--no-pager", "-n", "60")
	f.t.Logf("kernel diagnostics:\n%s", out)
	out, _ = gvisorCommand(5*time.Second, "journalctl", "-t", "systemd-coredump", "--no-pager", "-n", "20")
	f.t.Logf("coredump diagnostics:\n%s", out)
}

func (f *gvisorFixture) exercise(kind, unit string) {
	t := f.t
	t.Helper()
	switch kind {
	case "run":
		path := "/run/carlos/instances/" + gvisorFixtureHost + "/app.sock"
		deadline := time.Now().Add(12 * time.Second)
		var conn net.Conn
		var err error
		for time.Now().Before(deadline) {
			conn, err = net.DialTimeout("unix", path, 200*time.Millisecond)
			if err == nil {
				break
			}
			state, _ := gvisorCommand(2*time.Second, "systemctl", "show", unit, "--property=ActiveState", "--value")
			if strings.TrimSpace(state) != "active" && strings.TrimSpace(state) != "activating" {
				f.diagnostics(unit)
				t.Fatalf("real trampoline refused before host socket: %v", err)
			}
			time.Sleep(50 * time.Millisecond)
		}
		if err != nil {
			f.diagnostics(unit)
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(3 * time.Second))
		var e gvisorGuestEvidence
		if err := json.NewDecoder(conn).Decode(&e); err != nil {
			t.Fatal(err)
		}
		f.checkGuest(e, true, "241591905")
	case "probe":
		f.waitFinished(unit, false)
		raw, err := os.ReadFile("/run/carlos-control/gvisor-probe.out")
		if err != nil {
			t.Fatal(err)
		}
		report, err := gvisorProbeReport(raw, f.probeNonce)
		if err != nil {
			t.Fatalf("probe output %q: %v", raw, err)
		}
		found := map[string]bool{}
		for _, line := range report.Lines {
			found[line.Check] = true
			if line.Check == "gvisor-readiness" {
				continue
			}
			if line.Verdict != "ok" {
				t.Errorf("probe %s: %s %s", line.Check, line.Verdict, line.Detail)
			}
		}
		for _, name := range []string{"guest-nonroot", "CapEff", "CapBnd", "NoNewPrivs", "openat2"} {
			if !found[name] {
				t.Errorf("missing probe check %s", name)
			}
		}
		if report.Ready {
			t.Error("measurement probe claimed complete readiness")
		}
	case "build":
		f.waitFinished(unit, true)
		raw, err := os.ReadFile("/var/lib/carlos/work/out/evidence.json")
		if err != nil {
			f.diagnostics(unit)
			t.Fatal(err)
		}
		var e gvisorGuestEvidence
		if err := json.Unmarshal(raw, &e); err != nil {
			t.Fatal(err)
		}
		f.checkGuest(e, false, "966367638")
		if e.FileSizeLimit.Cur != 33554432 || e.FileSizeLimit.Max != 33554432 || e.FileSizeError != "EFBIG" {
			t.Fatalf("guest file-size boundary: limit=%+v error=%q", e.FileSizeLimit, e.FileSizeError)
		}
		diagnostics, err := os.ReadFile("/var/lib/carlos/work/diagnostics")
		if err != nil || !strings.Contains(string(diagnostics), "compiler-shaped diagnostics") {
			t.Fatalf("compiler diagnostics: %q %v", diagnostics, err)
		}
	}
}

func (f *gvisorFixture) checkGuest(e gvisorGuestEvidence, child bool, limit string) {
	t := f.t
	t.Helper()
	t.Logf("guest evidence: %+v", e)
	if e.UID != f.uid || e.GID != f.gid {
		t.Errorf("guest identity %d:%d, want carlos %d:%d", e.UID, e.GID, f.uid, f.gid)
	}
	if child && (e.PPID != 1 || e.PID == 1) {
		t.Errorf("trampoline did not supervise guest: pid=%d ppid=%d", e.PID, e.PPID)
	}
	if e.MemoryLimit != limit {
		t.Errorf("GOMEMLIMIT=%q want %s", e.MemoryLimit, limit)
	}
	props := map[string]string{}
	for _, line := range strings.Split(e.Status, "\n") {
		k, v, _ := strings.Cut(line, ":")
		props[k] = strings.TrimSpace(v)
	}
	for _, name := range []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"} {
		if props[name] != "0000000000000000" {
			t.Errorf("guest %s=%q", name, props[name])
		}
	}
	if props["NoNewPrivs"] != "1" {
		t.Errorf("guest NoNewPrivs=%q", props["NoNewPrivs"])
	}
	if e.Limits.Max != f.nofile.Max || e.Limits.Cur < f.nofile.Cur {
		t.Errorf("guest NOFILE=%+v native=%+v", e.Limits, f.nofile)
	}
	if !e.Permitted || !e.LeafRefused || !e.ParentRefused || !e.EscapeRefused {
		t.Error("guest openat2 contract failed")
	}
}

func (f *gvisorFixture) waitFinished(unit string, remain bool) {
	t := f.t
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		out, err := gvisorCommand(3*time.Second, "systemctl", "show", unit, "--property=ActiveState", "--property=SubState", "--property=ExecMainStatus", "--property=Result")
		if err != nil {
			t.Fatal(out, err)
		}
		p := gvisorProperties(out)
		if p["ActiveState"] == "failed" {
			f.diagnostics(unit)
			t.Fatalf("guest refused: %s", out)
		}
		if p["ActiveState"] == "inactive" || remain && p["SubState"] == "exited" {
			if p["ExecMainStatus"] != "0" || p["Result"] != "success" {
				t.Fatal(out)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	f.diagnostics(unit)
	t.Fatal("bounded guest completion timed out")
}

func (f *gvisorFixture) stop(unit string) {
	t := f.t
	t.Helper()
	before, err := gvisorCommand(5*time.Second, "systemctl", "show", unit, "--property=InvocationID", "--property=ControlGroup")
	if err != nil {
		t.Fatal(before, err)
	}
	p := gvisorProperties(before)
	if out, err := gvisorCommand(30*time.Second, "systemctl", "stop", unit); err != nil {
		t.Fatalf("stop: %s %v", out, err)
	}
	after, err := gvisorCommand(5*time.Second, "systemctl", "show", unit, "--property=ActiveState", "--property=Result")
	if err != nil || gvisorProperties(after)["ActiveState"] != "inactive" || gvisorProperties(after)["Result"] != "success" {
		t.Fatalf("stop result: %s %v", after, err)
	}
	if cg := p["ControlGroup"]; cg != "" {
		err := filepath.WalkDir(filepath.Join("/sys/fs/cgroup", cg), func(path string, d os.DirEntry, err error) error {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if d.Name() == "cgroup.procs" {
				b, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				if len(strings.TrimSpace(string(b))) != 0 {
					return fmt.Errorf("nonempty cgroup %s: %s", path, b)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(unit, "fixture-run-") {
		path := "/run/carlos/instances/" + gvisorFixtureHost + "/" + instancectl.ExitRecordName(instancectl.RoleRun, p["InvocationID"])
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var rec instancectl.ExitRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatal(err)
		}
		id := strings.TrimSuffix(strings.TrimPrefix(unit, "carlos-gvisor-"), ".service")
		expected, err := gvisorExitEnvironment(id)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Invocation != p["InvocationID"] || rec.Result != "success" || !gvisorSameExit(rec, expected) {
			t.Fatalf("exit hook record: %s", raw)
		}
		var st unix.Stat_t
		if err := unix.Stat(path, &st); err != nil {
			t.Fatal(err)
		}
		if st.Uid != uint32(f.uid) || st.Gid != uint32(f.gid) || st.Mode&0777 != 0600 {
			t.Fatalf("exit owner/mode: %+v", st)
		}
		graceful, err := os.ReadFile("/data/instances/" + gvisorFixtureHost + "/graceful")
		if err != nil || string(graceful) != "SIGTERM" {
			t.Fatalf("guest SIGTERM receipt: %q %v", graceful, err)
		}
		t.Logf("exit record matched hook environment: code=%s status=%s", rec.Code, rec.Status)
		var keys map[string]any
		json.Unmarshal(raw, &keys)
		if _, ok := keys["kind"]; ok {
			t.Fatal("exit record gained kind")
		}
	}
}
