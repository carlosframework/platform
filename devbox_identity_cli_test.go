//go:build linux

package main

import (
	"net"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/devbox"
)

func devboxSocketTarget(t *testing.T, h *devboxHarness) string {
	t.Helper()
	dir := t.TempDir()
	h.r.SocketsDir = dir
	t.Setenv("CARLOS_DEVBOX_SOCKETS_DIR", dir)
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CARLOS_DEVBOX_SERVICE_USER", u.Username)
	path := filepath.Join(dir, "tool.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	t.Cleanup(func() { ln.Close(); <-done })
	return path
}

func TestDevboxShareSocketCLI(t *testing.T) {
	h := newDevboxHarness(t, map[uint32]string{me(): "alice"})
	path := devboxSocketTarget(t, h)
	out, errOut, code := runDevboxCLI(t, h.sock, nil, "share", "--socket", path, "shop")
	if code != 0 || out != "https://shop.devbox.example.com\n" || errOut != "" {
		t.Fatalf("share = %d, %q, %q", code, out, errOut)
	}
	k, ok := h.r.Links.Get("shop")
	if !ok || k.Kind != devbox.KindSocket || k.Socket != path || k.OwnerUID != me() {
		t.Fatalf("link = %+v, %v", k, ok)
	}
	out, errOut, code = runDevboxCLI(t, h.sock, nil, "list")
	if code != 0 || !strings.Contains(out, path) || !strings.Contains(out, "socket") || !strings.Contains(out, "answering") {
		t.Fatalf("list = %d, %q, %q", code, out, errOut)
	}
}

func TestDevboxShareAllowFlag(t *testing.T) {
	for _, kind := range []string{"port", "dir", "socket"} {
		t.Run(kind, func(t *testing.T) {
			h := newDevboxHarness(t, map[uint32]string{me(): "alice"})
			target := "8080"
			if kind == "dir" {
				target = t.TempDir()
				if err := os.WriteFile(filepath.Join(target, "index.html"), []byte("hi"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "socket" {
				target = devboxSocketTarget(t, h)
			}
			for _, want := range [][]string{{"alice@github", "bob+dev@example.com"}, {"carol@github"}, nil} {
				args := []string{"share", "shop", "--" + kind, target}
				if want != nil {
					raw := strings.Join(want, ",")
					if len(want) == 2 {
						raw = "Alice@GitHub,bob+dev@example.com,ALICE@GITHUB"
					}
					args = append(args, "--allow", raw)
				}
				out, errOut, code := runDevboxCLI(t, h.sock, nil, args...)
				if code != 0 {
					t.Fatalf("share = %d, %q, %q", code, out, errOut)
				}
				k, _ := h.r.Links.Get("shop")
				if !slices.Equal(k.Allow, want) {
					t.Fatalf("stored allow = %q, want %q", k.Allow, want)
				}
			}
		})
	}
}

func TestDevboxShareAllowMalformed(t *testing.T) {
	for _, bad := range []string{"", "bad login", "tab\tlogin", "é@github", strings.Repeat("a", devbox.MaxAllowLogin+1)} {
		t.Run(bad, func(t *testing.T) {
			out, errOut, code := runDevboxCLI(t, "/missing", nil, "share", "--port", "8080", "--allow", "alice@github,"+bad, "shop")
			if bad == "" {
				bad = `""`
			}
			want := bad + " is not a tailnet login. give logins such as alice@github, separated by commas, with no spaces\n"
			if code != 1 || out != "" || errOut != want {
				t.Fatalf("share = %d, %q, %q; want %q", code, out, errOut, want)
			}
		})
	}
}

func TestDevboxListAccessAndAllowed(t *testing.T) {
	h := newDevboxHarness(t, map[uint32]string{me(): "alice", me() + 1: "bob"})
	now := time.Now()
	for _, link := range []devbox.Link{
		{Name: "mine", OwnerUID: me(), Kind: devbox.KindLive, Port: 1, Allow: []string{"alice@github", "carol@github"}, Created: now, Updated: now},
		{Name: "other", OwnerUID: me() + 1, Kind: devbox.KindLive, Port: 1, Allow: []string{"bob@github"}, Created: now, Updated: now},
		{Name: "open", OwnerUID: me(), Kind: devbox.KindLive, Port: 1, Created: now, Updated: now},
	} {
		if err := h.r.Links.Put(link); err != nil {
			t.Fatal(err)
		}
	}
	for _, allowed := range []bool{false, true} {
		args := []string{"list"}
		if allowed {
			args = append(args, "--allowed")
		}
		out, errOut, code := runDevboxCLI(t, h.sock, nil, args...)
		if code != 0 {
			t.Fatalf("list = %d, %q, %q", code, out, errOut)
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if strings.Join(strings.Fields(lines[0]), " ") != "name owner kind target access age state" {
			t.Fatalf("header = %q", lines[0])
		}
		if strings.Contains(out, "bob@github") {
			t.Fatalf("other owner's list exposed: %q", out)
		}
		if allowed != strings.Contains(out, "private: alice@github,carol@github") {
			t.Fatalf("own allow list = %q", out)
		}
		if !allowed && strings.Contains(out, "@") {
			t.Fatalf("list exposed without --allowed: %q", out)
		}
		if !strings.Contains(lines[1], "private") || !strings.Contains(lines[2], "tailnet") || !strings.Contains(lines[3], "private") {
			t.Fatalf("access = %q", out)
		}
	}
}

func TestDevboxSocketRefusedOnDarwin(t *testing.T) {
	for _, args := range [][]string{
		{"share", "--socket", "/missing", "shop"},
		{"share", "--socket", "", "--port", "invalid", "--allow", "bad login", "Shop", "extra"},
	} {
		mod := func(c *devboxCLI) {
			c.goos = "darwin"
			c.serviceUID = func() (uint32, error) { t.Fatal("looked up service user"); return 0, nil }
			c.grantACL = func(*os.File, uint32) error { t.Fatal("wrote ACL"); return nil }
		}
		out, errOut, code := runDevboxCLI(t, "/missing", mod, args...)
		want := "--socket works on Linux devboxes only for now. on this devbox, use --port\n"
		if code != 1 || out != "" || errOut != want {
			t.Fatalf("share = %d, %q, %q", code, out, errOut)
		}
	}
}

func TestDevboxAllowRefusedOnDarwin(t *testing.T) {
	for _, args := range [][]string{
		{"share", "--port", "8080", "--allow", "alice@github", "shop"},
		{"share", "--dir", "/missing", "--allow", "", "shop"},
		{"share", "--allow", "bad login", "Shop", "extra"},
	} {
		out, errOut, code := runDevboxCLI(t, "/missing", func(c *devboxCLI) { c.goos = "darwin" }, args...)
		want := "--allow works on Linux devboxes only for now. on this devbox, every link is open to the tailnet\n"
		if code != 1 || out != "" || errOut != want {
			t.Fatalf("share = %d, %q, %q", code, out, errOut)
		}
	}
}

func TestDevboxSocketLocalRefusals(t *testing.T) {
	h := newDevboxHarness(t, nil)
	socket := devboxSocketTarget(t, h)
	dir := filepath.Dir(socket)
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("hi"), 0600); err != nil {
		t.Fatal(err)
	}
	symlink := filepath.Join(dir, "link")
	if err := os.Symlink(socket, symlink); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, path, want string
		other            bool
	}{
		{"outside", filepath.Join(filepath.Dir(dir), "other.sock"), "path", false},
		{"nested", filepath.Join(dir, "nested", "tool.sock"), "path", false},
		{"relative", "tool.sock", "path", false},
		{"directory", dir, "path", false},
		{"plain", plain, "socket", false},
		{"symlink", symlink, "socket", false},
		{"missing", filepath.Join(dir, "missing"), "socket", false},
		{"owner", socket, "owner", true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			mod := func(c *devboxCLI) {
				if tt.other {
					c.uid++
				}
				c.serviceUID = func() (uint32, error) { t.Fatal("looked up service user before local refusal"); return 0, nil }
				c.grantACL = func(*os.File, uint32) error { t.Fatal("wrote ACL before local refusal"); return nil }
			}
			want := tt.path + " is not directly inside " + dir + ". have your tool create its socket there, then share it"
			if tt.want == "socket" {
				want = tt.path + " is not a socket. give the path of the Unix socket your tool listens on"
			}
			if tt.want == "owner" {
				want = tt.path + " belongs to another account. you can only share a socket you created"
			}
			out, errOut, code := runDevboxCLI(t, h.sock, mod, "share", "--socket", tt.path, "shop")
			if code != 1 || out != "" || errOut != want+"\n" {
				t.Fatalf("share = %d, %q, %q; want %q", code, out, errOut, want)
			}
		})
	}
	if len(h.r.Links.All()) != 0 {
		t.Fatal("refused socket registered")
	}
}

func TestDevboxSocketSetupRefusals(t *testing.T) {
	h := newDevboxHarness(t, nil)
	path := devboxSocketTarget(t, h)
	t.Run("missing user", func(t *testing.T) {
		t.Setenv("CARLOS_DEVBOX_SERVICE_USER", "devbox-no-such-user-486")
		mod := func(c *devboxCLI) {
			c.grantACL = func(*os.File, uint32) error { t.Fatal("ACL written without user"); return nil }
		}
		out, errOut, code := runDevboxCLI(t, h.sock, mod, "share", "--socket", path, "shop")
		want := "this machine has no devbox service user called devbox-no-such-user-486. tell whoever runs this devbox\n"
		if code != 1 || out != "" || errOut != want {
			t.Fatalf("share = %d, %q, %q", code, out, errOut)
		}
	})
	t.Run("acl", func(t *testing.T) {
		mod := func(c *devboxCLI) {
			c.grantACL = func(got *os.File, uid uint32) error {
				if got.Name() != path || uid != me() {
					t.Fatalf("grant = %q, %d", got.Name(), uid)
				}
				return os.ErrPermission
			}
		}
		out, errOut, code := runDevboxCLI(t, h.sock, mod, "share", "--socket", path, "shop")
		want := "could not let the devbox service open " + path + ". check that the socket is yours, or tell whoever runs this devbox\n"
		if code != 1 || out != "" || errOut != want {
			t.Fatalf("share = %d, %q, %q", code, out, errOut)
		}
	})
	if len(h.r.Links.All()) != 0 {
		t.Fatal("refused socket registered")
	}
}

func TestDevboxSocketUnreachableCLI(t *testing.T) {
	h := newDevboxHarness(t, nil)
	dir := t.TempDir()
	h.r.SocketsDir = dir
	t.Setenv("CARLOS_DEVBOX_SOCKETS_DIR", dir)
	path := filepath.Join(dir, "gone.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ln.Close()
	mod := func(c *devboxCLI) { c.serviceUID = func() (uint32, error) { return me(), nil } }
	out, errOut, code := runDevboxCLI(t, h.sock, mod, "share", "--socket", path, "shop")
	want := "nothing is answering on " + path + ". start your tool, then share again\n"
	if code != 1 || out != "" || errOut != want {
		t.Fatalf("share = %d, %q, %q", code, out, errOut)
	}
	if len(h.r.Links.All()) != 0 {
		t.Fatal("unreachable socket registered")
	}
}

func TestDevboxIdentityRefusalRendering(t *testing.T) {
	t.Setenv("CARLOS_DEVBOX_SOCKETS_DIR", "")
	path := "/run/carlos-devbox/sockets/shop.sock"
	rc := refusalContext{path: path, allow: "alice@github"}
	for _, tt := range []struct{ code, want string }{
		{devbox.CodeSocketPath, path + " is not directly inside /run/carlos-devbox/sockets. have your tool create its socket there, then share it"},
		{devbox.CodeNotASocket, path + " is not a socket. give the path of the Unix socket your tool listens on"},
		{devbox.CodeSocketNotYours, path + " belongs to another account. you can only share a socket you created"},
		{devbox.CodeSocketUnreachable, "nothing is answering on " + path + ". start your tool, then share again"},
		{devbox.CodeSocketUnsupported, "--socket works on Linux devboxes only for now. on this devbox, use --port"},
		{devbox.CodeBadAllow, devboxNotUnderstood},
	} {
		t.Run(tt.code, func(t *testing.T) {
			if err := rc.render(devbox.WireError{Code: tt.code, SocketsDir: devbox.DefaultSocketsDir}); err == nil || err.Error() != tt.want {
				t.Fatalf("render = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestDevboxShareOneTarget(t *testing.T) {
	for _, flags := range [][]string{
		nil, {"--port", "8080", "--socket", "/missing"}, {"--dir", ".", "--socket", "/missing"},
		{"--port", "8080", "--dir", ".", "--socket", "/missing"},
	} {
		out, errOut, code := runDevboxCLI(t, "/missing", nil, append([]string{"share", "shop"}, flags...)...)
		if code != 1 || out != "" || errOut != "give one of --port for a dev server, --socket for a socket or --dir for a folder\n" {
			t.Fatalf("share = %d, %q, %q", code, out, errOut)
		}
	}
}

func TestDevboxShareAllowCap(t *testing.T) {
	raw := strings.Repeat("alice@github,", devbox.MaxAllowEntries) + "overflow@github"
	out, errOut, code := runDevboxCLI(t, "/missing", nil, "share", "shop", "--port", "8080", "--allow", raw)
	if code != 1 || out != "" || errOut != "overflow@github is not a tailnet login. give logins such as alice@github, separated by commas, with no spaces\n" {
		t.Fatalf("share = %d, %q, %q", code, out, errOut)
	}
}

func TestDevboxIdentityHelp(t *testing.T) {
	t.Setenv("CARLOS_DEVBOX_SOCKETS_DIR", "/example/sockets")
	for _, tt := range []struct {
		verb string
		want []string
	}{
		{"share", []string{
			"usage: carlos devbox share [--port <port>, --socket <path> or --dir <path>] [--allow <logins>] [<name>]",
			"a Unix socket your tool listens on, inside /example/sockets. share makes it private to you and the devbox service. if your tool restarts and makes a new socket, share again",
			"tailnet logins that may open the link, separated by commas, such as alice@github. anyone else sees a page saying the link is private. without --allow, everyone on the tailnet can open it. sharing again replaces the list",
		}},
		{"list", []string{"usage: carlos devbox list [--allowed]", "also show who can open your private links"}},
	} {
		_, errOut, code := runDevboxCLI(t, "/missing", nil, tt.verb, "--help")
		if code != 0 {
			t.Fatalf("help = %d, %q", code, errOut)
		}
		for _, want := range tt.want {
			if !strings.Contains(errOut, want) {
				t.Errorf("%s help missing %q: %q", tt.verb, want, errOut)
			}
		}
	}
}

func TestDevboxSocketACLPathSwap(t *testing.T) {
	h := newDevboxHarness(t, nil)
	path := devboxSocketTarget(t, h)
	target := filepath.Join(t.TempDir(), "private")
	if err := os.WriteFile(target, []byte("private data"), 0600); err != nil {
		t.Fatal(err)
	}
	moved := path + ".old"
	mod := func(c *devboxCLI) {
		c.grantACL = func(got *os.File, uid uint32) error {
			if err := os.Rename(path, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			return grantDevboxSocketACL(got, uid)
		}
	}
	out, errOut, code := runDevboxCLI(t, h.sock, mod, "share", "--socket", path, "shop")
	if code != 1 || out != "" || errOut != devboxNotASocket(path)+"\n" {
		t.Errorf("share = %d, %q, %q", code, out, errOut)
	}
	assertDevboxACLTargetUntouched(t, target)
	fi, err := os.Stat(moved)
	if err != nil || fi.Mode().Perm() != 0660 {
		t.Errorf("pinned socket mode = %v, %v; want 0660", fi, err)
	}
	if len(h.r.Links.All()) != 0 {
		t.Fatal("swapped socket registered")
	}
}

func TestDevboxSocketDirectoryMismatch(t *testing.T) {
	h := newDevboxHarness(t, nil)
	path := devboxSocketTarget(t, h)
	h.r.SocketsDir = t.TempDir()
	out, errOut, code := runDevboxCLI(t, h.sock, nil, "share", "--socket", path, "shop")
	want := devboxSocketPathRefusal(path, h.r.SocketsDir) + "\n"
	if code != 1 || out != "" || errOut != want {
		t.Fatalf("share = %d, %q, %q; want %q", code, out, errOut, want)
	}
}

func TestDevboxBadAllowRendering(t *testing.T) {
	for _, tt := range []struct{ raw, want string }{
		{"alice@github,bob@github", devboxNotUnderstood},
		{"alice@github,bad login", "bad login is not a tailnet login. give logins such as alice@github, separated by commas, with no spaces"},
		{"alice@github,", `"" is not a tailnet login. give logins such as alice@github, separated by commas, with no spaces`},
		{"", `"" is not a tailnet login. give logins such as alice@github, separated by commas, with no spaces`},
	} {
		rc := refusalContext{allow: tt.raw}
		if err := rc.render(devbox.WireError{Code: devbox.CodeBadAllow}); err == nil || err.Error() != tt.want {
			t.Errorf("render %q = %v, want %q", tt.raw, err, tt.want)
		}
	}
	out, errOut, code := runDevboxCLI(t, "/missing", nil, "share", "--port", "8080", "--allow", "", "shop")
	if code != 1 || out != "" || errOut != "\"\" is not a tailnet login. give logins such as alice@github, separated by commas, with no spaces\n" {
		t.Fatalf("empty allow = %d, %q, %q", code, out, errOut)
	}
}

func TestDevboxSocketPathWithoutRegistrarDirectory(t *testing.T) {
	rc := refusalContext{path: "/example/tool.sock"}
	if err := rc.render(devbox.WireError{Code: devbox.CodeSocketPath}); err == nil || err.Error() != devboxNotUnderstood {
		t.Fatalf("old registrar path refusal = %v", err)
	}
}
