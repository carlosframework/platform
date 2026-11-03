//go:build linux

package host

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
)

func TestDemoDenyAllKernel(t *testing.T) {
	if os.Getenv("CARLOS_DEMO_KERNEL_WITNESS") != "1" {
		t.Skip("kernel witness outstanding: needs a designated systemd sandbox (not evidence)")
	}
	if os.Geteuid() != 0 {
		t.Fatal("designated systemd sandbox must run witness as root")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("systemctl %v: %s: %v", args, out, err)
		}
		return string(out)
	}
	root := t.TempDir()
	if err := installDemoUnits(root, demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}); err != nil {
		t.Fatal(err)
	}
	drop, err := os.ReadFile(filepath.Join(root, "etc/systemd/system/carlos-instance@.service.d/90-carlos-demo.conf"))
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(root, "app.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(ln) }()
	defer func() { _ = server.Close(); <-done }()
	name := fmt.Sprintf("carlos-demo-witness-%d", os.Getpid())
	slice, unit := name+".slice", name+".service"
	files := []string{filepath.Join("/run/systemd/system", slice), filepath.Join("/run/systemd/system", unit)}
	// O_EXCL protects a pre-existing unit. Cleanup removes only files we created.
	var created []string
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		for i := len(created) - 1; i >= 0; i-- {
			u := filepath.Base(created[i])
			_, _ = exec.CommandContext(cleanup, "systemctl", "stop", u).CombinedOutput()
			_, _ = exec.CommandContext(cleanup, "systemctl", "reset-failed", u).CombinedOutput()
		}
		for _, p := range created {
			_ = os.Remove(p)
		}
		_, _ = exec.CommandContext(cleanup, "systemctl", "daemon-reload").CombinedOutput()
	}()
	contents := []string{"[Slice]\nIPAddressAllow=192.0.2.53 192.0.2.10\n", fmt.Sprintf("[Unit]\nRequires=%s\nAfter=%s\n[Service]\nType=oneshot\nRemainAfterExit=yes\nSlice=%s\nExecStart=%q -test.run=^TestDemoDenyAllKernelHelper$\nEnvironment=CARLOS_DEMO_KERNEL_HELPER=%s\n", slice, slice, slice, exe, sock) + string(drop)}
	for i, p := range files {
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err != nil {
			t.Fatal(err)
		}
		created = append(created, p)
		_, err = f.WriteString(contents[i])
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("write unit: %v %v", err, closeErr)
		}
	}
	run("daemon-reload")
	show := run("show", unit, "-p", "PrivateNetwork,RestrictAddressFamilies,IPAddressDeny,IPAddressAllow,MemoryMax,CPUWeight,CPUQuotaPerSecUSec,IOWeight")
	for _, line := range []string{"PrivateNetwork=yes", "RestrictAddressFamilies=AF_UNIX", "IPAddressAllow=", "MemoryMax=268435456", "CPUWeight=50", "CPUQuotaPerSecUSec=500ms", "IOWeight=50"} {
		if !strings.Contains("\n"+show, "\n"+line+"\n") {
			t.Fatalf("effective property missing %q: %s", line, show)
		}
	}
	if !strings.Contains(show, "IPAddressDeny=0.0.0.0/0 ::/0") && !strings.Contains(show, "IPAddressDeny=::/0 0.0.0.0/0") {
		t.Fatalf("deny readback: %s", show)
	}
	run("start", unit)
	if got := strings.TrimSpace(run("show", unit, "-p", "Result", "--value")); got != "success" {
		t.Fatalf("witness result %s", got)
	}
}

func TestDemoDenyAllKernelHelper(t *testing.T) {
	sock := os.Getenv("CARLOS_DEMO_KERNEL_HELPER")
	if sock == "" {
		t.Skip("kernel helper only")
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
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	resp, err := client.Get("http://app/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatal(resp.Status)
	}
	if os.Getenv("CARLOS_DEMO_KERNEL_CHILD") == "" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(exe, "-test.run=^TestDemoDenyAllKernelHelper$")
		cmd.Env = append(os.Environ(), "CARLOS_DEMO_KERNEL_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("child network witness: %s: %v", out, err)
		}
	}
}
