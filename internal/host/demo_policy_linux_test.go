//go:build linux

package host

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
)

// These include aliases on distributions where /var/run is a symlink, and
// nscd's alternate location. /var is hidden even when /var/run is a directory.
var demoResolverSockets = []string{
	"/run/systemd/resolve/io.systemd.Resolve",
	"/var/run/systemd/resolve/io.systemd.Resolve",
	"/run/dbus/system_bus_socket",
	"/var/run/dbus/system_bus_socket",
	"/run/nscd/socket",
	"/var/run/nscd/socket",
	"/var/lib/nscd/socket",
}

func TestDemoDenyAllKernel(t *testing.T) {
	demoKernelAppWitness(t, nil)
}

func demoKernelAppWitness(t *testing.T, purge func(*testing.T, *instancectl.Server, string)) {
	if os.Getenv("CARLOS_DEMO_KERNEL_WITNESS") != "1" {
		t.Skip("kernel witness outstanding: needs a designated systemd sandbox (not evidence)")
	}
	if os.Geteuid() != 0 {
		t.Fatal("designated systemd sandbox must run witness as root")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	ctl := func(ctx context.Context, args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
		return string(out), err
	}
	run := func(args ...string) string {
		t.Helper()
		out, err := ctl(ctx, args...)
		if err != nil {
			t.Fatalf("systemctl %v: %s: %v", args, out, err)
		}
		return out
	}
	// The opt-in is for a disposable, idle, installed sandbox. Never replace
	// another build's templates or share a box with active tenant units.
	if out := run("list-units", "--state=active,activating", "--no-legend", "carlos-instance@*.service", "carlos-instance-gen@*.service"); strings.TrimSpace(out) != "" {
		t.Fatalf("sandbox has active instances: %s", out)
	}
	for _, unit := range []string{"carlos-instance@.service", "carlos-instance-gen@.service"} {
		want, err := unitsFS.ReadFile("units/" + unit)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join("/etc/systemd/system", unit))
		if err != nil || string(got) != string(want) {
			t.Fatalf("sandbox must have this build's template %s installed: %v", unit, err)
		}
	}
	u, err := user.Lookup("carlos")
	if err != nil {
		t.Fatal(err)
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		t.Fatal(err)
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := demo.NewIdentity(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	host := identity.Name + ".example.com"
	iid := provision.InstanceID(host)
	data, runtimeDir := "/data/instances/"+iid, "/run/carlos/instances/"+iid
	live := "/opt/carlos/live/" + host
	units := []string{instancectl.UnitName(instancectl.RoleRun, host), instancectl.GenUnitName(host, 7)}
	// All host-specific resources must be fresh before cleanup may own them.
	for _, path := range []string{data, runtimeDir, live, "/run/systemd/system.control/" + instancectl.SliceName(host) + ".d"} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("witness path already exists: %s (%v)", path, err)
		}
	}
	var files, dirs []string
	var listeners []net.Listener
	var listenerWG sync.WaitGroup
	var submitted []string
	// Registered before any mutation. Stop units before removing their files.
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), 60*time.Second)
		defer done()
		for _, ln := range listeners {
			_ = ln.Close()
		}
		listenerWG.Wait()
		stopped := true
		for _, unit := range submitted {
			if out, err := ctl(cleanup, "stop", unit); err != nil {
				t.Errorf("cleanup stop %s: %s: %v; retaining files", unit, out, err)
				stopped = false
			}
			_, _ = ctl(cleanup, "reset-failed", unit)
		}
		if !stopped {
			return
		}
		_, _ = ctl(cleanup, "stop", instancectl.SliceName(host))
		for i := len(files) - 1; i >= 0; i-- {
			if err := os.Remove(files[i]); err != nil && !os.IsNotExist(err) {
				t.Errorf("cleanup %s: %v", files[i], err)
			}
		}
		for i := len(dirs) - 1; i >= 0; i-- {
			if err := os.RemoveAll(dirs[i]); err != nil {
				t.Errorf("cleanup %s: %v", dirs[i], err)
			}
		}
		// Only this fresh host's runtime properties were written by setTier.
		_ = os.RemoveAll("/run/systemd/system.control/" + instancectl.SliceName(host) + ".d")
		_, _ = ctl(cleanup, "daemon-reload")
	}()
	mkdir := func(path string) {
		t.Helper()
		if err := os.Mkdir(path, 0755); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, path)
	}
	create := func(path string, data []byte, mode os.FileMode) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, path)
		_, err = f.Write(data)
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("write %s: %v %v", path, err, closeErr)
		}
	}
	for _, path := range []string{data, runtimeDir} {
		mkdir(path)
		if err := os.Chown(path, uid, gid); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	create(live, binary, 0755)
	// Exercise real reachable pathname sockets, including a generic service
	// outside /run. If a resolver isn't installed, a sentinel occupies its
	// exact path; a missing host daemon must not make the witness pass.
	paths := append(append([]string{}, demoResolverSockets...), "/run/"+iid+".sock", "/var/"+iid+".sock")
	for _, path := range paths {
		if _, err := os.Stat(path); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		var missing []string
		for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
			if _, err := os.Stat(dir); err == nil {
				break
			} else if !os.IsNotExist(err) {
				t.Fatal(err)
			}
			missing = append(missing, dir)
		}
		for i := len(missing) - 1; i >= 0; i-- {
			mkdir(missing[i])
		}
		ln, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		listeners = append(listeners, ln)
		if err := os.Chmod(path, 0666); err != nil {
			t.Fatal(err)
		}
		listenerWG.Add(1)
		go func() {
			defer listenerWG.Done()
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				_ = c.Close()
			}
		}()
	}
	pathsJSON, _ := json.Marshal(paths)
	// Prove each socket is reachable as carlos outside the sandbox first.
	preflight := exec.CommandContext(ctx, live, "-test.run=^TestDemoDenyAllKernelHelper$")
	preflight.Env = []string{"CARLOS_DEMO_KERNEL_HELPER=control", "CARLOS_DEMO_KERNEL_PATHS=" + string(pathsJSON)}
	preflight.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
	if out, err := preflight.CombinedOutput(); err != nil {
		t.Fatalf("socket control: %s: %v", out, err)
	}
	cfg := demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}
	for _, unit := range []string{"carlos-instance@.service", "carlos-instance-gen@.service"} {
		dir := filepath.Join("/etc/systemd/system", unit+".d")
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			mkdir(dir)
		} else if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "90-carlos-demo.conf")
		// Do not overwrite a pre-existing template override, even in the sandbox.
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("sandbox needs no existing demo drop-in: %s (%v)", path, err)
		}
		files = append(files, path)
	}
	if err := installDemoUnits("/", cfg); err != nil {
		t.Fatal(err)
	}
	// A per-host parent allow deliberately challenges the unit's private netns.
	sliceDir := "/run/systemd/system/" + instancectl.SliceName(host) + ".d"
	mkdir(sliceDir)
	create(filepath.Join(sliceDir, "50-witness.conf"), []byte("[Slice]\nIPAddressAllow=192.0.2.53 192.0.2.10\n"), 0644)
	for i, unit := range units {
		t.Run(unit, func(t *testing.T) {
			key := iid
			launchName := instancectl.LaunchFileName(instancectl.RoleRun)
			logPath := "/run/carlos/logs/" + iid + ".run.sock"
			query := "/start?host=" + host + "&role=run&memory_max=2147483648"
			if i == 1 {
				key = instancectl.GenKey(host, 7)
				launchName = instancectl.GenLaunchFileName(7)
				logPath = instancectl.GenLogSocket(host, 7)
				query += "&gen=7"
			}
			// Root owns executable mounts and writes the generation drop-in itself.
			for _, dir := range []string{"/run/carlos-control/exe/" + key, "/run/systemd/system/" + unit + ".d"} {
				mkdir(dir)
			}
			create(logPath, nil, 0644)
			socketDir := runtimeDir
			if i == 1 {
				// Match the agent's per-generation socket layout beneath the
				// runtime bind, so the /run overlay must preserve this too.
				socketDir = filepath.Join(runtimeDir, "g7")
				mkdir(socketDir)
				if err := os.Chown(socketDir, uid, gid); err != nil {
					t.Fatal(err)
				}
			}
			sock := socketDir + "/app.sock"
			launch := instancectl.Launch{Schema: instancectl.LaunchSchema, Host: host, Argv: []string{live, "-test.run=^TestDemoDenyAllKernelHelper$"}, Env: []string{"CARLOS_DEMO_KERNEL_HELPER=" + sock, "CARLOS_DEMO_KERNEL_PATHS=" + string(pathsJSON), "CARLOS_DEMO_KERNEL_UID=" + u.Uid}}
			raw, _ := json.Marshal(launch)
			create(filepath.Join(data, launchName), raw, 0644)
			badDir := "/etc/systemd/system/" + unit + ".d"
			mkdir(badDir)
			bad := filepath.Join(badDir, "99-witness.conf")
			create(bad, []byte("[Service]\nPrivateNetwork=no\n"), 0644)
			run("daemon-reload")
			starts, readbacks := 0, 0
			s := &instancectl.Server{DemoBox: true, CgroupRoot: "/sys/fs/cgroup", DropInDir: "/run/systemd/system", ExeRoot: "/run/carlos-control/exe", Systemctl: func(c context.Context, args ...string) (string, error) {
				if args[0] == "start" {
					submitted = append(submitted, unit)
					starts++
				}
				if strings.Contains(strings.Join(args, " "), "TemporaryFileSystem") {
					readbacks++
				}
				return ctl(c, args...)
			}}
			request := func() *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, httptest.NewRequest("POST", query, nil).WithContext(ctx))
				return w
			}
			w := request()
			if w.Code < 400 || !strings.Contains(w.Body.String(), "DEMO-POLICY") || starts != 0 || readbacks == 0 {
				t.Fatalf("bad drop-in not refused by root readback: %d %s starts=%d checks=%d", w.Code, w.Body, starts, readbacks)
			}
			if err := os.Remove(bad); err != nil {
				t.Fatal(err)
			}
			run("daemon-reload")
			w = request()
			// A 200 from this handler requires both demoCgroup reads to pass.
			if w.Code != 200 || starts != 1 || readbacks < 2 {
				t.Fatalf("real root start/readback: %d %s; log: %s", w.Code, w.Body, readDemoWitnessLog(logPath))
			}
			transport := &http.Transport{DialContext: func(c context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(c, "unix", sock)
			}}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport, Timeout: time.Second}
			for {
				resp, err := client.Get("http://app/")
				if err == nil {
					body, _ := io.ReadAll(resp.Body)
					resp.Body.Close()
					if resp.StatusCode != 200 || string(body) != "ok" {
						t.Fatalf("app response %s", body)
					}
					break
				}
				state := run("show", unit, "-p", "ActiveState", "-p", "Result", "-p", "ExecMainStatus")
				if strings.Contains(state, "ActiveState=failed") || strings.Contains(state, "ActiveState=inactive") {
					t.Fatalf("real unit exited before publishing its socket (226 means NAMESPACE): %s; log: %s", state, readDemoWitnessLog(logPath))
				}
				select {
				case <-ctx.Done():
					t.Fatalf("fixture did not prove isolation: %v; log: %s", err, readDemoWitnessLog(logPath))
				case <-time.After(50 * time.Millisecond):
				}
			}
			if state := strings.TrimSpace(run("show", unit, "-p", "ActiveState", "--value")); state != "active" {
				t.Fatalf("socket served without an active real unit: %s", state)
			}
			if purge != nil && i == len(units)-1 {
				purge(t, s, host)
			} else {
				run("stop", unit)
			}
			if result := strings.TrimSpace(run("show", unit, "-p", "Result", "--value")); result != "success" {
				t.Fatalf("real unit stop/ExecStopPost failed: %s; log: %s", result, readDemoWitnessLog(logPath))
			}
			_ = os.Remove(sock)
		})
	}
}

