//go:build unix

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
)

// TestFleetSocketOnlyAnswersBoxDoors: on the unix listener only the box
// doors reach the console; on TCP everything does, as before.
func TestFleetSocketOnlyAnswersBoxDoors(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "console") })
	h := fleetSocketOnly(inner)
	unix := &net.UnixAddr{Name: "/run/carlos-console/fleet.sock", Net: "unix"}
	tcp := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8090}
	for _, tc := range []struct {
		local        net.Addr
		method, path string
		want         int
	}{
		{unix, "POST", "/api/fleet/replicas/a/app/h/coordinator", 200},
		{unix, "POST", "/api/fleet/seeds/f/b/placed", 200},
		{unix, "GET", "/api/fleet/replicas/a/app/h/coordinator", 404},
		{unix, "POST", "/api/cli/apps", 404},
		{unix, "GET", "/", 404},
		{tcp, "GET", "/", 200},
		{tcp, "POST", "/api/cli/apps", 200},
	} {
		r := httptest.NewRequest(tc.method, "http://console-fleet"+tc.path, nil)
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, tc.local))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s %s %s: %d, want %d", tc.local.Network(), tc.method, tc.path, w.Code, tc.want)
		}
	}
}

// shortTempDir is a temp directory short enough for a unix socket path
// (macOS caps sun_path at 104 bytes).
func shortTempDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "cf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func TestOpenFleetSocketDirChecks(t *testing.T) {
	var logs []string
	logf := func(f string, a ...any) { logs = append(logs, f) }
	base := shortTempDir(t)
	if ln := openFleetSocket(filepath.Join(base, "missing"), filepath.Join(base, "missing", "s"), logf); ln != nil {
		t.Fatal("listened with no directory")
	}
	open := filepath.Join(base, "open")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	if ln := openFleetSocket(open, filepath.Join(open, "s"), logf); ln != nil {
		t.Fatal("listened in a directory others can write")
	}
	link := filepath.Join(base, "link")
	good := filepath.Join(base, "good")
	if err := os.Mkdir(good, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if ln := openFleetSocket(link, filepath.Join(link, "s"), logf); ln != nil {
		t.Fatal("listened through a symlinked directory")
	}
	sock := filepath.Join(good, "s")
	if err := os.WriteFile(sock, nil, 0o600); err != nil { // a stale file
		t.Fatal(err)
	}
	ln := openFleetSocket(good, sock, logf)
	if ln == nil {
		t.Fatalf("no listener in a good directory: %v", logs)
	}
	defer ln.Close()
	fi, err := os.Lstat(sock)
	if err != nil || fi.Mode().Type() != os.ModeSocket || fi.Mode().Perm() != 0o666 {
		t.Fatalf("socket %v %v", fi, err)
	}
	if reason := fleetSocketDirRefusal(mustStat(t, good), os.Geteuid()+1); !strings.Contains(reason, "owned by uid") {
		t.Fatalf("foreign owner: %q", reason)
	}
}

