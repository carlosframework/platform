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
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/devbox"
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
			"give either --port for a dev server or --dir for a folder, not both and not neither\n"},
		{"both", nil, []string{"share", "--port", "8080", "--dir", ".", "shop"},
			"give either --port for a dev server or --dir for a folder, not both and not neither\n"},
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
		{"name", "owner", "kind", "target", "age", "state"},
		{"api", "alice", "live", fmt.Sprintf("127.0.0.1:%d", upPort), "3h", "answering"},
		{"docs", "alice", "folder", "3h", "serving"}, // a folder's target is empty (ruling R10)
		{"shop", "alice", "live", fmt.Sprintf("127.0.0.1:%d", downPort), "3h", "not", "answering"},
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
