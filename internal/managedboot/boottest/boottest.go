//go:build linux

// Package boottest runs a rendered managed cloud-init script for tests: in
// a scratch root prefix, with logging shims for the commands that change
// the machine and the real curl and python3 behind logging pass-throughs.
// Only tests import it.
package boottest

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Harness is one prepared run.
type Harness struct {
	Root   string // CARLOS_MANAGED_BOOT_ROOT
	Bin    string // shim directory, first on PATH
	Log    string // one line per shimmed call
	Script string
	Env    []string
	// Stderr is the last Run's standard error.
	Stderr string
}

// ServiceUID is what the id shim reports for the carlos user.
const ServiceUID = "64000"

// New writes script and the shims. owner, when nonempty, is passed as
// CARLOS_MANAGED_BOOT_OWNER; caBundle, when nonempty, as CURL_CA_BUNDLE.
func New(t testing.TB, script, owner, caBundle string) *Harness {
	t.Helper()
	dir := t.TempDir()
	h := &Harness{Root: filepath.Join(dir, "root"), Bin: filepath.Join(dir, "bin"), Log: filepath.Join(dir, "calls.log"), Script: filepath.Join(dir, "user-data")}
	for _, d := range []string{h.Root, h.Bin, filepath.Join(dir, "home"), filepath.Join(h.Root, "etc")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(h.Root, "etc/os-release"), []byte("PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nVERSION_CODENAME=trixie\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.Script, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	logLine := `printf '%s\n' "$(basename "$0") $*" | tr '\n' ' ' >>` + shQuote(h.Log) + `; echo >>` + shQuote(h.Log) + "\n"
	shims := map[string]string{
		"apt-get":   "exit 0\n",
		"nft":       "exit 0\n",
		"systemctl": "exit 0\n",
		"useradd":   "exit 0\n",
		"chown":     "exit 0\n",
		"sleep":     "exit 0\n",
		"id":        "[ \"$1\" = -u ] && echo " + ServiceUID + "\nexit 0\n",
		"timeout":   "shift\nexec \"$@\"\n",
	}
	for _, real := range []string{"curl", "python3"} {
		path, err := exec.LookPath(real)
		if err != nil {
			t.Fatalf("%s is required: %v", real, err)
		}
		shims[real] = "exec " + shQuote(path) + " \"$@\"\n"
	}
	for name, body := range shims {
		if err := os.WriteFile(filepath.Join(h.Bin, name), []byte("#!/bin/sh\n"+logLine+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.Env = []string{"PATH=" + h.Bin + ":/usr/bin:/bin", "HOME=" + filepath.Join(dir, "home"), "LANG=C", "CARLOS_MANAGED_BOOT_ROOT=" + h.Root}
	if owner != "" {
		h.Env = append(h.Env, "CARLOS_MANAGED_BOOT_OWNER="+owner)
	}
	if caBundle != "" {
		h.Env = append(h.Env, "CURL_CA_BUNDLE="+caBundle)
	}
	return h
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Run executes the script as cloud-init would, with /bin/sh, and returns
// its standard output and exit error.
func (h *Harness) Run(t testing.TB) (string, error) {
	t.Helper()
	cmd := exec.Command("/bin/sh", h.Script)
	cmd.Env = h.Env
	cmd.Dir = filepath.Dir(h.Script)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	h.Stderr = errOut.String()
	if err != nil {
		t.Logf("script stderr: %s", h.Stderr)
	}
	return out.String(), err
}

// Explain describes a failed run for a test failure: the breadcrumbs, the
// script's standard error and the last commands it called, so the step
// that failed is named without tracing the script.
func (h *Harness) Explain(t testing.TB, out string) string {
	t.Helper()
	calls := h.Calls(t)
	if len(calls) > 3 {
		calls = calls[len(calls)-3:]
	}
	for i, c := range calls {
		if len(c) > 160 {
			calls[i] = c[:60] + " ... " + c[len(c)-100:]
		}
	}
	return "breadcrumbs:\n" + out + "stderr:\n" + h.Stderr + "last calls:\n  " + strings.Join(calls, "\n  ")
}

// Calls is the shim log, one entry per call.
func (h *Harness) Calls(t testing.TB) []string {
	t.Helper()
	b, err := os.ReadFile(h.Log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// Path is p (absolute, as on the box) under the root prefix.
func (h *Harness) Path(p string) string { return filepath.Join(h.Root, p) }

// Heredoc returns the body of the heredoc opened by a line ending in
// "<<'"+name+"'" (or "<<"+name), without its delimiter lines.
func Heredoc(script, name string) string {
	lines := strings.Split(script, "\n")
	for i, line := range lines {
		if strings.HasSuffix(line, "<<'"+name+"'") || strings.HasSuffix(line, "<<"+name) {
			var body []string
			for _, l := range lines[i+1:] {
				if l == name {
					return strings.Join(body, "\n") + "\n"
				}
				body = append(body, l)
			}
		}
	}
	return ""
}