func readDemoWitnessLog(path string) string { b, _ := os.ReadFile(path); return string(b) }

func TestDemoDenyAllKernelHelper(t *testing.T) {
	sock := os.Getenv("CARLOS_DEMO_KERNEL_HELPER")
	if sock == "" {
		t.Skip("kernel helper only")
	}
	if os.Geteuid() == 0 {
		t.Fatal("fixture must run as carlos")
	}
	var paths []string
	if err := json.Unmarshal([]byte(os.Getenv("CARLOS_DEMO_KERNEL_PATHS")), &paths); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		conn, err := net.DialTimeout("unix", path, time.Second)
		if sock == "control" {
			if err != nil {
				t.Fatalf("outside control %s: %v", path, err)
			}
			conn.Close()
			continue
		}
		if conn != nil {
			// A resolver request must not even reach the transport. This varlink
			// request names a reserved test domain, never an external tenant.
			if strings.Contains(path, "io.systemd.Resolve") {
				_, _ = conn.Write([]byte("{\"method\":\"io.systemd.Resolve.ResolveHostname\",\"parameters\":{\"name\":\"demo-witness.example.com\",\"family\":2}}\x00"))
			}
			conn.Close()
			t.Fatalf("host service socket reachable: %s", path)
		}
		if !errors.Is(err, syscall.ENOENT) && !errors.Is(err, syscall.EACCES) && !errors.Is(err, syscall.EPERM) {
			t.Fatalf("%s: not a mount refusal: %v", path, err)
		}
	}
	if sock == "control" {
		return
	}
	if _, err := os.Stat("/run/carlos-control"); !errors.Is(err, syscall.ENOENT) {
		t.Fatalf("control directory must be absent beneath the /run tmpfs: %v", err)
	}
	for _, path := range demoResolverSockets {
		demoResolutionRefused(t, path)
	}
	if strconv.Itoa(os.Geteuid()) != os.Getenv("CARLOS_DEMO_KERNEL_UID") {
		t.Fatal("wrong fixture uid")
	}
	for _, addr := range []string{"203.0.113.1:80", "[2001:db8::1]:80", "127.0.0.1:80", "169.254.169.254:80", "192.0.2.53:53", "192.0.2.10:80"} {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if conn != nil {
			conn.Close()
			t.Fatalf("network connection succeeded: %s", addr)
		}
		if !errors.Is(err, syscall.EAFNOSUPPORT) && !errors.Is(err, syscall.EPERM) && !errors.Is(err, syscall.EACCES) {
			t.Fatalf("%s: refusal does not prove filtering: %v", addr, err)
		}
	}
	if os.Getenv("CARLOS_DEMO_KERNEL_CHILD") == "1" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestDemoDenyAllKernelHelper$")
	cmd.Env = append(os.Environ(), "CARLOS_DEMO_KERNEL_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %s: %v", out, err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	// Readiness is published only after every parent and child check passes.
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })}
	defer server.Close()
	if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		t.Fatal(err)
	}
}

