//go:build linux && rootrunner

package host

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/controlsock"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/groupadmission"
	"github.com/carlosframework/platform/internal/hairpin"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"golang.org/x/sys/unix"
)

func TestHairpinKernelAgentTenantSidecar(t *testing.T) { hairpinKernelWitness(t, false) }

func TestGroupHairpinMaintenanceRestart(t *testing.T) { hairpinKernelWitness(t, true) }

// This witness permits IMDSv2 reads and traffic only to its own fixture. The
// public-shaped EIPs have blackhole fallback routes, so closed-state probes
// cannot leave the runner. It refuses an existing deployment, and fails rather
// than skips when root, systemd, nft or cgroup v2 is missing. The agent process
// uses production edge, admission and authenticated root operations; lifecycle
// completion and the app backend are local fixtures, with no ASG/S3/SSM calls.
func hairpinKernelWitness(t *testing.T, maintenance bool) {
	egressRootPrereqs(t)
	for _, tool := range []string{"nft", "ip", "ss", "systemctl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatal(err)
		}
	}
	uid, gid := generationRunnerRegistryUser(t)
	for _, path := range []string{"/etc/carlos", "/run/carlos", controlsock.Dir, hairpin.RuntimeDir} {
		if err := os.Mkdir(path, 0755); err != nil {
			t.Fatalf("fixture must not exist: %s: %v", path, err)
		}
		t.Cleanup(func() { os.RemoveAll(path) })
	}
	if err := os.Chmod(hairpin.RuntimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown("/run/carlos", uid, gid); err != nil {
		t.Fatal(err)
	}
	scratch, err := os.MkdirTemp("/var/lib", "carlos-hairpin-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(scratch) })
	if err := os.Chmod(scratch, 0755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	payload := filepath.Join(scratch, "witness")
	image, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(payload, image, 0755); err != nil {
		t.Fatal(err)
	}
	config := hairpinRunnerSnapshot(t)
	for _, ip := range config.PublicIPs {
		if out := hairpinCmd(t, "ip", "route", "show", "exact", ip+"/32"); strings.TrimSpace(out) != "" {
			t.Fatal("pre-existing EIP route", out)
		}
		hairpinCmd(t, "ip", "route", "add", "blackhole", ip+"/32")
		t.Cleanup(func() { exec.Command("ip", "route", "del", "blackhole", ip+"/32").Run() })
	}
	if _, err := net.InterfaceByName(hairpin.Interface); err == nil {
		t.Fatal("hairpin interface already exists")
	}
	t.Cleanup(func() { exec.Command("ip", "link", "del", hairpin.Interface).Run() })
	for _, table := range []string{hairpin.Table, "carlos_group_imds"} {
		if exec.Command("nft", "list", "table", "inet", table).Run() == nil {
			t.Fatal("table exists", table)
		}
		t.Cleanup(func() { exec.Command("nft", "delete", "table", "inet", table).Run() })
	}
	for _, setting := range []struct{ name, value string }{{"arp_ignore", "1"}, {"arp_announce", "2"}} {
		path := "/proc/sys/net/ipv4/conf/all/" + setting.name
		old, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.WriteFile(path, old, 0644) })
		if err = os.WriteFile(path, []byte(setting.value), 0644); err != nil {
			t.Fatal(err)
		}
	}
	imds := fmt.Sprintf(`table inet carlos_group_imds {
 chain output { type filter hook output priority -310; policy accept;
  meta skuid != { 0, %d } ip daddr 169.254.169.254 reject
  meta skuid != { 0, %d } ip6 daddr fd00:ec2::254 reject
 }
 chain forward { type filter hook forward priority -310; policy accept;
  ip daddr 169.254.169.254 reject
  ip6 daddr fd00:ec2::254 reject
 }
}
`, uid, uid)
	hairpinNFT(t, imds)
	imdsBefore := hairpinCmd(t, "nft", "-s", "list", "table", "inet", "carlos_group_imds")
	parent := instancectl.InstancesSlice
	for _, root := range []string{"/run/systemd/system.control", "/etc/systemd/system.control"} {
		if _, err := os.Lstat(filepath.Join(root, parent+".d")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("slice already has set-property drop-ins", parent, root, err)
		}
	}
	for _, root := range []string{"/run/systemd/system", "/etc/systemd/system", "/usr/lib/systemd/system", "/lib/systemd/system"} {
		for _, name := range []string{parent, parent + ".d"} {
			if _, err := os.Lstat(filepath.Join(root, name)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("slice already has unit configuration", name, root, err)
			}
		}
	}
	if allow := egressShow(t, parent, "IPAddressAllow"); allow != "" {
		t.Fatal("slice already carries an allow", parent, allow)
	}
	hairpinRunnerUnit(t, parent, "[Unit]\nDescription=Hairpin fixture slice\n[Slice]\n")
	hairpinCmd(t, "systemctl", "start", parent)
	// Parent set-property drop-ins belong to this fixture too.
	t.Cleanup(func() {
		for _, root := range []string{"/run/systemd/system.control", "/etc/systemd/system.control"} {
			os.RemoveAll(filepath.Join(root, parent+".d"))
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	if err := instancectl.InstallDormantGroupHairpin(ctx); err != nil {
		t.Fatal("dormant install", err)
	}
	hairpinAssertEmpty(t)
	// Give the IPv6 metadata negative probe a real route and source. A missing
	// IPv6 route must not be mistaken for enforcement of the sandbox policy.
	if strings.TrimSpace(hairpinCmd(t, "ip", "-6", "route", "show", "exact", "fd00:ec2::254/128")) == "" {
		const v6 = "carlos-hp-v6"
		if _, err := net.InterfaceByName(v6); err == nil {
			t.Fatal("IPv6 fixture interface exists")
		}
		hairpinCmd(t, "ip", "link", "add", v6, "type", "dummy")
		t.Cleanup(func() { exec.Command("ip", "link", "del", v6).Run() })
		hairpinCmd(t, "ip", "link", "set", v6, "up")
		hairpinCmd(t, "ip", "-6", "addr", "add", "fd42:ca:5::1/128", "dev", v6, "nodad")
		hairpinCmd(t, "ip", "-6", "route", "add", "fd00:ec2::254/128", "dev", v6, "src", "fd42:ca:5::1")
	}
	controlUnit := hairpinControlUnit(t, payload, "TestHairpinControlPayload")
	hairpinRunnerUnit(t, "carlos-instance-control.service", controlUnit)
	hairpinCmd(t, "systemctl", "start", "carlos-instance-control.service")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(controlsock.Path); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("control service not ready", egressJournal("carlos-instance-control.service"))
		}
		time.Sleep(50 * time.Millisecond)
	}
	// An app backend observes what the real edge derived, including through an
	// upgrade. It never trusts the caller's forwarding headers.
	backend, err := net.Listen("unix", "/run/carlos/hairpin-app.sock")
	if err != nil {
		t.Fatal(err)
	}
	os.Chown("/run/carlos/hairpin-app.sock", uid, gid)
	os.Chmod("/run/carlos/hairpin-app.sock", 0600)
	app := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			conn, rw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nX-Observed-Client: %s\r\n\r\n", r.Header.Get("X-Forwarded-For"))
			rw.Flush()
			io.Copy(conn, rw)
			return
		}
		body, _ := io.ReadAll(r.Body)
		json.NewEncoder(w).Encode(map[string]string{"client": r.Header.Get("X-Forwarded-For"), "method": r.Method, "body": string(body), "host": r.Host})
	})}
	go app.Serve(backend)
	t.Cleanup(func() { app.Close(); backend.Close() })
	cert, key := hairpinRunnerCertificate(t)
	for name, body := range map[string][]byte{"cert.pem": cert, "key.pem": key} {
		if err = os.WriteFile(filepath.Join(scratch, name), body, 0644); err != nil {
			t.Fatal(err)
		}
	}
	// Start the actual service identity used by the root authenticator. The
	// fixture replaces cloud startup with ready facts, retaining Close/tick and
	// ordinary listener handling. No unprivileged caller gets an auth seam.
	baseUnit, err := unitsFS.ReadFile("units/carlos-edge.service")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(string(baseUnit), "\n") {
		if strings.HasPrefix(line, "Requires=") || strings.HasPrefix(line, "After=") || strings.HasPrefix(line, "Wants=") || strings.HasPrefix(line, "EnvironmentFile=") {
			continue
		}
		if strings.HasPrefix(line, "ExecStart=") {
			line = "ExecStart=" + payload + " -test.run=^TestHairpinAgentPayload$ -test.v -test.timeout=4m"
		}
		if line == "Restart=always" {
			line = "Restart=no"
		}
		if strings.HasPrefix(line, "ReadWritePaths=") {
			line = "ReadWritePaths=/run/carlos"
		}
		lines = append(lines, line)
	}
	// Keep the actual service's hardening. Only deployment dependencies and
	// cloud setup are fixture replacements. The group networking family and
	// reset hooks are exactly those installed by the group boot template.
	unit := strings.Join(lines, "\n") + "\n[Service]\nEnvironment=HAIRPIN_FIXTURE=" + scratch + "\nRestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK\nExecStartPre=+/usr/bin/systemctl start carlos-hairpin-reset.service\nExecStop=+/usr/bin/systemctl start carlos-hairpin-reset.service\nExecStopPost=+/usr/bin/systemctl start carlos-hairpin-reset.service\n"
	hairpinRunnerUnit(t, "carlos-hairpin-reset.service", "[Service]\nType=oneshot\nExecStart="+payload+" instance-control --group-hairpin-reset\nTimeoutStartSec=70\n")
	hairpinRunnerUnit(t, agentUnit, unit)
	hairpinCmd(t, "systemctl", "start", agentUnit)
	control := hairpinAgentClient()
	t.Cleanup(control.CloseIdleConnections)
	hairpinAgentWait(t, control)
	if maintenance {
		hairpinMaintenanceRestart(t, control, scratch)
		return
	}
	pid, err := strconv.Atoi(egressShow(t, agentUnit, "MainPID"))
	if err != nil {
		t.Fatal(err)
	}
	identity, err := hairpin.Identity(pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := instancectl.NewClient(controlsock.Path).GroupHairpin(ctx, true, identity); err == nil {
		t.Fatal("root caller impersonated the current agent")
	}
	hairpinAssertEmpty(t)
	// Maintenance can close a booting process before its first enable. Its
	// delayed successful lifecycle callback must not reopen local ingress.
	if err := instancectl.ClearGroupHairpin(ctx); err != nil {
		t.Fatal(err)
	}
	hairpinAgentCall(t, control, "/admit-refused")
	hairpinAssertEmpty(t)
	hairpinCmd(t, "systemctl", "stop", agentUnit)
	if err := instancectl.ClearGroupHairpin(ctx); err != nil {
		t.Fatal(err)
	}
	hairpinCmd(t, "systemctl", "start", agentUnit)
	hairpinAgentWait(t, control)
	witnessed := map[string]bool{}
	for cycle := 0; cycle < 2; cycle++ {
		hairpinAgentCall(t, control, "/admit")
		ports := hairpinListenerPorts(t)
		hairpinAgentCall(t, control, "/check?ports="+strings.Join(ports, ","))
		witnessed["agent"] = true
		hairpinCallerChecks(t, *config, ports, false)
		witnessed["root"] = true
		for _, caller := range []string{"tenant", "sidecar", "rootfs"} {
			template := "carlos-instance@.service"
			if caller == "sidecar" {
				template = "carlos-instance-sidecar@.service"
			}
			if caller == "rootfs" {
				template = "carlos-instance-rootfs@.service"
			}
			name := fmt.Sprintf("carlos-hairpin-%s-%d.service", caller, cycle)
			body := "[Service]\nType=oneshot\nDynamicUser=yes\nNoNewPrivileges=yes\nCapabilityBoundingSet=\nRestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX\nSlice=" + parent + "\nIPAddressDeny=" + egressUnitDeny(t, template) + "\nEnvironment=HAIRPIN_CALLER=" + caller + "\nEnvironment=HAIRPIN_PUBLIC=" + config.PublicIPv4 + "\nEnvironment=HAIRPIN_PRIMARY=" + config.PrimaryIPv4 + "\nEnvironment=HAIRPIN_PORTS=" + strings.Join(ports, ",") + "\nExecStart=" + payload + " -test.run=^TestHairpinCallerPayload$ -test.v -test.timeout=45s\n"
			if caller == "rootfs" {
				root := filepath.Join(scratch, fmt.Sprintf("rootfs-%d", cycle))
				if err = os.Mkdir(root, 0755); err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(filepath.Join(root, "witness"), image, 0755); err != nil {
					t.Fatal(err)
				}
				body = strings.Replace(body, "ExecStart="+payload, "RootDirectory="+root+"\nExecStart=/witness", 1)
			}
			hairpinRunnerUnit(t, name, body)
			hairpinCmd(t, "systemctl", "start", name)
			witnessed[caller] = true
			if egressShow(t, name, "ExecMainStatus") != "0" {
				t.Fatalf("%s failed\n%s", caller, egressJournal(name))
			}
		}
		deniedUnit := fmt.Sprintf("carlos-hairpin-denied-%d.service", cycle)
		deniedBody := "[Service]\nType=oneshot\nDynamicUser=yes\nCapabilityBoundingSet=\nSlice=" + parent + "\nIPAddressDeny=8.8.8.8/32 9.9.9.9/32\nEnvironment=HAIRPIN_DENIED=1\nExecStart=" + payload + " -test.run=^TestHairpinCallerPayload$ -test.v -test.timeout=10s\n"
		hairpinRunnerUnit(t, deniedUnit, deniedBody)
		hairpinCmd(t, "systemctl", "start", deniedUnit)
		hairpinExternalAndARP(t, payload, *config)
		// Neither the nft transaction nor closure may disturb metadata protection.
		if got := hairpinCmd(t, "nft", "-s", "list", "table", "inet", "carlos_group_imds"); got != imdsBefore {
			t.Fatal("IMDS table changed")
		}
		hairpinAgentCall(t, control, "/close")
		hairpinAssertEmpty(t)
		deny := egressShow(t, parent, "IPAddressDeny")
		for _, ip := range config.PublicIPs {
			if strings.Contains(deny, ip) {
				t.Fatal("closed EIP incorrectly remains local in #367", deny)
			}
		}
		hairpinAgentCall(t, control, "/admit-refused")
		if cycle == 0 {
			hairpinCmd(t, "systemctl", "stop", agentUnit)
			if err := instancectl.ClearGroupHairpin(ctx); err != nil {
				t.Fatal(err)
			}
			hairpinCmd(t, "systemctl", "start", agentUnit)
			hairpinAgentWait(t, control)
		}
	}
	for _, caller := range []string{"root", "agent", "tenant", "sidecar", "rootfs"} {
		if !witnessed[caller] {
			t.Fatal("missing caller witness", caller)
		}
	}
	// Fail after the kernel has made both EIPs local. The production operation
	// must remove them, restore plain #367 denial, and retain the IMDS table.
	hairpinRunnerUnit(t, "carlos-hairpin-rollback.service", hairpinControlUnit(t, payload, "TestHairpinRollbackPayload")+"\n[Service]\nType=oneshot\n")
	hairpinCmd(t, "systemctl", "start", "carlos-hairpin-rollback.service")
	hairpinAssertEmpty(t)
	if got := hairpinCmd(t, "nft", "-s", "list", "table", "inet", "carlos_group_imds"); got != imdsBefore {
		t.Fatal("rollback touched IMDS table")
	}
	// Reboot binding: stale snapshots refuse even when the signed identity and
	// group marker still match this instance. No actual reboot is claimed here.
	raw, err := os.ReadFile(hairpin.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	changed := *config
	changed.BootID = "00000000-0000-0000-0000-000000000000"
	hairpinWriteJSON(t, hairpin.ConfigPath, changed)
	if _, err := hairpin.Load(); err == nil {
		t.Fatal("stale boot snapshot accepted")
	}
	if err = os.WriteFile(hairpin.ConfigPath, raw, 0644); err != nil {
		t.Fatal(err)
	}
	t.Log("PASS: agent, root, tenant, sidecar and rootfs; both EIPs; HTTP/TLS/POST/upgrade; actual listeners fenced; metadata/private/UDP denied for sandbox callers; closure and replacement")
}

func hairpinMaintenanceRestart(t *testing.T, control *http.Client, scratch string) {
	t.Helper()
	if err := os.Mkdir(groupMaintenanceDir, 0700); err != nil {
		t.Fatal("fixture maintenance directory must not exist", err)
	}
	t.Cleanup(func() { os.RemoveAll(groupMaintenanceDir) })
	artifact := []byte("maintenance fixture artifact")
	if err := os.WriteFile(systemBinaryPath(scratch), artifact, 0755); err != nil {
		t.Fatal(err)
	}
	a := &systemApplier{etcDir: "/etc", optDir: scratch, ops: productionSysOps()}
	c, err := a.maintenanceConfig()
	if err != nil || c == nil {
		t.Fatal("real maintenance marker", err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(artifact))
	p := groupMaintenancePermit{V: 1, Account: c.Account, Region: c.AWSRegion, Group: c.Group, Instance: c.InstanceID, BootID: c.BootID, ConfigDigest: c.ConfigDigest, Transaction: "hairpin-restart", Phase: "mutation", Action: "apply", OldSHA256: digest, NewSHA256: digest, Expires: time.Now().Add(time.Hour).Unix(), AllowRollback: true}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(groupMaintenanceDir, "permit.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	identity := func() hairpin.Process {
		t.Helper()
		p, err := hairpin.MainProcess(t.Context())
		if err != nil || p.PID == 0 {
			t.Fatal("agent MainPID", p, err)
		}
		return p
	}
	assertState := func(p hairpin.Process, active bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		l, err := hairpin.Acquire(ctx)
		if err != nil || l == nil {
			t.Fatal("state readback", err)
		}
		defer l.Close()
		if l.State.Process != p || l.State.Active != active || l.State.Closed == active {
			t.Fatalf("state=%+v want process=%+v active=%v closed=%v", l.State, p, active, !active)
		}
		if err := l.CheckAddresses(ctx, active); err != nil {
			t.Fatal("EIP readback", err)
		}
	}
	refused := func(p hairpin.Process, status int, code string) {
		t.Helper()
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := control.Get("http://fixture/hairpin-enable?process=" + url.QueryEscape(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status || strings.TrimSpace(string(body)) != code {
			t.Fatalf("enable refusal: status=%d body=%s err=%v; want %d %s", resp.StatusCode, body, err, status, code)
		}
	}

	p1 := identity()
	arpPath := "/proc/sys/net/ipv4/conf/all/arp_ignore"
	if err := os.WriteFile(arpPath, []byte("0"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.WriteFile(arpPath, []byte("1"), 0644) })
	refused(p1, http.StatusServiceUnavailable, "group_hairpin_unavailable")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	l, err := hairpin.Acquire(ctx)
	if err != nil || l == nil {
		t.Fatal("failed enable state", err)
	}
	failedState := l.State
	addressErr := l.CheckAddresses(ctx, false)
	l.Close()
	if failedState != (hairpin.State{Process: p1}) || addressErr != nil {
		t.Fatal("failed enable did not roll back to retryable state", failedState, addressErr)
	}
	if err := os.WriteFile(arpPath, []byte("1"), 0644); err != nil {
		t.Fatal(err)
	}
	refused(p1, http.StatusOK, "")
	assertState(p1, true)
	hairpinAgentCall(t, control, "/admit")
	assertState(p1, true)
	if err := a.requireGroupMaintenance("apply"); err != nil {
		t.Fatal("first consumption", err)
	}
	assertState(p1, false)
	if err := a.restartEdge(); err != nil {
		t.Fatal("guarded restart", err)
	}
	hairpinAgentWait(t, control)
	p2 := identity()
	if p2 == p1 {
		t.Fatal("restart did not replace agent", p1)
	}
	// restartRelay, activationGuard and arm all use this exact guard call.
	for range 3 {
		if err := a.requireGroupMaintenance("apply", "rollback"); err != nil {
			t.Fatal("successor guard", err)
		}
	}
	hairpinAgentCall(t, control, "/admit")
	assertState(p2, true)
	refused(p1, http.StatusForbidden, "group_hairpin_peer")
	assertState(p2, true)

	// A failed forward gate consumes rollback before stopping P2. This first
	// consumption must still close P2, including its future enable requests.
	if err := a.requireGroupMaintenance("rollback"); err != nil {
		t.Fatal("first rollback consumption", err)
	}
	assertState(p2, false)
	refused(p2, http.StatusConflict, "group_hairpin_closed")
	for deadline := time.Now().Add(5 * time.Second); ; {
		journal := egressJournal("carlos-instance-control.service")
		if strings.Contains(journal, fmt.Sprintf("step=closed code=group_hairpin_closed status=409: pid=%d:", p2.PID)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("closed refusal did not log the process", journal)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := a.restartEdge(); err != nil {
		t.Fatal("rollback restart", err)
	}
	hairpinAgentWait(t, control)
	p3 := identity()
	if p3 == p2 || p3 == p1 {
		t.Fatal("rollback did not replace agent", p3)
	}
	for range 3 {
		if err := a.requireGroupMaintenance("apply", "rollback"); err != nil {
			t.Fatal("rollback successor guard", err)
		}
	}
	hairpinAgentCall(t, control, "/admit")
	assertState(p3, true)
	t.Logf("guarded apply and rollback admitted successors: P1=%+v P2=%+v P3=%+v", p1, p2, p3)
}

func hairpinCmd(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 70*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return string(out)
}
func hairpinNFT(t *testing.T, body string) {
	t.Helper()
	cmd := exec.Command("nft", "-f", "-")
	cmd.Stdin = strings.NewReader(body)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("nft: %v %s", err, out)
	}
}
func hairpinWriteJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0644); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
}
func hairpinAssertEmpty(t *testing.T) {
	t.Helper()
	out := hairpinCmd(t, "ip", "-j", "-4", "addr", "show", "dev", hairpin.Interface)
	var rows []struct {
		Addrs []any `json:"addr_info"`
	}
	if strings.TrimSpace(out) != "[]" && (json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 1 || len(rows[0].Addrs) != 0) {
		t.Fatal("hairpin still assigned", out)
	}
	routes := hairpinCmd(t, "ip", "-j", "-4", "route", "show", "table", "local", "dev", hairpin.Interface)
	var localRoutes []any
	if json.Unmarshal([]byte(routes), &localRoutes) != nil || len(localRoutes) != 0 {
		t.Fatal("local EIP route survived removal", routes)
	}
}
func hairpinRunnerUnit(t *testing.T, name, body string) {
	t.Helper()
	path := filepath.Join("/run/systemd/system", name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(body)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		exec.Command("systemctl", "stop", name).Run()
		os.Remove(path)
		exec.Command("systemctl", "daemon-reload").Run()
		exec.Command("systemctl", "reset-failed", name).Run()
	})
	hairpinCmd(t, "systemctl", "daemon-reload")
}

func hairpinRunnerSnapshot(t *testing.T) *hairpin.Config {
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}}
	record, err := readIdentityRecord(client, imdsBase, "fixture", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(record.IdentityDocument)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Account string `json:"accountId"`
		Region  string `json:"region"`
		IID     string `json:"instanceId"`
		Private string `json:"privateIp"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		t.Fatal("identity document")
	}
	record.Box = groupReferenceOf(doc.Account, doc.IID)
	addresses, ok := (imdsAddresses{token: func() string { return imdsToken(client) }, leaf: func(token, path string) (string, int) { return imdsLeaf(client, token, path) }}).BoxAddresses()
	if !ok || addresses.Private != doc.Private {
		t.Fatal("metadata address fixture unavailable")
	}
	placement := "ie"
	marker := hostenv.GroupConfig{V: 1, Account: doc.Account, AWSRegion: doc.Region, DeploymentAWSRegion: doc.Region, Region: "ie", Deployment: "dev", Bucket: "fixture-deploy", DataBucket: "fixture-data", Group: "fixture-group", Hook: "carlos-initial-launch", Placement: &placement, Pools: []string{"hapair"}, KnownReaders: []string{}, Release: "v1.2.3", Floor: "absent-expected", InstanceID: doc.IID, BootID: readBootID(bootIDPath), Deadline: time.Now().Add(time.Hour).Unix(), QueueURL: "https://sqs." + doc.Region + ".amazonaws.com/" + doc.Account + "/fixture"}
	marker.ConfigDigest = marker.Digest()
	hairpinWriteJSON(t, hostenv.GroupConfigPath, marker)
	hairpinWriteJSON(t, groupIdentityPath, record)
	if err := hairpin.VerifyIdentity(); err != nil {
		t.Fatal(err)
	}
	config := &hairpin.Config{V: 1, Region: "ie", PublicIPs: []string{"8.8.8.8", "9.9.9.9"}, PublicIPv4: addresses.Public, PrimaryIPv4: addresses.Private, PrivateCIDR: addresses.PrivateCIDR, BootID: marker.BootID, Account: doc.Account, InstanceID: doc.IID}
	if err := config.Validate(); err != nil {
		t.Fatal("runner requires a public IPv4 from protected IMDS", err)
	}
	hairpinWriteJSON(t, hairpin.ConfigPath, config)
	if _, err := hairpin.Load(); err != nil {
		t.Fatal(err)
	}
	return config
}

func hairpinRunnerCertificate(t *testing.T) ([]byte, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "hairpin.test"}, DNSNames: []string{"hairpin.test"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
}

func hairpinListenerPorts(t *testing.T) []string {
	t.Helper()
	seen := map[string]bool{"3333": true}
	for _, mode := range []string{"-lnt", "-lnu"} {
		for _, line := range strings.Split(hairpinCmd(t, "ss", "-H", mode), "\n") {
			f := strings.Fields(line)
			if len(f) < 4 {
				continue
			}
			_, port, err := net.SplitHostPort(f[3])
			if err != nil {
				t.Fatal("listener parse", line)
			}
			if port != "80" && port != "443" && port != "*" {
				seen[port] = true
			}
		}
	}
	ports := make([]string, 0, len(seen))
	for port := range seen {
		ports = append(ports, port)
	}
	slices.Sort(ports)
	t.Logf("actual non-public listener ports: %v", ports)
	return ports
}

func hairpinAgentClient() *http.Client {
	return &http.Client{Timeout: 70 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", "/run/carlos/hairpin-agent.sock")
	}}}
}
func hairpinAgentWait(t *testing.T, c *http.Client) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := c.Get("http://fixture/ping")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("agent not ready", egressJournal(agentUnit))
}
func hairpinAgentCall(t *testing.T, c *http.Client, path string) {
	t.Helper()
	resp, err := c.Get("http://fixture" + path)
	if err != nil {
		t.Fatal(err, egressJournal(agentUnit))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("agent %s: %d %s\n%s\n%s", path, resp.StatusCode, body, egressJournal(agentUnit), egressJournal("carlos-instance-control.service"))
	}
}

func TestHairpinAgentPayload(t *testing.T) {
	scratch := os.Getenv("HAIRPIN_FIXTURE")
	if scratch == "" {
		t.Fatal("fixture-only payload")
	}
	config, err := hairpin.Load()
	if err != nil || config == nil {
		t.Fatal(err)
	}
	reg, err := registry.Open("/run/carlos/hairpin-registry.db")
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err = reg.Upsert(registry.Route{Host: "hairpin.test", Kind: "service", Socket: "/run/carlos/hairpin-app.sock", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	admission := readyGroupAdmission(t)
	admission.observe(groupadmission.Facts{TerminationStarted: true})
	if err = configureGroupHairpin(admission); err != nil {
		t.Fatal(err)
	}
	wireAgentAdmission(admission, nil, nil, nil)(e)
	for _, port := range []string{"80", "443"} {
		ln, err := net.Listen("tcp", ":"+port)
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: e, ReadHeaderTimeout: 3 * time.Second}
		ln, err = edge.ConfigureGroupHairpin(srv, ln)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { srv.Close(); ln.Close() })
		go func() {
			if port == "443" {
				srv.ServeTLS(ln, filepath.Join(scratch, "cert.pem"), filepath.Join(scratch, "key.pem"))
			} else {
				srv.Serve(ln)
			}
		}()
	}
	// A real agent-internal listener: the fence must hide it even from root and
	// the agent when they address an ingress EIP.
	internal, err := net.Listen("tcp", ":3333")
	if err != nil {
		t.Fatal(err)
	}
	defer internal.Close()
	go func() {
		for {
			c, err := internal.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	os.Remove("/run/carlos/hairpin-agent.sock")
	ln, err := net.Listen("unix", "/run/carlos/hairpin-agent.sock")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ping":
		case "/hairpin-enable":
			var p hairpin.Process
			if err := json.Unmarshal([]byte(r.URL.Query().Get("process")), &p); err != nil {
				http.Error(w, "invalid fixture identity", 400)
				return
			}
			err := instancectl.NewClient(controlsock.Path).GroupHairpin(r.Context(), true, p)
			if err != nil {
				var failure *instancectl.GroupHairpinError
				if errors.As(err, &failure) {
					if failure.Code == "group_hairpin_closed" && !errors.Is(err, instancectl.ErrGroupHairpinClosed) {
						http.Error(w, "closed sentinel missing", 500)
						return
					}
					http.Error(w, failure.Code, failure.StatusCode)
				} else {
					http.Error(w, err.Error(), 500)
				}
				return
			}
		case "/admit":
			admission.tick(context.Background())
			if !admission.startAllowed() {
				http.Error(w, "not admitted", 503)
				return
			}
		case "/close":
			admission.Close()
		case "/admit-refused":
			admission.tick(context.Background())
			if admission.startAllowed() {
				http.Error(w, "reopened", 500)
				return
			}
		case "/check":
			hairpinCallerChecks(t, *config, strings.Split(r.URL.Query().Get("ports"), ","), false)
		default:
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(200)
	})
	if err = http.Serve(ln, h); err != nil {
		t.Fatal(err)
	}
}

func TestHairpinCallerPayload(t *testing.T) {
	if os.Getenv("HAIRPIN_DENIED") == "1" {
		for _, ip := range []string{"8.8.8.8", "9.9.9.9"} {
			for _, port := range []string{"80", "443"} {
				conn, err := net.DialTimeout("tcp", net.JoinHostPort(ip, port), time.Second)
				if err == nil {
					conn.Close()
					t.Fatal("explicit EIP egress deny was bypassed", ip, port)
				}
			}
		}
		return
	}

	if os.Getenv("HAIRPIN_CALLER") == "" {
		t.Fatal("fixture-only payload")
	}
	if os.Getenv("HAIRPIN_CALLER") == "rootfs" {
		if _, err := os.Stat("/witness"); err != nil {
			t.Fatal("rootfs namespace was omitted", err)
		}
		if _, err := os.Stat(hairpin.ConfigPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("rootfs can see the host snapshot", err)
		}
	}
	c := hairpin.Config{PublicIPs: []string{"8.8.8.8", "9.9.9.9"}, PublicIPv4: os.Getenv("HAIRPIN_PUBLIC"), PrimaryIPv4: os.Getenv("HAIRPIN_PRIMARY")}
	hairpinCallerChecks(t, c, strings.Split(os.Getenv("HAIRPIN_PORTS"), ","), true)
}

func hairpinCallerChecks(t *testing.T, c hairpin.Config, ports []string, sandbox bool) {
	t.Helper()
	for _, ip := range c.PublicIPs {
		for _, port := range []string{"80", "443"} {
			scheme := "http"
			if port == "443" {
				scheme = "https"
			}
			tr := &http.Transport{Proxy: nil, DisableKeepAlives: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true, ServerName: "hairpin.test"}} // fixture-only self-signed cert
			client := &http.Client{Transport: tr, Timeout: 3 * time.Second}
			for _, method := range []string{"GET", "POST"} {
				req, _ := http.NewRequest(method, scheme+"://"+net.JoinHostPort(ip, port)+"/body", strings.NewReader("payload"))
				req.Host = "hairpin.test"
				req.Header.Set("X-Forwarded-For", "127.0.0.1")
				req.Header.Set("Forwarded", "for=127.0.0.1")
				req.Header.Set("X-Real-IP", "127.0.0.1")
				req.Header.Set("X-Carlos-Hairpin", "1")
				resp, err := client.Do(req)
				if err != nil {
					t.Fatalf("%s %s: %v", method, req.URL, err)
				}
				var got map[string]string
				err = json.NewDecoder(resp.Body).Decode(&got)
				resp.Body.Close()
				if err != nil || resp.StatusCode != 200 || got["client"] != c.PublicIPv4 || got["method"] != method || got["body"] != "payload" || got["host"] != "hairpin.test" {
					t.Fatalf("derived identity/body: %d %#v %v", resp.StatusCode, got, err)
				}
			}
			tr.CloseIdleConnections()
			conn, err := net.DialTimeout("tcp", net.JoinHostPort(ip, port), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if port == "443" {
				conn = tls.Client(conn, &tls.Config{InsecureSkipVerify: true, ServerName: "hairpin.test"})
			}
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			fmt.Fprint(conn, "GET /ws HTTP/1.1\r\nHost: hairpin.test\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nX-Forwarded-For: 127.0.0.1\r\n\r\n")
			reader := bufio.NewReader(conn)
			resp, err := http.ReadResponse(reader, &http.Request{Method: "GET"})
			if err != nil || resp.StatusCode != 101 || resp.Header.Get("X-Observed-Client") != c.PublicIPv4 {
				conn.Close()
				t.Fatalf("upgrade: %v %#v", err, resp)
			}
			// An opaque frame must cross the upgraded stream unchanged.
			frame := []byte{0x81, 0x82, 1, 2, 3, 4, 'o' ^ 1, 'k' ^ 2}
			if _, err = conn.Write(frame); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, len(frame))
			if _, err = io.ReadFull(reader, got); err != nil || !bytes.Equal(got, frame) {
				t.Fatal("upgrade payload", got, err)
			}
			conn.Close()
		}
		for _, port := range ports {
			conn, err := net.DialTimeout("tcp", net.JoinHostPort(ip, port), 200*time.Millisecond)
			if err == nil {
				conn.Close()
				t.Fatalf("local listener exposed at %s:%s", ip, port)
			}
		}
		for _, port := range append(append([]string{}, ports...), "80", "443") {
			udp, err := net.Dial("udp4", net.JoinHostPort(ip, port))
			if err != nil {
				t.Fatal(err)
			}
			_, err = udp.Write([]byte("probe"))
			udp.Close()
			if !errors.Is(err, unix.EPERM) {
				t.Fatalf("UDP probe at %s:%s: %v, want EPERM", ip, port, err)
			}
		}
		udp, err := net.Dial("udp4", net.JoinHostPort(ip, "9"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = udp.Write([]byte("probe"))
		udp.Close()
		if !errors.Is(err, unix.EPERM) {
			t.Fatalf("existing UDP denial probe: %v", err)
		}
	}
	if sandbox {
		// Root and the agent retain their existing metadata authority. The nested
		// units must still be denied private and both IMDS addresses.
		for _, addr := range []string{c.PrimaryIPv4, "10.0.0.1", "169.254.169.254", "fd00:ec2::254"} {
			conn, err := net.DialTimeout("tcp", net.JoinHostPort(addr, "80"), 300*time.Millisecond)
			if err == nil {
				conn.Close()
				t.Fatal("private/metadata reachable", addr)
			}
		}
		for _, addr := range []string{"169.254.169.254", "fd00:ec2::254"} {
			udp, err := net.Dial("udp", net.JoinHostPort(addr, "9"))
			if err != nil {
				t.Fatal("metadata route/source unavailable", addr, err)
			}
			_, err = udp.Write([]byte("probe"))
			udp.Close()
			if !errors.Is(err, unix.EPERM) {
				t.Fatalf("metadata policy %s: %v, want EPERM", addr, err)
			}
		}
	}
}

func hairpinExternalAndARP(t *testing.T, payload string, c hairpin.Config) {
	t.Helper()
	const ns = "carlos-hairpin-peer"
	const host = "chp-host"
	const peer = "chp-peer"
	if out := hairpinCmd(t, "ip", "netns", "list"); strings.Contains(out, ns) {
		t.Fatal("peer namespace exists")
	}
	hairpinCmd(t, "ip", "netns", "add", ns)
	defer exec.Command("ip", "netns", "del", ns).Run()
	hairpinCmd(t, "ip", "link", "add", host, "type", "veth", "peer", "name", peer)
	defer exec.Command("ip", "link", "del", host).Run()
	hairpinCmd(t, "ip", "link", "set", peer, "netns", ns)
	hairpinCmd(t, "ip", "addr", "add", "172.30.0.1/30", "dev", host)
	hairpinCmd(t, "ip", "link", "set", host, "up")
	hairpinCmd(t, "ip", "-n", ns, "addr", "add", "172.30.0.2/30", "dev", peer)
	hairpinCmd(t, "ip", "-n", ns, "link", "set", peer, "up")
	hairpinCmd(t, "ip", "-n", ns, "link", "set", "lo", "up")
	hairpinCmd(t, "ip", "-n", ns, "route", "add", "default", "via", "172.30.0.1")
	const external = "198.18.0.2"
	local, err := instancectl.LocalAddresses()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range local {
		if p.Contains(netip.MustParseAddr(external)) {
			t.Fatal("external peer is box-local", p)
		}
	}
	if out := hairpinCmd(t, "ip", "route", "show", "exact", external+"/32"); strings.TrimSpace(out) != "" {
		t.Fatal("external peer route exists", out)
	}
	hairpinCmd(t, "ip", "-n", ns, "addr", "add", external+"/32", "dev", "lo")
	hairpinCmd(t, "ip", "route", "add", external+"/32", "via", "172.30.0.2", "dev", host)
	defer exec.Command("ip", "route", "del", external+"/32").Run()

	cmd := exec.Command("ip", "netns", "exec", ns, payload, "-test.run=^TestHairpinExternalPayload$", "-test.v", "-test.timeout=15s")
	cmd.Env = append(os.Environ(), "HAIRPIN_EXTERNAL=1", "HAIRPIN_PRIMARY="+c.PrimaryIPv4)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("external/ARP: %v\n%s", err, out)
	} else {
		t.Log(string(out))
	}
}

func TestHairpinExternalPayload(t *testing.T) {
	if os.Getenv("HAIRPIN_EXTERNAL") != "1" {
		t.Fatal("fixture-only payload")
	}
	for _, ip := range []string{"8.8.8.8", "9.9.9.9"} {
		for _, port := range []string{"80", "443"} {
			dialer := net.Dialer{Timeout: time.Second, LocalAddr: &net.TCPAddr{IP: net.ParseIP("198.18.0.2")}}
			conn, err := dialer.Dial("tcp", net.JoinHostPort(ip, port))
			if err != nil {
				t.Fatalf("external peer did not reach %s:%s: %v", ip, port, err)
			}
			conn.SetReadDeadline(time.Now().Add(time.Second))
			var b [1]byte
			n, err := conn.Read(b[:])
			conn.Close()
			if n != 0 || !(errors.Is(err, io.EOF) || errors.Is(err, unix.ECONNRESET)) {
				t.Fatalf("EIP-local connection not closed at accept from non-local peer %s:%s: bytes=%d err=%v", ip, port, n, err)
			}

		}
		hairpinARPRefused(t, ip)
	}
	req, _ := http.NewRequest("GET", "http://"+net.JoinHostPort(os.Getenv("HAIRPIN_PRIMARY"), "80")+"/", nil)
	req.Host = "hairpin.test"
	req.Header.Set("X-Carlos-Hairpin", "1")
	req.Header.Set("X-Forwarded-For", "127.0.0.1")
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got map[string]string
	if json.NewDecoder(resp.Body).Decode(&got) != nil || got["client"] != "172.30.0.2" {
		t.Fatal("ordinary ingress identity changed", got)
	}
}
func hairpinARPRefused(t *testing.T, target string) {
	t.Helper()
	iface, err := net.InterfaceByName("chp-peer")
	if err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_RAW|unix.SOCK_CLOEXEC, int((unix.ETH_P_ARP>>8)|((unix.ETH_P_ARP&0xff)<<8)))
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if err = unix.Bind(fd, &unix.SockaddrLinklayer{Ifindex: iface.Index, Protocol: uint16((unix.ETH_P_ARP >> 8) | ((unix.ETH_P_ARP & 0xff) << 8))}); err != nil {
		t.Fatal(err)
	}
	packet := make([]byte, 42)
	for i := 0; i < 6; i++ {
		packet[i] = 255
	}
	copy(packet[6:12], iface.HardwareAddr)
	packet[12] = 8
	packet[13] = 6
	packet[15] = 1
	packet[16] = 8
	packet[18] = 6
	packet[19] = 4
	packet[21] = 1
	copy(packet[22:28], iface.HardwareAddr)
	copy(packet[28:32], net.ParseIP("172.30.0.2").To4())
	copy(packet[38:42], net.ParseIP(target).To4())
	dest := &unix.SockaddrLinklayer{Ifindex: iface.Index, Halen: 6}
	for i := 0; i < 6; i++ {
		dest.Addr[i] = 255
	}
	if err = unix.Sendto(fd, packet, 0, dest); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(350 * time.Millisecond)
	for time.Now().Before(until) {
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		if _, err = unix.Poll(fds, 50); err != nil {
			t.Fatal(err)
		}
		if fds[0].Revents == 0 {
			continue
		}
		b := make([]byte, 1500)
		n, _, err := unix.Recvfrom(fd, b, 0)
		if err != nil {
			t.Fatal(err)
		}
		if n >= 42 && b[20] == 0 && b[21] == 2 && net.IP(b[28:32]).String() == target {
			t.Fatal("EIP announced by ARP", target)
		}
	}
}

// The installed reset unit executes this binary through the same bounded root
// entry point as production, independently of the control service fixture.
func init() {
	if len(os.Args) == 3 && os.Args[1] == "instance-control" && os.Args[2] == "--group-hairpin-reset" {
		RunInstanceControl(os.Args[2:])
		os.Exit(0)
	}
}

func hairpinControlUnit(t *testing.T, payload, test string) string {
	t.Helper()
	base, err := unitsFS.ReadFile("units/carlos-instance-control.service")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(string(base), "\n") {
		// Socket activation and instance mounts are supplied by this fixture.
		// Every Service hardening directive is retained byte for byte.
		if strings.HasPrefix(line, "Requires=") || strings.HasPrefix(line, "After=") {
			continue
		}
		if strings.HasPrefix(line, "ExecStart=") {
			line = "ExecStart=" + payload + " -test.run=^" + test + "$ -test.v -test.timeout=4m"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n") + "\n" + hairpinControlDropIn + "Environment=HAIRPIN_CONTROL=1\n"
}

func TestHairpinControlPayload(t *testing.T) {
	if os.Getenv("HAIRPIN_CONTROL") != "1" {
		t.Fatal("fixture-only payload")
	}
	uid, gid := generationRunnerRegistryUser(t)
	ctlLn, err := net.Listen("unix", controlsock.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chown(controlsock.Path, uid, gid); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(controlsock.Path, 0600); err != nil {
		t.Fatal(err)
	}
	srv := &instancectl.Server{PeerOK: func(net.Conn) error { return nil }, LocalAddrs: instancectl.LocalAddresses, Systemctl: func(ctx context.Context, args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
		return string(out), err
	}, Logf: t.Logf}

	defer ctlLn.Close()
	if err := srv.Serve(t.Context(), ctlLn); err != nil {
		t.Fatal(err)
	}
}

func TestHairpinRollbackPayload(t *testing.T) {
	if os.Getenv("HAIRPIN_CONTROL") != "1" {
		t.Fatal("fixture-only payload")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	config, err := hairpin.Load()
	if err != nil || config == nil {
		t.Fatal(err)
	}
	parent := instancectl.InstancesSlice
	l, err := hairpin.Acquire(ctx)
	if err != nil || l == nil {
		t.Fatal("rollback lock", err)
	}
	plainDeny := func(ctx context.Context, on bool) error {
		local, err := instancectl.LocalAddresses()
		if err != nil {
			return err
		}
		var values []string
		for _, p := range local {
			if on && p.IsSingleIP() && slices.Contains(config.PublicIPs, p.Addr().String()) {
				continue
			}
			values = append(values, p.String())
		}
		slices.Sort(values)
		_, err = exec.CommandContext(ctx, "systemctl", "set-property", "--runtime", parent, "IPAddressDeny=", "IPAddressDeny="+strings.Join(values, " ")).CombinedOutput()
		return err
	}
	injected := errors.New("injected post-assignment save failure")
	ops := hairpin.Operations{Install: l.Install, Verify: l.Verify, Addresses: l.Addresses, Exempt: plainDeny, Save: func(on, closed bool) error {
		if on {
			return injected
		}
		return l.Save(hairpin.State{Process: l.State.Process, Closed: closed})
	}}
	rollbackErr := ops.Enable(ctx)
	l.Close()
	if !errors.Is(rollbackErr, injected) {
		t.Fatal("rollback did not reach post-assignment failure", rollbackErr)
	}

	hairpinAssertEmpty(t)
}
