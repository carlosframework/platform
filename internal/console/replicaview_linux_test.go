//go:build linux

package console

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/replicas"
)

// The access decision, witnessed: the console reads the agent's private
// socket as the same user, through a 0700 directory, and refuses a
// directory others may enter or a path that is not a socket. Every refusal
// is errNoHubReading, which the views turn into unknown copies.
func TestReplicaVisibilityReadsThePrivateSocket(t *testing.T) {
	base, err := os.MkdirTemp(os.Getenv("TMPDIR"), "rv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	dir := filepath.Join(base, ".replicas")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "health.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	want := map[string]replicas.Snapshot{"shop.example.com": {Host: "shop.example.com", Desired: 2,
		Copies: []replicas.Copy{{Box: "b1", State: "running", Healthy: true}}}}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/replica-health" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(want)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	got, err := readReplicaHealthSocket(context.Background(), path)
	if err != nil || len(got["shop.example.com"].Copies) != 1 || !got["shop.example.com"].Copies[0].Healthy {
		t.Fatalf("read %+v %v, want the hub's table", got, err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := readReplicaHealthSocket(context.Background(), path); !errors.Is(err, errNoHubReading) {
		t.Fatalf("a directory others may enter: %v, want no hub reading", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readReplicaHealthSocket(context.Background(), plain); !errors.Is(err, errNoHubReading) {
		t.Fatalf("a file that is not a socket: %v, want no hub reading", err)
	}
	if _, err := readReplicaHealthSocket(context.Background(), filepath.Join(dir, "absent.sock")); !errors.Is(err, errNoHubReading) {
		t.Fatalf("no socket: %v, want no hub reading", err)
	}
}

// serveHubSocket serves want at <TMPDIR>/rvNNN/.replicas/health.sock, in a
// 0700 directory, as this process's user. The directory goes at cleanup.
func serveHubSocket(t *testing.T, want map[string]replicas.Snapshot) string {
	t.Helper()
	base, err := os.MkdirTemp(os.Getenv("TMPDIR"), "rv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	dir := filepath.Join(base, ".replicas")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "health.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(want)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return path
}

// A console running as root reads the socket when the directory, the
// socket and the peer are all the agent user's uid (here, this test's own
// uid stands in for carlos). It refuses when the agent user cannot be
// resolved, resolves to root, or is a uid that owns nothing here.
func TestReplicaVisibilityRootConsoleReadsTheAgentSocket(t *testing.T) {
	me := uint32(os.Geteuid())
	if me == 0 {
		t.Skip("needs a non-root test user to stand in for the agent")
	}
	path := serveHubSocket(t, map[string]replicas.Snapshot{"shop.example.com": {Host: "shop.example.com", Desired: 2}})
	oldEUID, oldAgent := consoleEUID, replicaAgentUIDOf
	t.Cleanup(func() { consoleEUID, replicaAgentUIDOf = oldEUID, oldAgent })
	consoleEUID = func() int { return 0 }
	var asked string
	replicaAgentUIDOf = func(name string) (uint32, error) { asked = name; return me, nil }
	got, err := readReplicaHealthSocket(context.Background(), path)
	if err != nil || got["shop.example.com"].Desired != 2 || asked != "carlos" {
		t.Fatalf("root console: %+v %v (asked for %q), want the hub's table via the carlos uid", got, err, asked)
	}
	for name, agent := range map[string]func(string) (uint32, error){
		"no such user":       func(string) (uint32, error) { return 0, errors.New("unknown user carlos") },
		"agent user is root": func(string) (uint32, error) { return 0, nil },
		"another uid":        func(string) (uint32, error) { return me + 1, nil },
	} {
		replicaAgentUIDOf = agent
		if _, err := readReplicaHealthSocket(context.Background(), path); !errors.Is(err, errNoHubReading) {
			t.Fatalf("root console, %s: %v, want no hub reading", name, err)
		}
	}
	// A non-root console never consults the agent user: its own uid rules.
	consoleEUID = func() int { return int(me) + 1 }
	replicaAgentUIDOf = func(string) (uint32, error) { return me, nil }
	if _, err := readReplicaHealthSocket(context.Background(), path); !errors.Is(err, errNoHubReading) {
		t.Fatalf("a console of another non-root uid: %v, want no hub reading", err)
	}
}
