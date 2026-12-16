package edge

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The main guard of #1734 (after the round 2 scope cut, R14): the production
// RunWithActivatorReady, in a child process. The home map's own reads (the
// edges files and the mesh keys) are served, since its refresh stays before
// the bind as on main; EVERY other deployment store call (the cert mirror,
// the door keys, imports, everything) is held from process start by a store
// that ignores its context, as a DirStore does. The edge must bind within
// the home map's time plus local work (2 s here, its store being local),
// answer HTTPS with a host certificate from its disk cache and a remote-only
// host's wildcard (its parent from the live home map, its PEM from the
// cache), and make no store call other than the home map's before it
// serves. Releasing the store must then let the cert mirror and the door's
// keys land (the door opens after its first key refresh).
const (
	prebindChildEnv = "CARLOS_TEST_PREBIND_CHILD"
	prebindLocal    = "app.example.test"
	prebindParent   = "bab.apps.test"
	prebindRemote   = "web." + prebindParent
)

func TestEdgeBindsAndServesFromDiskWithEveryStoreReadHeld(t *testing.T) {
	if os.Getenv(prebindChildEnv) == "1" {
		prebindChild()
		return
	}
	dd := t.TempDir()
	storeDir := t.TempDir()
	store := release.NewDirStore(storeDir)

	// The registry: one local route, served from this box.
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "app") }))
	defer backend.Close()
	reg, err := registry.Open(filepath.Join(dd, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: prebindLocal, Kind: "service", Status: "ready", Addr: backend.Listener.Addr().String(), Account: "bab", App: "web"}); err != nil {
		t.Fatal(err)
	}
	// The app's edge rules, as a running box keeps them in its registry:
	// the gate the ready hook arms serves it from the bind.
	if err := reg.SetEdgeRules(context.Background(), registry.EdgeRulesRow{Account: "bab", App: "web", Rules: []byte(rulesEmpty)}); err != nil {
		t.Fatal(err)
	}
	// A static route too: its handler is built by the startup reloads,
	// which must not read the store either (Fable M3).
	if err := reg.Upsert(registry.Route{Host: "site.example.test", Kind: "static", App: "site", Channel: "canary/x", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	// And a sign-in target (#852): its account's revocation list is read by
	// the sign-in mirror, a loop like the others, only once the edge serves.
	if err := reg.Upsert(registry.Route{Host: "gated.bab.apps.test", Kind: "instance", Status: "ready", Addr: backend.Listener.Addr().String(), Account: "bab", App: "gated",
		Gate: "x", SignIn: "https://console.example.test " + strings.Repeat("ab", 16)}); err != nil {
		t.Fatal(err)
	}
	reg.Close()

	// The bucket: another box's edges file homing a platform host under an
	// account parent this box serves nothing under, and the local host's
	// cert as the issuer published it.
	putJSON(t, store, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"`+prebindRemote+`":{"role":"home","platform":true}}}`)
	putBucket(t, store, prebindLocal, hostCertPEM(t, prebindLocal, time.Now().Add(60*24*time.Hour)))
	if err := mintMeshKey(context.Background(), store); err != nil {
		t.Fatal(err)
	}

	// This box's disk, as an earlier run left it: the local host's cert and
	// the parent's wildcard in the acme cache.
	acme := autocert.DirCache(filepath.Join(dd, "acme"))
	if err := acme.Put(context.Background(), prebindLocal, hostCertPEM(t, prebindLocal, time.Now().Add(60*24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	wc, key := selfSignedWildcard(t, prebindParent, time.Now().Add(60*24*time.Hour))
	pem, err := encodeWildcardPEM(wc, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := acme.Put(context.Background(), wildcardPEMKey(prebindParent), pem); err != nil {
		t.Fatal(err)
	}

	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	door := filepath.Join(shortSockDir(t), "door.sock")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestEdgeBindsAndServesFromDiskWithEveryStoreReadHeld$")
	cmd.Dir = dd
	cmd.Env = []string{"HOME=" + dd, "TMPDIR=" + dd, "CARLOS_DATA_DIR=" + dd, prebindChildEnv + "=1",
		"CARLOS_DEPLOYMENT_DIR=" + storeDir, "CARLOS_RELEASE_PUBKEY=" + base64.StdEncoding.EncodeToString(pub),
		"PLATFORM_APPS_DOMAIN=apps.test", "CARLOS_TEST_DOOR=" + door}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	lines := make(chan string, 256)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	var seen []string
	next := func(want string) string {
		t.Helper()
		for l := range lines {
			seen = append(seen, l)
			if strings.Contains(l, "TEST store call before serving") {
				t.Fatalf("a store call before the edge served: %s\n%s", l, strings.Join(seen, "\n"))
			}
			if strings.Contains(l, want) {
				return l
			}
		}
		t.Fatalf("the child ended before %q:\n%s", want, strings.Join(seen, "\n"))
		return ""
	}

	line := next("edge: listeners: ")
	m := regexp.MustCompile(`https (\S+) `).FindStringSubmatch(line)
	if m == nil {
		t.Fatalf("no https address in %q", line)
	}
	addr := m[1]
	leaf := func(sni string) string {
		t.Helper()
		c, err := tls.DialWithDialer(&net.Dialer{Timeout: 2 * time.Second}, "tcp", addr, &tls.Config{ServerName: sni, InsecureSkipVerify: true})
		if err != nil {
			t.Fatalf("handshake for %s: %v\n%s", sni, err, strings.Join(seen, "\n"))
		}
		defer c.Close()
		return c.ConnectionState().PeerCertificates[0].DNSNames[0]
	}
	if got := leaf(prebindLocal); got != prebindLocal {
		t.Fatalf("%s was served a certificate for %s", prebindLocal, got)
	}
	if got := leaf(prebindRemote); got != "*."+prebindParent {
		t.Fatalf("%s (homed only on another box, known only from the snapshot) was served %s, want the cached wildcard", prebindRemote, got)
	}
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		},
	}}
	resp, err := client.Get("https://" + prebindLocal + "/")
	if err != nil {
		_ = cmd.Process.Signal(syscall.SIGQUIT)
		for l := range lines {
			seen = append(seen, l)
		}
		t.Fatalf("no HTTPS answer: %v\n%s", err, strings.Join(seen, "\n"))
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "app" {
		t.Fatalf("HTTPS answer %d %q, want the app's", resp.StatusCode, body)
	}
	// The child's own figure is the guard (Fable M4); the wall clock,
	// which includes starting the test binary, only has to be sane.
	bm := regexp.MustCompile(`bound (\S+) after the process started`).FindStringSubmatch(line)
	if bm == nil {
		t.Fatalf("the listeners line does not time the bind: %q", line)
	}
	if d, err := time.ParseDuration(bm[1]); err != nil || d > 2*time.Second {
		t.Fatalf("the child bound %s after it started, want within 2s (%s)", bm[1], line)
	}
	if took := time.Since(began); took > 20*time.Second {
		t.Fatalf("the listener answered HTTPS %s after the child was started", took)
	}

	// Release the store: the background refreshes land.
	stdin.Close()
	next("TEST refreshed: home map, cert mirror, door keys")
	_ = cmd.Process.Signal(syscall.SIGTERM)
	for l := range lines {
		seen = append(seen, l)
	}
	all := strings.Join(seen, "\n")
	t.Logf("the child's log:\n%s", all)
	for _, bad := range []string{"first door-key refresh failed", "TEST store call before serving"} {
		if strings.Contains(all, bad) {
			t.Fatalf("%q in the child's log:\n%s", bad, all)
		}
	}
}

// prebindChild is the child: the production startup over a held store.
func prebindChild() {
	var edge atomic.Pointer[Edge]
	held := newHeldStore(nil)
	// The home map's reads are served: its refresh is before the bind.
	held.pass = func(op, key string) bool {
		return strings.HasPrefix(key, edgesPrefix) || key == meshKeyKey || key == meshKeyNextKey
	}
	held.onCall = func(op, key string) {
		if e := edge.Load(); e == nil || !e.Serving() {
			fmt.Fprintf(os.Stderr, "TEST store call before serving: %s %s from %s\n", op, key, callers())
		}
	}
	wrapDeploymentStore = func(s release.Store) release.Store { held.inner = s; return held }
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		held.release()
	}()
	door := os.Getenv("CARLOS_TEST_DOOR")
	notIssuer := func() (context.Context, bool) { return context.Background(), false }
	RunWithActivatorReady([]string{"-http", "127.0.0.1:0", "-https", "127.0.0.1:0"}, nil, nil, func(e *Edge) {
		edge.Store(e)
		// The agent's ready hook arms the edge rules gate first; it reads
		// the local registry only (Fable M3).
		e.EnableEdgeRules(func(string, string) {})
		e.OnServing(func() { reportRefreshed(e, held, door) })
	}, WithBoxLabel("annie"), WithIssuerGate(notIssuer), WithEdgeDoorLookup(door, func() string { return doorTestAddr }))
	os.Exit(0)
}

// reportRefreshed says, once the store is released, when the home map (read
// before the bind), the cert mirror and the door (after its first key
// refresh) have all landed.
func reportRefreshed(e *Edge, held *heldStore, door string) {
	<-held.gate
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	deadline := time.Now().Add(30 * time.Second)
	for range tick.C {
		hm := e.homes.Load() != nil && e.homes.Load().snapshot().read
		_, cert := e.certs.Load().Cert(prebindLocal)
		_, err := os.Stat(door)
		if hm && cert && err == nil {
			fmt.Fprintln(os.Stderr, "TEST refreshed: home map, cert mirror, door keys")
			return
		}
		if time.Now().After(deadline) {
			fmt.Fprintf(os.Stderr, "TEST not refreshed: home map %v, cert mirror %v, door %v\n", hm, cert, err)
			return
		}
	}
}

// callers names the functions above the store call, for the failure line.
func callers() string {
	pc := make([]uintptr, 12)
	n := runtime.Callers(4, pc)
	frames := runtime.CallersFrames(pc[:n])
	var out []string
	for {
		f, more := frames.Next()
		out = append(out, filepath.Base(f.Function))
		if !more {
			break
		}
	}
	return strings.Join(out, " < ")
}