func mustStat(t *testing.T, p string) os.FileInfo {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

// failingListener fails its first Accept, as a broken fleet socket would.
type failingListener struct{ net.Listener }

func (failingListener) Accept() (net.Conn, error) { return nil, errors.New("fleet socket broke") }

// TestConsoleStopFleetSocketLifecycle: a fleet listener that fails is
// logged and the TCP listener keeps serving; a stop closes both listeners
// and drains a request in flight on the fleet socket before serve returns.
func TestConsoleStopFleetSocketLifecycle(t *testing.T) {
	t.Run("failure is not the console's exit", func(t *testing.T) {
		r := newBareStopRig(t, time.Minute, time.Minute, time.Minute)
		base := shortTempDir(t)
		ul, err := net.Listen("unix", filepath.Join(base, "s"))
		if err != nil {
			t.Fatal(err)
		}
		r.stop.also = []net.Listener{failingListener{ul}}
		logged := make(chan struct{}, 1)
		logf := r.stop.logf
		r.stop.logf = func(format string, a ...any) {
			logf(format, a...)
			if strings.Contains(fmt.Sprintf(format, a...), "fleet socket broke") {
				select {
				case logged <- struct{}{}:
				default:
				}
			}
		}
		addr, _, result := r.serve(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok") }))
		guard(t, logged, "the fleet listener's failure logged")
		resp, err := http.Get("http://" + addr + "/")
		if err != nil {
			t.Fatalf("TCP stopped with the fleet listener: %v", err)
		}
		resp.Body.Close()
		select {
		case code := <-result:
			t.Fatalf("serve returned %d after a fleet listener failure", code)
		default:
		}
		r.sigs <- syscall.SIGTERM
		if code := guard(t, result, "serve returning"); code != 0 {
			t.Fatalf("exit %d", code)
		}
	})
	t.Run("stop closes and drains both", func(t *testing.T) {
		r := newBareStopRig(t, time.Minute, time.Minute, time.Minute)
		base := shortTempDir(t)
		sock := filepath.Join(base, "s")
		ul, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		r.stop.also = []net.Listener{ul}
		entered, proceed := make(chan struct{}), make(chan struct{})
		_, shutdownStarted, result := r.serve(fleetSocketOnly(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			close(entered)
			<-proceed
			io.WriteString(w, "done")
		})))
		client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		}}}
		got := make(chan string, 1)
		go func() {
			resp, err := client.Post("http://console-fleet/api/fleet/replicas/a/app/h/coordinator", "application/json", strings.NewReader("{}"))
			if err != nil {
				got <- err.Error()
				return
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			got <- string(b)
		}()
		guard(t, entered, "the fleet request entering the handler")
		r.sigs <- syscall.SIGTERM
		guard(t, shutdownStarted, "Shutdown starting")
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
			t.Fatal("the fleet socket accepted after the signal")
		}
		close(proceed)
		if body := guard(t, got, "the fleet reply"); body != "done" {
			t.Fatalf("fleet request in flight: %q", body)
		}
		if code := guard(t, result, "serve returning"); code != 0 {
			t.Fatalf("exit %d", code)
		}
	})
}

// TestFleetSocketOptionsStar: "OPTIONS *" is answered by net/http before
// any handler unless the server turns that off; through guardFleetSocket
// it gets 404 on the fleet socket and the same empty 200 as before on TCP
// (task 5 review R1 P2).
func TestFleetSocketOptionsStar(t *testing.T) {
	srv := console.NewHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "console") }))
	guardFleetSocket(srv)
	base := shortTempDir(t)
	ul, err := net.Listen("unix", filepath.Join(base, "s"))
	if err != nil {
		t.Fatal(err)
	}
	tl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ul)
	go srv.Serve(tl)
	t.Cleanup(func() { srv.Close() })
	ask := func(network, addr, request string) string {
		t.Helper()
		c, err := net.Dial(network, addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(10 * time.Second))
		if _, err := io.WriteString(c, request); err != nil {
			t.Fatal(err)
		}
		line, err := bufio.NewReader(c).ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(line)
	}
	const options = "OPTIONS * HTTP/1.1\r\nHost: console\r\nConnection: close\r\n\r\n"
	if got := ask("unix", ul.Addr().String(), options); got != "HTTP/1.1 404 Not Found" {
		t.Errorf("fleet socket OPTIONS *: %q", got)
	}
	if got := ask("tcp", tl.Addr().String(), options); got != "HTTP/1.1 200 OK" {
		t.Errorf("TCP OPTIONS *: %q", got)
	}
	const door = "POST /api/fleet/replicas/a/app/h/coordinator HTTP/1.1\r\nHost: console\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
	if got := ask("unix", ul.Addr().String(), door); got != "HTTP/1.1 200 OK" {
		t.Errorf("fleet socket box door: %q", got)
	}
	const page = "GET / HTTP/1.1\r\nHost: console\r\nConnection: close\r\n\r\n"
	if got := ask("unix", ul.Addr().String(), page); got != "HTTP/1.1 404 Not Found" {
		t.Errorf("fleet socket page: %q", got)
	}
}
