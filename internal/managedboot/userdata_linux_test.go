package managedboot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/managedboot/boottest"
)

// helperWrapper runs an extracted script snippet under python3 -I with
// optional patches: "noexec" makes statvfs report a noexec mount, "owner"
// stops at the first filesystem call and prints the expected owner and
// work path the snippet computed.
const helperWrapper = `import os, sys, types
src, mode, args = open(sys.argv[1]).read(), sys.argv[2], sys.argv[3:]
if mode == 'noexec':
    real = os.statvfs
    os.statvfs = lambda p: types.SimpleNamespace(f_flag=real(p).f_flag | os.ST_NOEXEC)
if mode == 'owner':
    def stop(*a, **k):
        raise RuntimeError('stop')
    os.open = os.lstat = os.mkdir = os.statvfs = stop
sys.argv = ['snippet'] + args
g = {'__name__': '__main__'}
try:
    exec(compile(src, 'snippet', 'exec'), g)
except RuntimeError:
    if mode != 'owner':
        raise
if mode == 'owner':
    print(g['O'], g['W'])
`

type helperRun struct {
	t       *testing.T
	dir     string
	helper  string
	wrapper string
}

func newHelperRun(t *testing.T, script, name string) *helperRun {
	t.Helper()
	dir := t.TempDir()
	h := &helperRun{t: t, dir: dir, helper: filepath.Join(dir, "snippet.py"), wrapper: filepath.Join(dir, "wrap.py")}
	body := boottest.Heredoc(script, name)
	if body == "" {
		t.Fatalf("no %s heredoc", name)
	}
	if err := os.WriteFile(h.helper, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.wrapper, []byte(helperWrapper), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *helperRun) run(mode string, env []string, args ...string) (string, error) {
	cmd := exec.Command("python3", append([]string{"-I", h.wrapper, h.helper, mode}, args...)...)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin", "LANG=C"}, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestManagedCloudInitVerifyHelper(t *testing.T) {
	script, err := RenderUserData(goldenInput())
	if err != nil {
		t.Fatal(err)
	}
	h := newHelperRun(t, script, "PYVERIFY")
	owner := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	seed := []byte("#!/bin/false\nseed bytes\n")
	digest := sha256.Sum256(seed)

	// setup builds a fresh root with an exact seed and returns its paths.
	setup := func(t *testing.T) (root, work string) {
		root = filepath.Join(t.TempDir(), "root")
		work = filepath.Join(root, "var/lib/carlos-managed-boot")
		if err := os.MkdirAll(work, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(work, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, "seed.sha256"), []byte(hex.EncodeToString(digest[:])), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, "seed"), seed, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(work, "seed"), 0o700); err != nil {
			t.Fatal(err)
		}
		return root, work
	}
	env := func(root, owner string) []string {
		return []string{"CARLOS_MANAGED_BOOT_ROOT=" + root, "CARLOS_MANAGED_BOOT_OWNER=" + owner}
	}

	root, _ := setup(t)
	if out, err := h.run("plain", env(root, owner), "seed"); err != nil {
		t.Fatalf("exact bytes refused: %v %s", err, out)
	}

	cases := []struct {
		name, want string
		owner      string
		mode       string
		arg        string
		edit       func(t *testing.T, work string)
	}{
		{name: "wrong owner", want: "managed_boot_directory", owner: fmt.Sprintf("%d:%d", os.Getuid()+1, os.Getgid())},
		{name: "wrong group", want: "managed_boot_directory", owner: fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()+1)},
		{name: "directory mode", want: "managed_boot_directory", edit: func(t *testing.T, w string) { must(t, os.Chmod(w, 0o750)) }},
		{name: "noexec", want: "managed_boot_noexec", mode: "noexec"},
		{name: "symlink", want: "managed_boot_file", edit: func(t *testing.T, w string) {
			must(t, os.Rename(filepath.Join(w, "seed"), filepath.Join(w, "real")))
			must(t, os.Symlink("real", filepath.Join(w, "seed")))
		}},
		{name: "hardlink", want: "managed_boot_file", edit: func(t *testing.T, w string) {
			must(t, os.Link(filepath.Join(w, "seed"), filepath.Join(w, "seed.copy")))
		}},
		{name: "fifo", want: "managed_boot_file", edit: func(t *testing.T, w string) {
			must(t, os.Remove(filepath.Join(w, "seed")))
			must(t, syscall.Mkfifo(filepath.Join(w, "seed"), 0o700))
		}},
		{name: "directory seed", want: "managed_boot_file", edit: func(t *testing.T, w string) {
			must(t, os.Remove(filepath.Join(w, "seed")))
			must(t, os.Mkdir(filepath.Join(w, "seed"), 0o700))
		}},
		{name: "seed mode", want: "managed_boot_file", edit: func(t *testing.T, w string) { must(t, os.Chmod(filepath.Join(w, "seed"), 0o755)) }},
		{name: "digest mode", want: "managed_boot_file", edit: func(t *testing.T, w string) { must(t, os.Chmod(filepath.Join(w, "seed.sha256"), 0o644)) }},
		{name: "digest symlink", want: "managed_boot_file", edit: func(t *testing.T, w string) {
			must(t, os.Rename(filepath.Join(w, "seed.sha256"), filepath.Join(w, "d")))
			must(t, os.Symlink("d", filepath.Join(w, "seed.sha256")))
		}},
		{name: "malformed digest", want: "managed_boot_digest", edit: func(t *testing.T, w string) { writeDigest(t, w, "xyz") }},
		{name: "uppercase digest", want: "managed_boot_digest", edit: func(t *testing.T, w string) { writeDigest(t, w, strings.ToUpper(hex.EncodeToString(digest[:]))) }},
		{name: "digest newline", want: "managed_boot_digest", edit: func(t *testing.T, w string) { writeDigest(t, w, hex.EncodeToString(digest[:])+"\n") }},
		{name: "one byte", want: "managed_boot_digest", edit: func(t *testing.T, w string) {
			b := append([]byte(nil), seed...)
			b[3] ^= 1
			must(t, os.WriteFile(filepath.Join(w, "seed"), b, 0o700))
		}},
		{name: "missing seed", want: "managed_boot_file", edit: func(t *testing.T, w string) { must(t, os.Remove(filepath.Join(w, "seed"))) }},
		{name: "usage", want: "managed_boot_usage", arg: "../seed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root, work := setup(t)
			if c.edit != nil {
				c.edit(t, work)
			}
			o, mode, arg := owner, "plain", "seed"
			if c.owner != "" {
				o = c.owner
			}
			if c.mode != "" {
				mode = c.mode
			}
			if c.arg != "" {
				arg = c.arg
			}
			out, err := h.run(mode, env(root, o), arg)
			if err == nil || !strings.Contains(out, c.want) {
				t.Fatalf("want refusal %s, got %v %q", c.want, err, out)
			}
		})
	}

	// Hook safety: with no root prefix the owner variable is ignored, for
	// the helper and for the directory walk alike.
	for name, want := range map[string]string{"PYVERIFY": "(0, 0) /var/lib/carlos-managed-boot", "PYDIR": "(0, 0) var/lib/carlos-managed-boot"} {
		s := newHelperRun(t, script, name)
		out, err := s.run("owner", []string{"CARLOS_MANAGED_BOOT_OWNER=" + owner}, "seed")
		if err != nil || strings.TrimSpace(out) != want {
			t.Fatalf("%s without a root prefix: %v %q", name, err, out)
		}
		out, err = s.run("owner", []string{"CARLOS_MANAGED_BOOT_ROOT=/x", "CARLOS_MANAGED_BOOT_OWNER=" + owner}, "seed")
		if err != nil || !strings.HasPrefix(strings.TrimSpace(out), fmt.Sprintf("(%d, %d) ", os.Getuid(), os.Getgid())) {
			t.Fatalf("%s with a root prefix: %v %q", name, err, out)
		}
	}
}

