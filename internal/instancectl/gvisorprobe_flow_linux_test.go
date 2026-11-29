//go:build linux

package instancectl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
)

var flowChecks = []string{"uid", "gid", "guest-nonroot", "CapInh", "CapPrm", "CapBnd", "CapAmb", "CapEff", "NoNewPrivs", "uname", "proc-version", "io-uring", "loopback", "public-tcp", "host-abstract", "host-fixture", "host-socket", "openat2", "read-error"}

type probeFlow struct {
	exitFields              *string
	s                       *Server
	root, group, fault      string
	mu                      sync.Mutex
	commandStatus           string
	recordReads             int
	identity, nonce         string
	nonces, events, logs    []string
	active                  bool
	runs, reloads, journals int
	callStart               time.Time
	listener                *net.UnixListener
	conn                    *net.UnixConn
	peer                    sync.WaitGroup
	entered, release        chan struct{}
}

func (f *probeFlow) event(name string) { f.mu.Lock(); f.events = append(f.events, name); f.mu.Unlock() }
func (f *probeFlow) write(name, value string) error {
	path := filepath.Join(f.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(value), 0600)
}
func (f *probeFlow) closePeer() {
	f.mu.Lock()
	listener, conn := f.listener, f.conn
	f.mu.Unlock()
	if listener != nil {
		listener.Close()
	}
	if conn != nil {
		conn.Close()
	}
	f.peer.Wait()
}
func newProbeFlow(t *testing.T) *probeFlow {
	t.Helper()
	root, err := os.MkdirTemp("", "pf")
	if err != nil {
		t.Fatal(err)
	}
	f := &probeFlow{root: root, group: "/" + parentSlices + "/" + gvisorProbeUnit, identity: "pin-a/identity-1"}
	t.Cleanup(func() { f.closePeer(); os.RemoveAll(root) })
	s, _ := gvisorStartFixture(t)
	f.s = s
	s.CgroupRoot = filepath.Join(root, "cg")
	s.DropInDir = filepath.Join(root, "units")
	s.gvisorIdentityTest = func() (string, error) { f.mu.Lock(); defer f.mu.Unlock(); return f.identity, nil }
	s.gvisorProbeIdentity = f.identity
	ops := &gvisorProbeOps{output: filepath.Join(root, "output"), procRoot: filepath.Join(root, "proc"),
		paths: func(nonce string) (string, string, string, error) {
			if _, _, _, err := GVisorProbePaths(nonce); err != nil {
				return "", "", "", err
			}
			f.mu.Lock()
			f.nonce = nonce
			if len(f.nonces) == 0 || f.nonces[len(f.nonces)-1] != nonce {
				f.nonces = append(f.nonces, nonce)
			}
			f.mu.Unlock()
			f.event("nonce")
			if f.fault == "paths" {
				return "", "", "", errors.New("fixture paths failure")
			}
			if f.fault == "abstract" {
				if err := f.write("a-"+nonce[:8], "occupied"); err != nil {
					return "", "", "", err
				}
			}
			if f.fault == "socket-exists" {
				if err := f.write("s-"+nonce[:8], "occupied"); err != nil {
					return "", "", "", err
				}
			}
			return filepath.Join(root, "s-"+nonce[:8]), filepath.Join(root, "a-"+nonce[:8]), filepath.Join(root, "fixture"), nil
		},
		prepareExe: func() error {
			f.event("exe")
			if f.fault == "fixture" {
				return f.write("fixture", "occupied")
			}
			if f.fault == "exe" {
				return errors.New("fixture exe failure")
			}
			return nil
		},
		openOutput: func(path string) (*os.File, error) { f.event("output"); return os.Open(path) },
	}
	s.gvisorProbeTestOps = ops
	plan := func() ([]byte, execsandbox.MountLayout, error) {
		return gvisorBundlePlan(ProbeDirName, roleProbe, 0, gvisorInputs{
			User: execsandbox.User{UID: 1001, GID: 1001}, NOFILE: execsandbox.Rlimit{Type: "RLIMIT_NOFILE", Soft: 1024, Hard: 1024}, App: SystemBinary, Live: "/run/carlos-control/exe/_probe/live", Nonce: s.gvisorProbeNonce,
		})
	}
	s.gvisorBundleTestOps = &gvisorBundleOps{
		layout: func(host string, role Role, gen uint64) ([]byte, execsandbox.MountLayout, error) { return plan() },
		writeRootfs: func(string, execsandbox.MountLayout) error {
			f.event("skeleton")
			if f.fault == "skeleton" {
				return errors.New("fixture skeleton failure")
			}
			return f.write("skeleton", "prepared")
		},
		writeBundle: func(_ string, raw []byte) error { f.event("bundle"); return f.write("bundle", string(raw)) },
		verify: func(string, Role, uint64) error {
			f.event("verify")
			if f.fault == "bundle" {
				return errors.New("fixture bundle failure")
			}
			got, err := os.ReadFile(filepath.Join(root, "bundle"))
			if err != nil {
				return err
			}
			want, _, err := plan()
			if err != nil {
				return err
			}
			return execsandbox.CompareBundle(got, want)
		},
	}
	s.removeSandbox = func(id string) error {
		if id != "probe" {
			return errors.New("unexpected fixture removal")
		}
		f.mu.Lock()
		active := f.active
		f.mu.Unlock()
		if active {
			return errors.New("removed active probe")
		}
		f.event("remove")
		if f.fault == "remove" && f.runs > 0 {
			return errors.New("fixture removal failure")
		}
		for _, name := range []string{"bundle", "skeleton"} {
			if err := os.Remove(filepath.Join(root, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return nil
	}
	s.Journal = func(ctx context.Context, args ...string) (string, error) {
		// Only this attempt's lines: a --since bound no earlier than the
		// probe's start, so a failure never replays older probes' journal.
		if len(args) != 5 || strings.Join(args[:3], " ") != "--no-pager --output=cat --lines=20" || args[4] != "--unit="+gvisorProbeUnit || !strings.HasPrefix(args[3], "--since=@") {
			t.Error(args)
		} else if since, err := strconv.ParseInt(strings.TrimPrefix(args[3], "--since=@"), 10, 64); err != nil || since > time.Now().Unix() || (!f.callStart.IsZero() && since < f.callStart.Unix()) {
			// Within this probe call, allowing whole-second truncation.
			t.Error("journal window not bounded to this attempt", args[3], f.callStart)
		}
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 5*time.Second {
			t.Error("unbounded diagnostic context")
		}
		f.mu.Lock()
		f.journals++
		f.mu.Unlock()
		return strings.Repeat("x", 12000) + "journal-tail", nil
	}
	s.Logf = func(format string, args ...any) {
		f.mu.Lock()
		f.logs = append(f.logs, fmt.Sprintf(format, args...))
		f.mu.Unlock()
	}
	for name, value := range map[string]string{"cgroup.events": "populated 0\n", "cgroup.procs": "101\n102\n103\n104\n", "memory.max": "301989888", "memory.high": fmt.Sprint(execsandbox.KernelMemoryHigh(271790892)), "memory.swap.max": "301989888", "pids.max": "320", "cpu.weight": "50", "io.weight": "default 50", "cpu.max": "50000 100000"} {
		if err := f.write("cg"+f.group+"/"+name, value); err != nil {
			t.Fatal(err)
		}
	}
	pin, _ := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	for _, p := range []struct{ pid, exe, args, children string }{
		{"101", execsandbox.RunscPath(pin), "runsc\x00run\x00probe", "102 103 104"},
		{"102", execsandbox.RunscPath(pin), "runsc\x00gofer\x00probe", ""},
		{"103", filepath.Join(execsandbox.RunscDir(pin), "gvisor-bin/gvisor_sentry"), "gvisor_sentry", ""},
		{"104", filepath.Join(execsandbox.RunscDir(pin), "gvisor-bin/runsc-fd-parking"), "runsc-fd-parking", ""},
	} {
		for name, value := range map[string]string{"cgroup": "0::" + f.group + "\n", "cmdline": p.args, "task/" + p.pid + "/children": p.children} {
			if err := f.write("proc/"+p.pid+"/"+name, value); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(p.exe, filepath.Join(root, "proc", p.pid, "exe")); err != nil {
			t.Fatal(err)
		}
	}
	shown := gvisorShownFixture(t, ProbeDirName, roleProbe)
	source, _ := gvisorDropIn(pin, ProbeDirName, roleProbe, gvisorTestLayout(t, ProbeDirName, roleProbe))
	s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		query := strings.Join(args, " ")
		switch args[0] {
		case "list-units", "list-jobs":
			f.event(args[0])
			return "", nil
		case "daemon-reload":
			f.mu.Lock()
			f.reloads++
			f.commandStatus = "code=(null) ; status=0/0"
			f.mu.Unlock()
			f.event("reload")
			if f.fault == "reload" {
				return "", errors.New("fixture reload failure")
			}
			return "", nil
		case "cat":
			return source, nil
		case "start":
			if args[1] != gvisorProbeUnit {
				return "", errors.New("unexpected start")
			}
			f.event("start")
			if f.fault == "no-socket" {
				return "", nil
			}
			if f.fault == "start" {
				return "", errors.New("fixture start failure")
			}
			if _, err := os.Lstat(ops.output); !errors.Is(err, os.ErrNotExist) {
				t.Error("old output not removed before start")
			}
			f.mu.Lock()
			nonce := f.nonce
			f.mu.Unlock()
			// The host fixture and abstract listener exist before the guest starts.
			if _, err := os.Stat(filepath.Join(root, "fixture")); err != nil {
				t.Error(err)
			}
			if _, err := os.Stat(filepath.Join(root, "a-"+nonce[:8])); err != nil {
				t.Error(err)
			}
			listener, err := net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: filepath.Join(root, "s-"+nonce[:8])})
			if err != nil {
				return "", err
			}
			f.mu.Lock()
			f.listener = listener
			f.active = true
			f.runs++
			f.mu.Unlock()
			if err := f.write("cg"+f.group+"/cgroup.events", "populated 1\n"); err != nil {
				return "", err
			}
			f.peer.Add(1)
			go f.serve(nonce, listener)
			return "", nil
		case "stop":
			f.closePeer()
			f.mu.Lock()
			f.active = false
			runs := f.runs
			f.mu.Unlock()
			f.event("stop")
			if f.fault == "cleanup" && runs > 0 {
				return "", errors.New("fixture stop failure")
			}
			return "", f.write("cg"+f.group+"/cgroup.events", "populated 0\n")
		case "show":
			if f.fault == "cleanup" {
				f.mu.Lock()
				outputRead := false
				for _, event := range f.events {
					if event == "output" {
						outputRead = true
					}
				}
				f.mu.Unlock()
				if outputRead {
					return "", errors.New("fixture cleanup show failure")
				}
			}

			if strings.Contains(query, "InvocationID,ExecStopPost") {
				f.mu.Lock()
				f.recordReads++
				runs, status := f.runs, f.commandStatus
				f.mu.Unlock()
				if runs == 0 {
					return "InvocationID=\n", nil
				}
				return "InvocationID=old\nExecStopPost={ path=" + execsandbox.RunscPath(pin) + " ; argv[]=" + execsandbox.RunscPath(pin) + " --root=/run/carlos-runsc delete -force probe ; ignore_errors=no ; " + status + " }", nil
			}
			if strings.Contains(query, runProofProperties) {
				f.mu.Lock()
				active, runs := f.active, f.runs
				f.mu.Unlock()
				out := systemd257Stopped(gvisorProbeUnit)
				if runs == 0 {
					out = strings.Replace(out, "InvocationID="+parseShow(out)["InvocationID"], "InvocationID=", 1)
				}
				if active {
					out = strings.ReplaceAll(strings.ReplaceAll(out, "MainPID=0", "MainPID=101"), "ActiveState=inactive", "ActiveState=active")
				}
				if f.fault == "prior-job" && runs == 0 {
					out = strings.Replace(out, "Job=\n", "Job=42\n", 1)
				}
				return out, nil
			}
			if strings.Contains(query, "MainPID,ControlPID,ControlGroup,ActiveState") {
				f.event("pids")
				return "MainPID=101\nControlPID=0\nControlGroup=" + f.group + "\nActiveState=active", nil
			}
			if strings.Contains(query, "Result,ExecMainCode,ExecMainStatus") {
				f.event("exit")
				if f.fault == "exit" {
					return "Result=timeout\nExecMainCode=2\nExecMainStatus=9", nil
				}
				if f.exitFields != nil {
					return "Result=success\n" + *f.exitFields, nil
				}
				return "Result=success\nExecMainCode=1\nExecMainStatus=0", nil
			}
			f.event("assert")
			if f.fault == "unit" {
				return strings.Replace(shown, "User=root", "User=carlos", 1), nil
			}
			return shown, nil
		}
		return "", fmt.Errorf("unexpected fixture systemctl: %v", args)
	}
	return f
}
func (f *probeFlow) serve(nonce string, listener *net.UnixListener) {
	defer f.peer.Done()
	conn, err := listener.AcceptUnix()
	if err != nil {
		return
	}
	f.mu.Lock()
	f.conn = conn
	f.mu.Unlock()
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	if f.entered != nil {
		close(f.entered)
		<-f.release
	}
	f.event("challenge")
	challenge := nonce + "\n"
	if f.fault == "challenge" {
		challenge = strings.Repeat("0", 64) + "\n"
	}
	if _, err = io.WriteString(conn, challenge); err != nil {
		return
	}
	ack := make([]byte, len(challenge))
	if _, err = io.ReadFull(conn, ack); err != nil {
		return
	}
	if string(ack) != nonce+"\n" {
		return
	}
	f.event("ack")
	rep := ProbeReport{Ready: true, Nonce: nonce}
	for _, check := range flowChecks {
		verdict := "ok"
		if f.fault == "guest/"+check {
			verdict = "fail"
			rep.Ready = false
		}
		rep.Lines = append(rep.Lines, VerdictLine{Check: check, Verdict: verdict})
	}
	if f.fault == "nonce" {
		rep.Nonce = strings.Repeat("1", 64)
	}
	if f.fault == "missing-check" {
		rep.Lines = rep.Lines[1:]
	}
	raw, _ := json.Marshal(rep)
	if f.fault == "json" {
		raw = []byte("{")
	}
	if f.fault == "oversize" {
		raw = []byte(strings.Repeat("x", 65537))
	}
	if f.fault != "output" {
		if err := os.WriteFile(f.s.gvisorProbeTestOps.output, raw, 0600); err != nil {
			return
		}
	}
	f.mu.Lock()
	if f.fault == "pin-during" {
		f.identity = "pin-b/identity-2"
	}
	if f.fault != "settlement" {
		f.commandStatus = "code=exited ; status=0"
		f.active = false
	}
	f.mu.Unlock()
	if f.fault != "settlement" {
		_ = f.write("cg"+f.group+"/cgroup.events", "populated 0\n")
	}
}

func TestGVisorFix1ProbeFlow(t *testing.T) {
	f := newProbeFlow(t)
	for i := 0; i < 2; i++ {
		if i == 1 {
			f.s.Systemctl(t.Context(), "daemon-reload")
		}
		if rep := f.s.runGVisorProbe(t.Context()); !rep.Ready {
			t.Fatal(i, rep)
		}
		if err := f.s.sandboxAdmission(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if f.runs != 2 || len(f.nonces) != 2 || f.nonces[0] == f.nonces[1] || f.reloads < 5 || f.journals != 0 || f.recordReads != 0 {
		t.Fatal(f.runs, f.nonces, f.reloads, f.logs)
	}
	for _, name := range []string{"bundle", "skeleton", "fixture"} {
		if _, err := os.Lstat(filepath.Join(f.root, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("leftover", name, err)
		}
	}
	position := -1
	for _, name := range []string{"nonce", "exe", "bundle", "verify", "assert", "start", "challenge", "pids", "ack", "exit", "output", "remove", "reload"} {
		found := -1
		for i := position + 1; i < len(f.events); i++ {
			if f.events[i] == name {
				found = i
				break
			}
		}
		if found < 0 {
			t.Fatalf("missing ordered %s: %v", name, f.events)
		}
		position = found
	}
	f.mu.Lock()
	f.identity = "pin-b/identity-1"
	f.mu.Unlock()
	if err := f.s.sandboxAdmission(t.Context()); err == nil {
		t.Fatal("pin change reused pass")
	}
}

func TestGVisorFix1ProbeFailures(t *testing.T) {
	faults := []string{"prior-job", "exe", "bundle", "unit", "start", "challenge", "pids", "limits", "settlement", "exit", "output", "json", "oversize", "nonce", "missing-check", "pin-during", "cleanup", "baseline", "runtime", "identity", "paths", "fixture", "abstract", "socket-exists", "skeleton", "remove", "reload", "output-reset", "no-socket"}
	for _, check := range flowChecks {
		faults = append(faults, "guest/"+check)
	}
	for _, fault := range faults {
		t.Run(fault, func(t *testing.T) {
			f := newProbeFlow(t)
			f.fault = fault
			switch fault {
			case "identity":
				f.s.gvisorIdentityTest = func() (string, error) { return "", execsandbox.ErrRunsc }
			case "output-reset":
				if err := f.write("output/keep", "occupied"); err != nil {
					t.Fatal(err)
				}
			case "pids":
				if err := f.write("proc/104/cgroup", "0::/outside\n"); err != nil {
					t.Fatal(err)
				}
			case "limits":
				if err := f.write("cg"+f.group+"/memory.high", "1"); err != nil {
					t.Fatal(err)
				}
			case "baseline":
				f.s.SandboxBaseline = func() error { return errors.New("fixture baseline failure") }
			case "runtime":
				f.s.SandboxRunsc = func(context.Context) error { return execsandbox.ErrRunsc }
			}
			ctx := t.Context()
			if fault == "settlement" || fault == "no-socket" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, time.Second)
				defer cancel()
			}
			// A passing start-up mount line is prepended to every report in
			// production; the pre-start log must still name this failure.
			f.s.startLines = []VerdictLine{{Check: "mountpoint-data-instances", Verdict: "pass"}}
			f.callStart = time.Now()
			rep := f.s.runGVisorProbe(ctx)
			if rep.Ready {
				t.Fatal("failed proof accepted")
			}

			expected := map[string]string{"prior-job": "probe-cleanup", "exe": "probe-exe", "bundle": "bundle", "unit": "unit", "start": "start", "challenge": "host-socket", "pids": "runtime-cgroup", "limits": "limits", "settlement": "probe-stop", "exit": "probe-exit", "output": "probe-output", "json": "probe-output", "oversize": "probe-output", "nonce": "probe-checks", "missing-check": "probe-checks", "pin-during": "runsc", "cleanup": "probe-cleanup", "baseline": "exec-sandbox", "runtime": "exec-sandbox", "identity": "runsc", "paths": "nonce", "fixture": "host-fixture", "abstract": "host-abstract", "socket-exists": "host-socket", "skeleton": "bundle", "remove": "probe-cleanup", "reload": "bundle", "output-reset": "probe-output", "no-socket": "host-socket"}[fault]
			if strings.HasPrefix(fault, "guest/") {
				expected = "probe-checks"
			}
			var fails []VerdictLine
			for _, line := range rep.Lines {
				if line.Verdict == "fail" {
					fails = append(fails, line)
				}
			}
			if len(rep.Lines) != 2 || len(fails) != 1 || fails[0].Check != expected {
				t.Fatalf("wrong failure: %+v, want %s", rep, expected)
			}
			w := httptest.NewRecorder()
			f.s.Handler().ServeHTTP(w, gvisorStartRequest(f.s))
			if w.Code != http.StatusServiceUnavailable {
				t.Fatal(w.Code, w.Body)
			}
			// The unit's journal is read only once its start was asked for;
			// an earlier failure logs its verdict line alone.
			wantJournal := 0
			f.mu.Lock()
			if slices.Contains(f.events, "start") {
				wantJournal = 1
			}
			f.mu.Unlock()
			if f.journals != wantJournal || len(f.logs) != 1 || len(f.logs[0]) > 4200 || strings.Contains(f.logs[0], "journal-tail") != (wantJournal == 1) {
				t.Fatal("diagnostic not bounded", fault, f.journals, f.runs, len(f.logs), f.logs)
			}
			if wantJournal == 0 && !strings.Contains(f.logs[0], "not started: "+expected+" ") {
				t.Fatalf("pre-start log does not name the failure %s: %s", expected, f.logs[0])
			}
			f.s.mu.Lock()
			token := f.s.gvisorProbeIdentity
			f.s.mu.Unlock()
			if token != "" {
				t.Fatal("failure retained previous pass")
			}
		})
	}
}

func TestGVisorFix1RunningProbeKeepsPass(t *testing.T) {
	f := newProbeFlow(t)
	if rep := f.s.runGVisorProbe(t.Context()); !rep.Ready {
		t.Fatal(rep)
	}
	f.entered, f.release = make(chan struct{}), make(chan struct{})
	f.fault = "guest/uid"
	done := make(chan ProbeReport, 1)
	go func() { done <- f.s.runGVisorProbe(context.Background()) }()
	<-f.entered
	// Release the fake guest even if an assertion fails.
	finished := false
	defer func() {
		if !finished {
			close(f.release)
			<-done
		}
	}()
	if rep, ok := f.s.Ready(); !ok {
		t.Error("running probe revoked pass", rep)
	}
	next := f.s.sandboxHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	w := httptest.NewRecorder()
	next.ServeHTTP(w, gvisorStartRequest(f.s))
	if w.Code != 204 {
		t.Error("running probe blocked start", w.Code, w.Body)
	}
	close(f.release)
	rep := <-done
	finished = true
	if rep.Ready {
		t.Error("failed replacement probe accepted")
	}
	if err := f.s.sandboxAdmission(t.Context()); err == nil {
		t.Error("completed failure left starts admitted")
	}
}

func TestGVisorProbeExitDiagnosticsOnly(t *testing.T) {
	for _, fields := range []string{"ExecMainCode=0\nExecMainStatus=0", "ExecMainCode=\nExecMainStatus=", ""} {
		t.Run(fields, func(t *testing.T) {
			for _, fault := range []string{"", "nonce", "guest/uid", "exit"} {
				t.Run(fault, func(t *testing.T) {
					f := newProbeFlow(t)
					f.exitFields = &fields
					f.fault = fault
					rep := f.s.runGVisorProbe(t.Context())
					if rep.Ready != (fault == "") {
						t.Fatal(fault, rep)
					}
				})
			}
		})
	}
}
