//go:build linux

package main

// The carlos devbox CLI against the real registrar (ruling R3): each test
// serves devbox.Registrar.Handler() on a temp Unix socket with ConnContext,
// so the caller is known by its SO_PEERCRED uid exactly as in production.
// No edge runs: the CLI never talks to one. Socket paths are limited to 108
// bytes, so run these with a short TMPDIR (TMPDIR=/tmp/g).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/devbox"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/launchd"
	"github.com/carlosframework/platform/internal/registry"
)

const devboxTestDomain = "devbox.example.com"

type devboxHarness struct {
	sock  string
	r     *devbox.Registrar
	spool string
}

// newDevboxHarness serves a registrar on a fresh socket. users maps a uid to
// its username; a uid it does not name has no username.
func newDevboxHarness(t *testing.T, users map[uint32]string) *devboxHarness {
	t.Helper()
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	links, err := devbox.OpenLinks(filepath.Join(dir, "links.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := &devboxHarness{sock: filepath.Join(dir, "d.sock"), spool: filepath.Join(dir, "spool")}
	h.r = &devbox.Registrar{
		Reg:        reg,
		Links:      links,
		Domain:     devboxTestDomain,
		SpoolRoot:  h.spool,
		SpoolCap:   5 << 30,
		LookupUser: func(uid uint32) string { return users[uid] },
	}
	ln, err := net.Listen("unix", h.sock)
	if err != nil {
		t.Fatalf("listen %s: %v (run with a short TMPDIR)", h.sock, err)
	}
	srv := &http.Server{Handler: h.r.Handler(), ConnContext: devbox.ConnContext}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return h
}

// runDevboxCLI runs carlos devbox args against sock and returns what it
// printed and its exit code. mod, when set, adjusts the CLI before it runs.
func runDevboxCLI(t *testing.T, sock string, mod func(*devboxCLI), args ...string) (string, string, int) {
	t.Helper()
	var out, errb bytes.Buffer
	c := newDevboxCLI(&out, &errb)
	c.socket = sock
	if mod != nil {
		mod(c)
	}
	code := c.run(args)
	return out.String(), errb.String(), code
}

func me() uint32 { return uint32(os.Getuid()) }

func TestDevboxShareLivePrintsURL(t *testing.T) {
	h := newDevboxHarness(t, map[uint32]string{me(): "alice"})
	out, errOut, code := runDevboxCLI(t, h.sock, nil, "share", "--port", "8080", "shop")
	if code != 0 || out != "https://shop.devbox.example.com\n" || errOut != "" {
		t.Fatalf("share = %d, stdout %q, stderr %q", code, out, errOut)
	}
	k, ok := h.r.Links.Get("shop")
	if !ok || k.Kind != devbox.KindLive || k.Port != 8080 || k.OwnerUID != me() {
		t.Fatalf("link = %+v, %v", k, ok)
	}
	// The name may come first, as the spec writes it.
	out, errOut, code = runDevboxCLI(t, h.sock, nil, "share", "shop", "--port", "8081")
	if code != 0 || out != "https://shop.devbox.example.com\n" {
		t.Fatalf("share name-first = %d, stdout %q, stderr %q", code, out, errOut)
	}
	if k, _ := h.r.Links.Get("shop"); k.Port != 8081 {
		t.Fatalf("port = %d, want 8081", k.Port)
	}
}

func TestDevboxShareDefaultsToBranchName(t *testing.T) {
	h := newDevboxHarness(t, map[uint32]string{me(): "alice"})
	repo := t.TempDir()
	git := exec.Command("git", "init", "-q", "-b", "Feature/Shop", repo)
	git.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if b, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, b)
	}
	t.Chdir(repo)
	out, errOut, code := runDevboxCLI(t, h.sock, nil, "share", "--port", "8080")
	if code != 0 || out != "https://feature-shop.devbox.example.com\n" {
		t.Fatalf("share = %d, stdout %q, stderr %q", code, out, errOut)
	}
	if _, ok := h.r.Links.Get("feature-shop"); !ok {
		t.Fatal("no link called feature-shop")
	}
	out, errOut, code = runDevboxCLI(t, h.sock, nil, "unshare")
	if code != 0 || out != "removed https://feature-shop.devbox.example.com\n" {
		t.Fatalf("unshare = %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestDevboxShareNameRefusals(t *testing.T) {
	h := newDevboxHarness(t, nil)
	file := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(file, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		branch func() (string, error)
		args   []string
		want   string
	}{
		{"typed name", nil, []string{"share", "--port", "8080", "Shop"},
			"Shop is not a name a link can have. use 1 to 63 lower case letters, digits or hyphens, with no hyphen at the start or end\n"},
		{"branch with nothing in it", func() (string, error) { return "///", nil }, []string{"share", "--port", "8080"},
			"the branch /// has no letters or digits to make a name from. give a name: carlos devbox share <name>\n"},
		{"no branch", func() (string, error) { return "", errNoGitBranch }, []string{"share", "--port", "8080"},
			"no name given, and there is no git branch to take one from. give a name: carlos devbox share <name>\n"},
		{"bad port", nil, []string{"share", "--port", "70000", "shop"},
			"70000 is not a port. use a number from 1 to 65535. the link points at 127.0.0.1 on this machine\n"},
		{"port not a number", nil, []string{"share", "--port", "http", "shop"},
			"http is not a port. use a number from 1 to 65535. the link points at 127.0.0.1 on this machine\n"},
		{"neither", nil, []string{"share", "shop"},
			"give one of --port for a dev server, --socket for a socket or --dir for a folder\n"},
		{"both", nil, []string{"share", "--port", "8080", "--dir", ".", "shop"},
			"give one of --port for a dev server, --socket for a socket or --dir for a folder\n"},
		{"dir is a file", nil, []string{"share", "--dir", file, "shop"}, file + " is not a folder\n"},
		{"dir is missing", nil, []string{"share", "--dir", file + "-gone", "shop"}, file + "-gone is not a folder\n"},
		{"unknown command", nil, []string{"publish"},
			"unknown devbox command publish. use share, unshare or list\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mod := func(cli *devboxCLI) {
				if c.branch != nil {
					cli.branch = c.branch
				}
			}
			out, errOut, code := runDevboxCLI(t, h.sock, mod, c.args...)
			if code == 0 || out != "" || errOut != c.want {
				t.Fatalf("= %d, stdout %q, stderr %q; want stderr %q", code, out, errOut, c.want)
			}
		})
	}
	if n := len(h.r.Links.All()); n != 0 {
		t.Fatalf("%d links registered by refused shares", n)
	}
}