func writeDigest(t *testing.T, work, s string) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(work, "seed.sha256"), []byte(s), 0o600))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// TestManagedCloudInitFetchWindow: a seed fetch whose window has closed
// (the token's expiry has passed) makes no request and fails naming that
// step on standard error; an open window fetches once.
func TestManagedCloudInitFetchWindow(t *testing.T) {
	seed := []byte("#!/bin/false\nwindow seed\n")
	digest := sha256.Sum256(seed)
	for _, open := range []bool{false, true} {
		var requests atomic.Int32
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			_, _ = io.Copy(io.Discard, r.Body)
			_, _ = w.Write(seed)
		}))
		ca := filepath.Join(t.TempDir(), "ca.pem")
		must(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o644))
		in := goldenInput()
		in.Expires = time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
		if open {
			in.Expires = time.Now().Add(30 * time.Minute).UTC().Truncate(time.Second)
		}
		in.Frozen.ConsoleOrigin = srv.URL
		in.Frozen.SeedSHA256 = hex.EncodeToString(digest[:])
		script, err := RenderUserData(in)
		must(t, err)
		h := boottest.New(t, script, fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), ca)
		out, err := h.Run(t)
		srv.Close()
		if open {
			if err != nil || out != Breadcrumb(CodeSeedVerified)+"\n" || requests.Load() != 1 {
				t.Fatalf("open window: %v %d\n%s", err, requests.Load(), h.Explain(t, out))
			}
			continue
		}
		if err == nil || out != Breadcrumb(CodeBootstrapFailed)+"\n" || requests.Load() != 0 || h.Stderr != "managed boot: seed fetch window closed\n" {
			t.Fatalf("closed window: %v %d\n%s", err, requests.Load(), h.Explain(t, out))
		}
	}
}
