package instancectl

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancefs"
)

var errGVisorProbe = errors.New("EXEC-SANDBOX-PROBE")

func GVisorProbePaths(nonce string) (socket, abstract, fixture string, err error) {
	raw, e := hex.DecodeString(nonce)
	if e != nil || len(raw) != 32 || hex.EncodeToString(raw) != nonce {
		return "", "", "", errGVisorProbe
	}
	return "/run/carlos/instances/_probe/gv-" + nonce + ".sock", "@carlos-gvisor-" + nonce, "/run/carlos-control/gvisor-fixture-" + nonce, nil
}

func (s *Server) gvisorRuntimeIdentity() (string, error) {
	if s.gvisorIdentityTest != nil {
		return s.gvisorIdentityTest()
	}
	pin, err := execsandbox.RunscFor(runtime.GOOS + "-" + runtime.GOARCH)
	if err != nil {
		return "", err
	}
	path := execsandbox.RunscPath(pin)
	if err = s.gvisorVerified.Verify(path, pin); err != nil {
		return "", err
	}
	identity := s.gvisorVerified.VerifiedIdentity(path, pin)
	if identity == "" {
		return "", execsandbox.ErrRunsc
	}
	return identity, nil
}
func (s *Server) gvisorReady(ctx context.Context) error {
	if err := s.gvisorPrerequisites(ctx); err != nil {
		return err
	}

	identity, err := s.gvisorRuntimeIdentity()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil || identity != s.gvisorProbeIdentity {
		s.gvisorProbeIdentity = ""
		if err != nil {
			return err
		}
		for _, line := range s.report.Lines {
			if line.Verdict == "fail" {
				return fmt.Errorf("%w: %s %s", errGVisorProbe, line.Check, line.Detail)
			}
		}
		return errGVisorProbe
	}
	if identity == "" || !s.probed || !s.report.Ready {
		return errGVisorProbe
	}
	return nil
}

func (s *Server) proveGVisorProbeGone(ctx context.Context) error {
	if s.gvisorProbeNeverLoaded(ctx) {
		return nil
	}
	out, err := s.Systemctl(ctx, "show", "-p", runProofProperties, gvisorProbeUnit)
	if err != nil {
		return err
	}
	m := parseShow(out)
	for _, key := range []string{"LoadState", "ActiveState", "SubState", "MainPID", "ControlPID"} {
		if _, ok := m[key]; !ok {
			return errGVisorProbe
		}
	}
	if !runInactive(m) {
		return errGVisorProbe
	}
	want := "/" + parentSlices + "/" + gvisorProbeUnit
	if m["ControlGroup"] != "" && m["ControlGroup"] != want {
		return errGVisorProbe
	}
	return sandboxGroupEmpty(filepath.Join(s.CgroupRoot, want, "cgroup.events"))
}
func (s *Server) finishGVisorProbe(ctx context.Context) error {
	// A probe unit systemd has not loaded, with no cgroup and no drop-in,
	// is already stopped; only its files are left to remove.
	if !s.gvisorProbeNeverLoaded(ctx) {
		out, err := s.Systemctl(ctx, "show", "-p", runProofProperties, gvisorProbeUnit)
		if err != nil {
			return err
		}
		m := parseShow(out)
		if m["ActiveState"] != "inactive" || m["SubState"] != "dead" || !runInactive(m) {
			if _, err := s.Systemctl(ctx, "stop", gvisorProbeUnit); err != nil {
				return err
			}
		}
		if err := s.proveGVisorProbeGone(ctx); err != nil {
			return err
		}
	}

	if _, err := s.removeGenFiles(gvisorProbeUnit, gvisorRemoveBundle); err != nil {
		return err
	}
	return s.removeGVisorDropIn(ctx, gvisorProbeUnit)
}
func (s *Server) removeGVisorDropIn(ctx context.Context, unit string) error {
	if s.DropInDir == "" {
		return nil
	}

	removed, err := s.removeGenFiles(unit, gvisorRemoveDropIn)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if removed {
		s.gvisorRemovals++
	}
	through := s.gvisorRemovals
	owed := through > s.gvisorReloaded
	s.mu.Unlock()
	if !owed {
		return nil
	}
	if _, err = s.Systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	s.mu.Lock()
	if through > s.gvisorReloaded {
		s.gvisorReloaded = through
	}
	s.mu.Unlock()
	return nil
}