func TestDevboxShareDirPacksFolder(t *testing.T) {
	h := newDevboxHarness(t, map[uint32]string{me(): "alice"})
	site := t.TempDir()
	if err := os.MkdirAll(filepath.Join(site, "css"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(site, "index.html"), []byte("<h1>hello</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(site, "css", "site.css"), []byte("h1{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := runDevboxCLI(t, h.sock, nil, "share", "--dir", site, "docs")
	if code != 0 || out != "https://docs.devbox.example.com\n" {
		t.Fatalf("share = %d, stdout %q, stderr %q", code, out, errOut)
	}
	k, ok := h.r.Links.Get("docs")
	if !ok || k.Kind != devbox.KindFolder {
		t.Fatalf("link = %+v, %v", k, ok)
	}
	for name, want := range map[string]string{"index.html": "<h1>hello</h1>", "css/site.css": "h1{}"} {
		got, err := os.ReadFile(filepath.Join(h.spool, "docs", "current", filepath.FromSlash(name)))
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
}

func TestDevboxShareDirRefusesSymlink(t *testing.T) {
	h := newDevboxHarness(t, map[uint32]string{me(): "alice"})
	site := t.TempDir()
	if err := os.MkdirAll(filepath.Join(site, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(site, "index.html"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(site, "assets", "passwd")); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := runDevboxCLI(t, h.sock, nil, "share", "--dir", site, "docs")
	want := "assets/passwd is a symbolic link or a special file. only plain files and folders can be shared. remove it and try again\n"
	if code == 0 || out != "" || errOut != want {
		t.Fatalf("= %d, stdout %q, stderr %q; want %q", code, out, errOut, want)
	}
	if _, ok := h.r.Links.Get("docs"); ok {
		t.Fatal("a refused folder was registered")
	}
}

func TestDevboxUnreachableNamesSandbox(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "absent.sock")
	for _, args := range [][]string{{"share", "--port", "8080", "shop"}, {"unshare", "shop"}, {"list"}} {
		out, errOut, code := runDevboxCLI(t, sock, nil, args...)
		want := "could not reach the devbox service at " + sock + ". check that it is running, or tell whoever runs this devbox\n" +
			"if you are inside an agent sandbox, that is the likely cause: the sandbox blocks the socket. run this command outside the sandbox\n"
		if code == 0 || out != "" || errOut != want {
			t.Fatalf("%v = %d, stdout %q, stderr %q; want %q", args, code, out, errOut, want)
		}
	}
}

func TestDevboxSocketDefault(t *testing.T) {
	t.Setenv("CARLOS_DEVBOX_SOCKET", "")
	if got := newDevboxCLI(nil, nil).socket; got != "/run/carlos-devbox/devbox.sock" {
		t.Fatalf("socket = %q", got)
	}
	t.Setenv("CARLOS_DEVBOX_SOCKET", "/tmp/x.sock")
	if got := newDevboxCLI(nil, nil).socket; got != "/tmp/x.sock" {
		t.Fatalf("socket = %q", got)
	}
}

func TestDevboxListTable(t *testing.T) {
	h := newDevboxHarness(t, map[uint32]string{me(): "alice"})

	// An answering dev server, and a port nothing listens on.
	up, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	upPort := up.Addr().(*net.TCPAddr).Port
	gone, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	downPort := gone.Addr().(*net.TCPAddr).Port
	gone.Close()

	out, errOut, code := runDevboxCLI(t, h.sock, nil, "list")
	if code != 0 || out != "no links yet. publish one with: carlos devbox share --port <port> <name>\n" {
		t.Fatalf("empty list = %d, stdout %q, stderr %q", code, out, errOut)
	}

	site := t.TempDir()
	if err := os.WriteFile(filepath.Join(site, "index.html"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"share", "--port", fmt.Sprint(upPort), "api"},
		{"share", "--dir", site, "docs"},
		{"share", "--port", fmt.Sprint(downPort), "shop"},
	} {
		if _, errOut, code := runDevboxCLI(t, h.sock, nil, args...); code != 0 {
			t.Fatalf("%v = %d, %s", args, code, errOut)
		}
	}
	later := func(c *devboxCLI) { c.now = func() time.Time { return time.Now().Add(3*time.Hour + time.Minute) } }
	out, errOut, code = runDevboxCLI(t, h.sock, later, "list")
	if code != 0 {
		t.Fatalf("list = %d, stderr %q", code, errOut)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	want := [][]string{
		{"name", "owner", "kind", "target", "access", "age", "state"},
		{"api", "alice", "live", fmt.Sprintf("127.0.0.1:%d", upPort), "tailnet", "3h", "answering"},
		{"docs", "alice", "folder", "tailnet", "3h", "serving"}, // a folder's target is empty (ruling R10)
		{"shop", "alice", "live", fmt.Sprintf("127.0.0.1:%d", downPort), "tailnet", "3h", "not", "answering"},
	}
	if len(lines) != len(want) {
		t.Fatalf("list:\n%s", out)
	}
	stateCol := strings.Index(lines[0], "state")
	for i, l := range lines {
		if got := strings.Fields(l); strings.Join(got, "|") != strings.Join(want[i], "|") {
			t.Fatalf("line %d = %q, want fields %q\n%s", i, l, want[i], out)
		}
		// Columns line up: every row's last column starts under "state".
		last := want[i][len(want[i])-1]
		if i == 3 {
			last = "not answering"
		}
		if strings.Index(l, last) != stateCol {
			t.Fatalf("line %d: state at %d, header at %d\n%s", i, strings.Index(l, last), stateCol, out)
		}
	}
}

// A link whose owner's account is gone shows "account removed".
func TestDevboxListAccountRemoved(t *testing.T) {
	h := newDevboxHarness(t, nil)
	if _, errOut, code := runDevboxCLI(t, h.sock, nil, "share", "--port", "8080", "shop"); code != 0 {
		t.Fatalf("share = %d, %s", code, errOut)
	}
	out, errOut, code := runDevboxCLI(t, h.sock, nil, "list")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 2 || !strings.Contains(lines[1], "  account removed  ") {
		t.Fatalf("list = %d, stdout %q, stderr %q", code, out, errOut)
	}
}

// The owner column comes from the structured state: an empty owner is an
// account gone from the machine (DBX-C20), whatever its uid; any name the
// registrar sends is shown as it is.
func TestDevboxOwnerColumnFromStructuredState(t *testing.T) {
	for _, c := range []struct {
		e    devbox.ListEntry
		want string
	}{
		{devbox.ListEntry{Owner: "", OwnerUID: 1003}, devboxOwnerGone},
		{devbox.ListEntry{Owner: "", OwnerUID: 0}, devboxOwnerGone},
		{devbox.ListEntry{Owner: "ana", OwnerUID: 1001}, "ana"},
	} {
		if got := devboxOwner(c.e); got != c.want {
			t.Fatalf("devboxOwner(%+v) = %q, want %q", c.e, got, c.want)
		}
	}
}

// Someone else's name, through the real registrar: share is refused with
// the owner's name, and so is unshare.
func TestDevboxOthersLinkRefused(t *testing.T) {
	const bob = 4242
	h := newDevboxHarness(t, map[uint32]string{me(): "alice", bob: "bob"})
	now := time.Now().UTC()
	if err := h.r.Links.Put(devbox.Link{Name: "shop", OwnerName: "bob", OwnerUID: bob, Kind: devbox.KindLive, Port: 9000, Created: now, Updated: now}); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := runDevboxCLI(t, h.sock, nil, "share", "--port", "8080", "shop")
	if code == 0 || errOut != "shop is taken by bob. pick another name\n" {
		t.Fatalf("share = %d, stderr %q", code, errOut)
	}
	_, errOut, code = runDevboxCLI(t, h.sock, nil, "unshare", "shop")
	if code == 0 || errOut != "not your link. ask its owner, bob, to remove it\n" {
		t.Fatalf("unshare = %d, stderr %q", code, errOut)
	}
	_, errOut, code = runDevboxCLI(t, h.sock, nil, "unshare", "nothing")
	if code == 0 || errOut != "no link called nothing. see what exists with: carlos devbox list\n" {
		t.Fatalf("unshare unknown = %d, stderr %q", code, errOut)
	}
}

// Every registrar code renders through its deck row, and anything else
// through DBX-C35. A fake service answers each with a fixed refusal.
func TestDevboxRefusalsRenderFromDeck(t *testing.T) {
	var mu sync.Mutex
	var status int
	var body string
	sock := filepath.Join(t.TempDir(), "f.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	refusal := func(code, owner string) string {
		b, _ := json.Marshal(devbox.WireError{Code: code, Owner: owner})
		return string(b)
	}

	site := t.TempDir()
	if err := os.WriteFile(filepath.Join(site, "index.html"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	live := []string{"share", "--port", "8080", "shop"}
	cases := []struct {
		name   string
		status int
		body   string
		args   []string
		want   string
	}{
		{"owned", 409, refusal(devbox.CodeOwned, "bob"), live, "shop is taken by bob. pick another name"},
		{"owned, no owner", 409, refusal(devbox.CodeOwned, ""), live, "shop is already in use on this devbox. pick another name"},
		{"invalid name", 400, refusal(devbox.CodeInvalidName, ""), live,
			"shop is not a name a link can have. use 1 to 63 lower case letters, digits or hyphens, with no hyphen at the start or end"},
		{"bad port", 400, refusal(devbox.CodeBadPort, ""), live,
			"8080 is not a port. use a number from 1 to 65535. the link points at 127.0.0.1 on this machine"},
		{"folder too big", 413, refusal(devbox.CodeFolderTooBig, ""), []string{"share", "--dir", site, "docs"},
			site + " is over 200 MiB once packed. share a smaller folder"},
		{"spool full", 507, refusal(devbox.CodeSpoolFull, ""), []string{"share", "--dir", site, "docs"},
			"the devbox has no room for another folder. remove one you no longer need with carlos devbox unshare, or tell whoever runs this devbox"},
		{"not yours", 403, refusal(devbox.CodeNotYours, "bob"), []string{"unshare", "shop"}, "not your link. ask its owner, bob, to remove it"},
		{"unknown link", 404, refusal(devbox.CodeUnknownLink, ""), []string{"unshare", "shop"}, "no link called shop. see what exists with: carlos devbox list"},
		{"internal", 500, refusal(devbox.CodeInternal, ""), live, "the devbox service could not finish that. try again, or tell whoever runs this devbox"},
		{"bad request", 400, refusal(devbox.CodeBadRequest, ""), live,
			"the devbox service answered with something this carlos does not understand. update carlos and try again"},
		{"unknown code", 409, refusal("frobbed", ""), live,
			"the devbox service answered with something this carlos does not understand. update carlos and try again"},
		{"not json", 502, "<html>", []string{"list"},
			"the devbox service answered with something this carlos does not understand. update carlos and try again"},
		{"success not json", 200, "<html>", live,
			"the devbox service answered with something this carlos does not understand. update carlos and try again"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mu.Lock()
			status, body = c.status, c.body
			mu.Unlock()
			out, errOut, code := runDevboxCLI(t, sock, nil, c.args...)
			if code == 0 || out != "" || errOut != c.want+"\n" {
				t.Fatalf("= %d, stdout %q, stderr %q; want %q", code, out, errOut, c.want)
			}
		})
	}
}

// serve composes the edge and the registrar under one context: when either
// fails, the other is stopped and the error comes back.
func TestDevboxServeStopsBothOnError(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s.sock")
	edgeStopped := make(chan struct{})
	edgeFails := func(ctx context.Context) error { return fmt.Errorf("edge broke") }
	edgeWaits := func(ctx context.Context) error { <-ctx.Done(); close(edgeStopped); return nil }

	r := &devbox.Registrar{}
	err := serveDevboxParts(context.Background(), sock, r, edgeFails)
	if err == nil || !strings.Contains(err.Error(), "edge broke") {
		t.Fatalf("serve = %v, want the edge's error", err)
	}
	if _, err := os.Stat(sock); err == nil {
		t.Fatal("socket left behind after serve returned")
	}

	// A cancelled context (SIGTERM) stops both and returns cleanly; the
	// socket is mode 0666 while it serves.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveDevboxParts(ctx, sock, r, edgeWaits) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if fi, err := os.Stat(sock); err == nil {
			if fi.Mode().Perm() != 0o666 {
				t.Fatalf("socket mode = %v, want 0666", fi.Mode().Perm())
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("socket never appeared")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve after cancel = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not stop")
	}
	select {
	case <-edgeStopped:
	default:
		t.Fatal("the edge was not stopped")
	}
}

// ---- serve --env-file (macOS plan #488 Task 2) ------------------------------

// writeDevboxEnvFile writes body to a fresh file with mode perm.
func writeDevboxEnvFile(t *testing.T, body string, perm os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	// WriteFile's mode is cut by the umask; Chmod is not.
	if err := os.Chmod(p, perm); err != nil {
		t.Fatal(err)
	}
	return p
}

// A 0600 file owned by this user sets its variables, over any already in
// the environment, before serve reads its config.
func TestDevboxServeEnvFileLoads(t *testing.T) {
	for _, k := range []string{"DBX_TEST_A", "DBX_TEST_B", "DBX_TEST_C"} {
		t.Setenv(k, "") // restored after the test
	}
	t.Setenv("DBX_TEST_B", "from the environment")
	p := writeDevboxEnvFile(t, "# a comment\n\nDBX_TEST_A=one\n  DBX_TEST_B=two=2 # not a comment\r\n\t# indented comment\nDBX_TEST_C=\n", 0o600)
	if err := loadDevboxEnvFile(p, os.Geteuid()); err != nil {
		t.Fatalf("load = %v", err)
	}
	for k, want := range map[string]string{"DBX_TEST_A": "one", "DBX_TEST_B": "two=2 # not a comment", "DBX_TEST_C": ""} {
		if got := os.Getenv(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}

	// Through serve itself: the file's domain is what serve checks against
	// CARLOS_WILDCARD_DOMAINS, so the file was read before the config.
	for _, k := range []string{"CARLOS_DEVBOX_LISTEN", "CARLOS_DEVBOX_DOMAIN", "CARLOS_DATA_DIR", "CARLOS_WILDCARD_DOMAINS", "CARLOS_DEVBOX_LAUNCHD_SOCKET"} {
		t.Setenv(k, "")
	}
	t.Setenv("CARLOS_WILDCARD_DOMAINS", "other.example.com")
	data := filepath.Join(t.TempDir(), "data")
	p = writeDevboxEnvFile(t, "CARLOS_DEVBOX_LISTEN=127.0.0.1:8443\nCARLOS_DEVBOX_DOMAIN=from-file.example.com\nCARLOS_DATA_DIR="+data+"\n", 0o600)
	err := runDevboxServe([]string{"--env-file", p})
	if err == nil || !strings.Contains(err.Error(), "from-file.example.com is not in CARLOS_WILDCARD_DOMAINS") {
		t.Fatalf("serve = %v, want the file's domain refused", err)
	}
	if _, err := os.Stat(data); err == nil {
		t.Fatal("serve made the data dir before refusing its config")
	}
}

// Values are kept exactly as written after the first '=': trailing spaces
// and whitespace-only values survive. Only a CRLF file's \r is dropped, and
// blank and comment lines are told apart by their first non-space byte.
func TestDevboxServeEnvFileKeepsValues(t *testing.T) {
	for _, k := range []string{"DBX_TEST_A", "DBX_TEST_B", "DBX_TEST_C", "DBX_TEST_D", "DBX_TEST_E"} {
		t.Setenv(k, "")
	}
	body := "DBX_TEST_A=abc  \n" + // trailing spaces
		"DBX_TEST_B=   \n" + // whitespace only
		"DBX_TEST_C= lead\ttab\t\r\n" + // CRLF; the tab before it stays
		"   \t\r\n" + // a blank line, CRLF
		"  # a comment = with an equals sign\r\n" +
		"\tDBX_TEST_D=x # y\n" +
		"DBX_TEST_E=no newline at the end "
	p := writeDevboxEnvFile(t, body, 0o600)
	if err := loadDevboxEnvFile(p, os.Geteuid()); err != nil {
		t.Fatalf("load = %v", err)
	}
	for k, want := range map[string]string{
		"DBX_TEST_A": "abc  ",
		"DBX_TEST_B": "   ",
		"DBX_TEST_C": " lead\ttab\t",
		"DBX_TEST_D": "x # y",
		"DBX_TEST_E": "no newline at the end ",
	} {
		if got := os.Getenv(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}

// A FIFO, named directly or through a symlink, is refused at once: the
// open does not wait for a writer that never comes.
func TestDevboxServeEnvFileRefusesFIFO(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(fifo, link); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{fifo, link} {
		done := make(chan error, 1)
		go func() { done <- loadDevboxEnvFile(p, os.Geteuid()) }()
		select {
		case err := <-done:
			want := "could not read the environment file " + p + ". check that it exists and that this account can read it\n"
			if err == nil || !strings.HasPrefix(err.Error(), want) {
				t.Errorf("%s: load = %v, want %q then the system's words", p, err, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: load is still waiting on the FIFO", p)
		}
	}
}

// A symlink to a proper env file is followed: the checks are on the file
// it names.
func TestDevboxServeEnvFileFollowsSymlink(t *testing.T) {
	p := writeDevboxEnvFile(t, "DBX_TEST_A=one\n", 0o600)
	link := filepath.Join(t.TempDir(), "env")
	if err := os.Symlink(p, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DBX_TEST_A", "")
	if err := loadDevboxEnvFile(link, os.Geteuid()); err != nil || os.Getenv("DBX_TEST_A") != "one" {
		t.Fatalf("load via symlink = %v (DBX_TEST_A %q)", err, os.Getenv("DBX_TEST_A"))
	}
}

func TestDevboxServeEnvFileRefusesOpenMode(t *testing.T) {
	for _, perm := range []os.FileMode{0o640, 0o604, 0o620, 0o602, 0o601, 0o660} {
		p := writeDevboxEnvFile(t, "DBX_TEST_A=one\n", perm)
		t.Setenv("DBX_TEST_A", "")
		err := loadDevboxEnvFile(p, os.Geteuid())
		want := "other accounts can read or change the environment file " + p + ". make it private with: chmod 600 " + p
		if err == nil || err.Error() != want {
			t.Errorf("mode %o: load = %v, want %q", perm, err, want)
		}
		if os.Getenv("DBX_TEST_A") != "" {
			t.Errorf("mode %o: a refused file set its variables", perm)
		}
	}
	// 0400 is private too.
	if err := loadDevboxEnvFile(writeDevboxEnvFile(t, "DBX_TEST_A=one\n", 0o400), os.Geteuid()); err != nil {
		t.Errorf("mode 0400: load = %v", err)
	}
}

func TestDevboxServeEnvFileRefusesOtherOwner(t *testing.T) {
	p := writeDevboxEnvFile(t, "DBX_TEST_A=one\n", 0o600)
	t.Setenv("DBX_TEST_A", "")
	err := loadDevboxEnvFile(p, os.Geteuid()+1)
	want := "the environment file " + p + " belongs to another account. it must belong to the account the service runs as"
	if err == nil || err.Error() != want {
		t.Fatalf("load = %v, want %q", err, want)
	}
	if os.Getenv("DBX_TEST_A") != "" {
		t.Fatal("a refused file set its variables")
	}
}

func TestDevboxServeEnvFileRefusesUnreadable(t *testing.T) {
	p := filepath.Join(t.TempDir(), "missing")
	err := loadDevboxEnvFile(p, os.Geteuid())
	want := "could not read the environment file " + p + ". check that it exists and that this account can read it"
	if err == nil || !strings.HasPrefix(err.Error(), want+"\n") || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("load = %v, want %q then the system's words", err, want)
	}
}

func TestDevboxServeEnvFileRefusesBadLine(t *testing.T) {
	for _, tc := range []struct {
		body string
		line int
	}{
		{"DBX_TEST_A=one\nAKIASECRETWITHNOEQUALS\n", 2},
		{"=value\n", 1},
		{"# ok\nexport DBX_TEST_A=one\n", 2},
		{"DBX_TEST_A =one\n", 1},
		{"1DBX=one\n", 1},
		{"DBX-TEST=one\n", 1},
	} {
		p := writeDevboxEnvFile(t, tc.body, 0o600)
		t.Setenv("DBX_TEST_A", "")
		err := loadDevboxEnvFile(p, os.Geteuid())
		want := fmt.Sprintf("line %d of %s is not KEY=VALUE, where KEY is letters, digits and underscores and does not start with a digit. each line must be a setting, a comment starting with #, or blank", tc.line, p)
		if err == nil || err.Error() != want {
			t.Errorf("%q: load = %v, want %q", tc.body, err, want)
		}
		if strings.Contains(fmt.Sprint(err), "AKIA") || strings.Contains(fmt.Sprint(err), "value") {
			t.Errorf("%q: the refusal repeats the file's contents: %v", tc.body, err)
		}
		if os.Getenv("DBX_TEST_A") != "" {
			t.Errorf("%q: a refused file set its variables", tc.body)
		}
	}
}

func TestDevboxServeEnvFileRefusesDuplicate(t *testing.T) {
	p := writeDevboxEnvFile(t, "DBX_TEST_A=one\n# x\nDBX_TEST_B=b\nDBX_TEST_A=two\n", 0o600)
	t.Setenv("DBX_TEST_A", "")
	t.Setenv("DBX_TEST_B", "")
	err := loadDevboxEnvFile(p, os.Geteuid())
	want := "DBX_TEST_A is set twice in " + p + ", on lines 1 and 4. keep one"
	if err == nil || err.Error() != want {
		t.Fatalf("load = %v, want %q", err, want)
	}
	if os.Getenv("DBX_TEST_A") != "" || os.Getenv("DBX_TEST_B") != "" {
		t.Fatal("a refused file set its variables")
	}
}

func TestDevboxDefaultSocketPath(t *testing.T) {
	if got := devboxDefaultSocket("darwin"); got != "/usr/local/var/run/carlos-devbox/devbox.sock" {
		t.Errorf("darwin = %q", got)
	}
	if got := devboxDefaultSocket("linux"); got != "/run/carlos-devbox/devbox.sock" {
		t.Errorf("linux = %q", got)
	}
	t.Setenv("CARLOS_DEVBOX_SOCKET", "")
	if got := devboxSocketPath(); got != devboxDefaultSocket(runtime.GOOS) {
		t.Errorf("unset = %q", got)
	}
	t.Setenv("CARLOS_DEVBOX_SOCKET", " /tmp/x.sock ")
	if got := devboxSocketPath(); got != "/tmp/x.sock" {
		t.Errorf("override = %q", got)
	}
}

// ---- serve on launchd's socket (macOS plan #488 Task 3) ---------------------

// closeCounter is a listener that counts its Close calls.
type closeCounter struct {
	net.Listener
	closed int
}

func (c *closeCounter) Close() error { c.closed++; return nil }

func TestDevboxServeLaunchdRefusals(t *testing.T) {
	refused := func(err error) func(string) ([]net.Listener, error) {
		return func(string) ([]net.Listener, error) { return nil, err }
	}
	for _, c := range []struct {
		name string
		take func(string) ([]net.Listener, error)
		want string
	}{
		{"not macOS", refused(errors.ErrUnsupported),
			"CARLOS_DEVBOX_LAUNCHD_SOCKET is set, but only macOS hands over sockets this way. unset it, and the service binds CARLOS_DEVBOX_LISTEN itself"},
		{"not started by launchd", refused(fmt.Errorf("%w (%w)", launchd.ErrNotManaged, syscall.ESRCH)),
			"CARLOS_DEVBOX_LAUNCHD_SOCKET is set, but launchd did not start this process, so there is no socket to take. start the service with launchctl, or unset CARLOS_DEVBOX_LAUNCHD_SOCKET to run it by hand"},
		{"no such socket", refused(fmt.Errorf("%w: x", launchd.ErrNoSocket)),
			"launchd has no socket called Listeners for this service. the Sockets entry in the plist and CARLOS_DEVBOX_LAUNCHD_SOCKET must use the same name"},
		{"none handed over", refused(nil),
			"launchd has no socket called Listeners for this service. the Sockets entry in the plist and CARLOS_DEVBOX_LAUNCHD_SOCKET must use the same name"},
	} {
		ln, err := devboxLaunchdListener("Listeners", c.take)
		if ln != nil || err == nil || err.Error() != c.want {
			t.Errorf("%s: = %v, %v, want %q", c.name, ln, err, c.want)
		}
	}

	// Two sockets (an IPv4 and an IPv6 one): refused, and both closed.
	a, b := &closeCounter{}, &closeCounter{}
	ln, err := devboxLaunchdListener("Listeners", func(string) ([]net.Listener, error) { return []net.Listener{a, b}, nil })
	want := "launchd handed over 2 sockets called Listeners, and the service serves on exactly one. set SockFamily to IPv4 in the plist"
	if ln != nil || err == nil || err.Error() != want {
		t.Errorf("two sockets: = %v, %v, want %q", ln, err, want)
	}
	if a.closed != 1 || b.closed != 1 {
		t.Errorf("two sockets: closed %d and %d times, want once each", a.closed, b.closed)
	}

	// One socket is the listener.
	one := &closeCounter{}
	ln, err = devboxLaunchdListener("Listeners", func(name string) ([]net.Listener, error) {
		if name != "Listeners" {
			t.Errorf("asked launchd for %q", name)
		}
		return []net.Listener{one}, nil
	})
	if err != nil || ln != one || one.closed != 0 {
		t.Errorf("one socket: = %v, %v (closed %d)", ln, err, one.closed)
	}

	// The real thing, on Linux.
	if _, err := devboxLaunchdListener("Listeners", launchd.Listeners); err == nil || !strings.HasPrefix(err.Error(), "CARLOS_DEVBOX_LAUNCHD_SOCKET is set, but only macOS") {
		t.Errorf("launchd.Listeners on linux: %v", err)
	}
}

func TestDevboxServeListenerRefusals(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{&edge.DevboxListenerError{Addr: "0.0.0.0:443", Want: "100.64.0.10:443", Unspecified: true},
			"launchd's socket listens on every interface, 0.0.0.0:443. set SockNodeName in the plist to the tailnet address in CARLOS_DEVBOX_LISTEN"},
		{fmt.Errorf("wrapped: %w", &edge.DevboxListenerError{Addr: "100.64.0.11:443", Want: "100.64.0.10:443"}),
			"launchd's socket listens on 100.64.0.11:443, but CARLOS_DEVBOX_LISTEN is 100.64.0.10:443. make SockNodeName and SockServiceName in the plist match it"},
	} {
		if got := devboxListenerRefusal(c.err); got == nil || got.Error() != c.want {
			t.Errorf("%v: = %v, want %q", c.err, got, c.want)
		}
	}
	other := errors.New("edge broke")
	if got := devboxListenerRefusal(other); got != other {
		t.Errorf("another error = %v, want it unchanged", got)
	}
	if devboxListenerRefusal(nil) != nil {
		t.Error("nil became an error")
	}
}

// serve with CARLOS_DEVBOX_LAUNCHD_SOCKET set on Linux stops with the deck's
// words, before it makes anything.
func TestDevboxServeLaunchdSocketOnLinux(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	t.Setenv("CARLOS_DEVBOX_LISTEN", "127.0.0.1:8443")
	t.Setenv("CARLOS_DEVBOX_DOMAIN", "devbox.example.com")
	t.Setenv("CARLOS_WILDCARD_DOMAINS", "devbox.example.com")
	t.Setenv("CARLOS_DATA_DIR", data)
	t.Setenv("CARLOS_DEVBOX_LAUNCHD_SOCKET", "Listeners")
	err := runDevboxServe(nil)
	if err == nil || !strings.HasPrefix(err.Error(), "CARLOS_DEVBOX_LAUNCHD_SOCKET is set, but only macOS") {
		t.Fatalf("serve = %v", err)
	}
	if _, err := os.Stat(data); err == nil {
		t.Fatal("serve made the data dir before refusing")
	}
}