// Attempt the resolver protocols as well as checking connect's precise errno.
// The transport check above is essential: an unavailable method is not proof
// that the socket itself is isolated.
func demoResolutionRefused(t *testing.T, path string) {
	t.Helper()
	const name = "demo-witness.example.com"
	if strings.Contains(path, "system_bus_socket") {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/usr/bin/busctl", "--address=unix:path="+path, "--timeout=1", "call", "org.freedesktop.resolve1", "/org/freedesktop/resolve1", "org.freedesktop.resolve1.Manager", "ResolveHostname", "isit", "0", name, "2", "0")
		cmd.Env = append(os.Environ(), "LC_ALL=C")
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("D-Bus resolved %s through %s: %s", name, path, out)
		}
		if !strings.Contains(string(out), "No such file or directory") && !strings.Contains(string(out), "Permission denied") {
			t.Fatalf("D-Bus failure was not socket isolation: %s: %v", out, err)
		}
		return
	}
	// varlink ResolveHostname and nscd GETAI use a stream pathname socket.
	request := []byte("{\"method\":\"io.systemd.Resolve.ResolveHostname\",\"parameters\":{\"name\":\"" + name + "\",\"family\":2}}\x00")
	if strings.Contains(path, "nscd/socket") {
		key := []byte(name + "\x00")
		request = make([]byte, 12+len(key))
		binary.NativeEndian.PutUint32(request[0:4], 2)  // NSCD_VERSION
		binary.NativeEndian.PutUint32(request[4:8], 14) // GETAI
		binary.NativeEndian.PutUint32(request[8:12], uint32(len(key)))
		copy(request[12:], key)
	}
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		if !errors.Is(err, syscall.ENOENT) && !errors.Is(err, syscall.EACCES) && !errors.Is(err, syscall.EPERM) {
			t.Fatalf("resolver transport: %v", err)
		}
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	_, _ = conn.Write(request)
	t.Fatalf("resolver transport allowed request through %s", path)
}