func (s *Server) runGVisorProbe(ctx context.Context) (report ProbeReport) {
	s.gvisorProbeMu.Lock()
	defer s.gvisorProbeMu.Unlock()
	var identity string
	// The diagnostic below reads only this attempt's journal, and only once
	// it has asked systemd to start the unit: the unit's journal tail holds
	// earlier attempts too, and replaying it at every failure (each update's
	// first probe on a gVisor box) re-logged old lines as if new.
	started := time.Now()
	attempted := false
	ops := s.gvisorProbeOperations()
	fail := func(check string, err error) ProbeReport {
		return ProbeReport{Lines: []VerdictLine{{Check: check, Verdict: "fail", Detail: err.Error()}}}
	}
	defer func() {
		// This attempt's own verdict, before the start-up mount lines are
		// prepended: the pre-start log line below names what failed here.
		own := report
		report = s.withStartLines(report)
		s.mu.Lock()
		if report.Ready {
			s.gvisorProbeIdentity = identity
		} else {
			s.gvisorProbeIdentity = ""
		}
		s.report, s.probed = report, true
		s.mu.Unlock()
		if !report.Ready && s.Run != nil && attempted {
			diag, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			out, err := s.Run(diag, "journalctl", "--no-pager", "--output=cat", "--lines=20", "--since=@"+strconv.FormatInt(started.Unix(), 10), "--unit="+gvisorProbeUnit)
			if len(out) > 4096 {
				out = out[len(out)-4096:]
			}
			s.logf("instance-control: gvisor probe: %s (%v)", strings.TrimSpace(out), err)
		} else if !report.Ready {
			for _, line := range own.Lines {
				if line.Verdict == "fail" {
					s.logf("instance-control: gvisor probe: not started: %s %s", line.Check, line.Detail)
					break
				}
			}
		}
	}()
	if _, err := s.unitFamily(s.effectiveSandbox(), roleProbe, nil); err != nil {
		return fail("exec-sandbox", err)
	}
	if err := s.gvisorPrerequisites(ctx); err != nil {
		return fail("exec-sandbox", err)
	}

	var err error
	identity, err = s.gvisorRuntimeIdentity()
	if err != nil {
		return fail("runsc", err)
	}
	// Never rewrite the reused probe ID before the previous unit is inactive and empty.
	if err = s.proveGVisorProbeGone(ctx); err != nil {
		return fail("probe-cleanup", err)
	}
	if err = s.finishGVisorProbe(ctx); err != nil {
		return fail("probe-cleanup", err)
	}
	nonce := make([]byte, 32)
	if _, err = rand.Read(nonce); err != nil {
		return fail("nonce", err)
	}
	s.gvisorProbeNonce = hex.EncodeToString(nonce)
	socket, abstract, fixture, err := ops.paths(s.gvisorProbeNonce)
	if err != nil {
		return fail("nonce", err)
	}
	if err = ops.prepareExe(); err != nil {
		return fail("probe-exe", err)
	}
	f, err := os.OpenFile(fixture, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fail("host-fixture", err)
	}
	if err = f.Close(); err != nil {
		s.removeGenFiles(gvisorProbeUnit, gvisorRemoveFixture)
		return fail("host-fixture", err)
	}
	defer s.removeGenFiles(gvisorProbeUnit, gvisorRemoveFixture)
	listener, err := net.Listen("unix", abstract)
	if err != nil {
		return fail("host-abstract", err)
	}
	defer listener.Close()
	if _, err = s.removeGenFiles(gvisorProbeUnit, gvisorRemoveOutput); err != nil {
		return fail("probe-output", err)
	}
	// The nonce makes the socket path new. Existing state is a refusal.
	if _, err = os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
		return fail("host-socket", errGVisorProbe)
	}
	if err = s.prepareGVisorUnit(ctx, ProbeDirName, roleProbe); err != nil {
		return fail("bundle", err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), DeadlineControl)
		defer cancel()
		if err := s.finishGVisorProbe(cleanup); err != nil {
			report = fail("probe-cleanup", err)
		} else {
			if err := instancefs.RemoveBeneath(filepath.Dir(socket), filepath.Base(socket)); err != nil && !errors.Is(err, os.ErrNotExist) {
				report = fail("probe-cleanup", err)
			}
		}
	}()
	if err = s.assertGVisorUnit(ctx, ProbeDirName, gvisorProbeUnit); err != nil {
		return fail("unit", err)
	}
	if err = ctx.Err(); err != nil {
		return fail("start", err)
	}
	attempted = true
	if _, err = s.Systemctl(ctx, "start", gvisorProbeUnit); err != nil {
		return fail("start", err)
	}
	proof, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	var conn net.Conn
	for {
		conn, err = (&net.Dialer{Timeout: 200 * time.Millisecond}).DialContext(proof, "unix", socket)
		if err == nil {
			break
		}
		select {
		case <-proof.Done():
			return fail("host-socket", proof.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
	defer conn.Close()
	deadline, _ := proof.Deadline()
	conn.SetDeadline(deadline)
	challenge := make([]byte, len(s.gvisorProbeNonce)+1)
	if _, err = io.ReadFull(conn, challenge); err != nil || string(challenge) != s.gvisorProbeNonce+"\n" {
		return fail("host-socket", errGVisorProbe)
	}
	if err = s.assertGVisorProbeProcesses(proof); err != nil {
		return fail("runtime-cgroup", err)
	}
	if err = s.gvisorProbeKernelLimits(); err != nil {
		return fail("limits", err)
	}
	if _, err = conn.Write(challenge); err != nil {
		return fail("host-socket", err)
	}
	conn.Close()
	for s.proveGVisorProbeGone(proof) != nil {
		select {
		case <-proof.Done():
			return fail("probe-stop", proof.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
	status, err := s.Systemctl(proof, "show", gvisorProbeUnit, "-p", "Result,ExecMainCode,ExecMainStatus")
	if err != nil {
		return fail("probe-exit", err)
	}
	if err = gvisorProbeExitShown(status); err != nil {
		return fail("probe-exit", err)
	}
	file, err := ops.openOutput(ops.output)
	if err != nil {
		return fail("probe-output", err)
	}
	raw, err := io.ReadAll(io.LimitReader(file, 65537))
	file.Close()
	if err != nil || len(raw) > 65536 {
		return fail("probe-output", errGVisorProbe)
	}
	if err = json.Unmarshal(raw, &report); err != nil {
		return fail("probe-output", err)
	}
	if err = validateGVisorProbeReport(report, s.gvisorProbeNonce); err != nil {
		return fail("probe-checks", err)
	}
	after, err := s.gvisorRuntimeIdentity()
	if err != nil || after != identity {
		return fail("runsc", execsandbox.ErrRunsc)
	}
	return report
}

func validateGVisorProbeReport(report ProbeReport, nonce string) error {
	if !report.Ready || report.Nonce != nonce {
		return errGVisorProbe
	}
	seen := map[string]bool{}
	for _, line := range report.Lines {
		if seen[line.Check] || line.Verdict != "ok" {
			return fmt.Errorf("%w: %s", errGVisorProbe, line.Check)
		}
		seen[line.Check] = true
	}
	for _, check := range []string{"uid", "gid", "guest-nonroot", "CapInh", "CapPrm", "CapBnd", "CapAmb", "CapEff", "NoNewPrivs", "uname", "proc-version", "io-uring", "loopback", "public-tcp", "host-abstract", "host-fixture", "host-socket", "openat2", "read-error"} {
		if !seen[check] {
			return fmt.Errorf("%w: missing %s", errGVisorProbe, check)
		}
	}
	return nil
}

func (s *Server) gvisorProbeKernelLimits() error {
	root := filepath.Join(s.CgroupRoot, parentSlices, gvisorProbeUnit)
	for key, want := range map[string]string{"memory.max": "301989888", "memory.high": strconv.FormatInt(execsandbox.KernelMemoryHigh(271790892), 10), "memory.swap.max": "301989888", "pids.max": "320", "cpu.weight": "50", "io.weight": "default 50", "cpu.max": "50000 100000"} {
		raw, err := os.ReadFile(filepath.Join(root, key))
		if err != nil || strings.TrimSpace(string(raw)) != want {
			return fmt.Errorf("%w: %s got %q want %q (read: %v)", errGVisorProbe, key, strings.TrimSpace(string(raw)), want, err)
		}
	}
	return nil
}

func gvisorProbeExitShown(out string) error {
	p := parseShow(out)
	if p["Result"] != "success" {
		return fmt.Errorf("%w: Result=%q ExecMainCode=%q ExecMainStatus=%q", errGVisorProbe, p["Result"], p["ExecMainCode"], p["ExecMainStatus"])
	}
	return nil
}

// Only package tests replace these host I/O operations and paths. Production
// always uses the fixed probe paths, checked output opener and real procfs.
type gvisorProbeOps struct {
	output, procRoot string
	paths            func(string) (string, string, string, error)
	prepareExe       func() error
	openOutput       func(string) (*os.File, error)
}

func (s *Server) gvisorProbeOperations() gvisorProbeOps {
	if s.gvisorProbeTestOps != nil {
		return *s.gvisorProbeTestOps
	}
	return gvisorProbeOps{output: gvisorProbeOutput, procRoot: "/proc", paths: GVisorProbePaths,
		prepareExe: func() error { return ensureExe(s.ExeRoot, ProbeDirName, SystemBinary, ProbeDirName) },
		openOutput: execsandbox.OpenRootFile}
}
