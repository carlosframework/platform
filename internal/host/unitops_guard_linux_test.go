package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootstate"
)

// consoleGuardAt points the install path at a fresh opt directory and
// walks to the marker's directory with the trusted walk anchored there, so
// the real symlink, owner and mode checks run without root. Not parallel:
// it sets CARLOS_OPT_DIR and the walk variable.
func consoleGuardAt(t *testing.T) string {
	t.Helper()
	opt := t.TempDir()
	// t.TempDir honours the umask; the trust checks refuse a
	// group-writable anchor, so set the mode explicitly.
	if err := os.Chmod(opt, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CARLOS_OPT_DIR", opt)
	prior := openConsoleGuardDir
	openConsoleGuardDir = func(dir string) (*os.File, error) { return rootstate.OpenTrustedDirFrom(opt, dir) }
	t.Cleanup(func() { openConsoleGuardDir = prior })
	return opt
}

func writeConsoleGuardMarker(t *testing.T, opt string, body []byte) string {
	t.Helper()
	marker := filepath.Join(opt, "system", "guard", "console-ready.json")
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, body, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Dir(filepath.Dir(marker)), filepath.Dir(marker)} {
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(marker, 0o644); err != nil {
		t.Fatal(err)
	}
	return marker
}

func TestConsoleGuardHostRefusesUntrustedMarker(t *testing.T) {
	t.Run("absent", func(t *testing.T) {
		opt := consoleGuardAt(t)
		host, ok, unguarded, err := consoleGuardHost(opt)
		if err != nil || ok || host != "" || unguarded != "" {
			t.Fatalf("absent marker: %q %v %q %v", host, ok, unguarded, err)
		}
	})
	t.Run("names a host", func(t *testing.T) {
		opt := consoleGuardAt(t)
		writeConsoleGuardMarker(t, opt, []byte(release.LiveLink(opt, "b.example.com")))
		host, ok, unguarded, err := consoleGuardHost(opt)
		if err != nil || !ok || host != "b.example.com" || unguarded != "" {
			t.Fatalf("matching marker: %q %v %q %v", host, ok, unguarded, err)
		}
	})
	// A marker that names no valid host under <opt>/live is untrusted: the
	// install can't tell which host the guard serves, so it refuses.
	for name, body := range map[string]func(opt string) string{
		"outside the live dir": func(opt string) string { return filepath.Join(opt, "versions", "b.example.com") },
		"not a host":           func(opt string) string { return release.LiveLink(opt, "Not_A_Host") },
		"trailing newline":     func(opt string) string { return release.LiveLink(opt, "b.example.com") + "\n" },
		"empty":                func(string) string { return "" },
	} {
		t.Run(name, func(t *testing.T) {
			opt := consoleGuardAt(t)
			writeConsoleGuardMarker(t, opt, []byte(body(opt)))
			host, ok, unguarded, err := consoleGuardHost(opt)
			if err == nil || errors.Is(err, os.ErrNotExist) || unguarded != "" {
				t.Fatalf("marker %q read as %q ok=%v unguarded=%q err=%v; want a refusing error", body(opt), host, ok, unguarded, err)
			}
		})
	}
	t.Run("oversized", func(t *testing.T) {
		opt := consoleGuardAt(t)
		body := []byte(release.LiveLink(opt, "b.example.com"))
		body = append(body, make([]byte, rootstate.MaxRecord)...)
		writeConsoleGuardMarker(t, opt, body)
		host, ok, unguarded, err := consoleGuardHost(opt)
		if err == nil || errors.Is(err, os.ErrNotExist) || unguarded != "" {
			t.Fatalf("an oversized marker read as %q ok=%v unguarded=%q err=%v; want a refusing error", host, ok, unguarded, err)
		}
	})
	// A group-writable guard directory is part of the chain: see
	// TestConsoleGuardHostUntrustedChainIsUnguarded.
	for _, attack := range []string{"symlink", "group-writable", "hard link"} {
		t.Run(attack, func(t *testing.T) {
			opt := consoleGuardAt(t)
			body := []byte(release.LiveLink(opt, "a.example.com"))
			marker := writeConsoleGuardMarker(t, opt, body)
			switch attack {
			case "symlink":
				real := filepath.Join(opt, "real.json")
				if err := os.WriteFile(real, body, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(real, marker); err != nil {
					t.Fatal(err)
				}
			case "group-writable":
				if err := os.Chmod(marker, 0o664); err != nil {
					t.Fatal(err)
				}
			case "hard link":
				if err := os.Link(marker, filepath.Join(opt, "second-name")); err != nil {
					t.Fatal(err)
				}
			}
			host, ok, unguarded, err := consoleGuardHost(opt)
			if err == nil || errors.Is(err, os.ErrNotExist) || unguarded != "" {
				t.Fatalf("an untrusted marker read as %q ok=%v unguarded=%q err=%v; want a refusing error", host, ok, unguarded, err)
			}
		})
	}
}

// The install path applies the guard rule to the candidate file: a box
// whose console guard names a host keeps that host on console.service.
func TestInstallNamedUnitsKeepsTheConsoleGuard(t *testing.T) {
	const shopA = `{"host":"a.example.com","app":"shop","unit":"shop.service","addr":"127.0.0.1:1","health":{"path":"/"}}`
	const consoleA = `{"host":"a.example.com","app":"console","unit":"console.service","addr":"127.0.0.1:8090","health":{"path":"/healthz"}}`
	const shopB = `{"host":"b.example.com","app":"shop","unit":"shop-b.service","addr":"127.0.0.1:2","health":{"path":"/"}}`
	file := func(entries ...string) []byte {
		raw := `{"schema":1,"units":[`
		for i, e := range entries {
			if i > 0 {
				raw += ","
			}
			raw += e
		}
		return []byte(raw + `]}`)
	}
	refused := func(t *testing.T, dir, dst string, raw []byte) {
		t.Helper()
		if _, err := InstallNamedUnits(dir, dst, raw); err == nil {
			t.Fatal("install succeeded")
		}
		if _, err := os.Stat(dst); !os.IsNotExist(err) {
			t.Fatalf("dst exists after a refused install: %v", err)
		}
	}
	t.Run("guarded host as shop", func(t *testing.T) {
		opt := consoleGuardAt(t)
		writeConsoleGuardMarker(t, opt, []byte(release.LiveLink(opt, "a.example.com")))
		dir := t.TempDir()
		refused(t, dir, filepath.Join(dir, "named-units.json"), file(shopA, shopB))
	})
	t.Run("guarded host as console", func(t *testing.T) {
		opt := consoleGuardAt(t)
		writeConsoleGuardMarker(t, opt, []byte(release.LiveLink(opt, "a.example.com")))
		dir := t.TempDir()
		dst := filepath.Join(dir, "named-units.json")
		if _, err := InstallNamedUnits(dir, dst, file(consoleA, shopB)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("guarded host only in the current file", func(t *testing.T) {
		opt := consoleGuardAt(t)
		writeConsoleGuardMarker(t, opt, []byte(release.LiveLink(opt, "a.example.com")))
		dir := t.TempDir()
		dst := filepath.Join(dir, "named-units.json")
		if err := os.WriteFile(dst, file(consoleA), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := InstallNamedUnits(dir, dst, file(shopB)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("guarded host named by neither file", func(t *testing.T) {
		opt := consoleGuardAt(t)
		writeConsoleGuardMarker(t, opt, []byte(release.LiveLink(opt, "c.example.com")))
		dir := t.TempDir()
		dst := filepath.Join(dir, "named-units.json")
		if _, err := InstallNamedUnits(dir, dst, file(shopB)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("marker names no host", func(t *testing.T) {
		opt := consoleGuardAt(t)
		writeConsoleGuardMarker(t, opt, []byte(filepath.Join(opt, "elsewhere", "a.example.com")))
		dir := t.TempDir()
		refused(t, dir, filepath.Join(dir, "named-units.json"), file(shopB))
	})
	t.Run("untrusted marker", func(t *testing.T) {
		opt := consoleGuardAt(t)
		marker := writeConsoleGuardMarker(t, opt, []byte(release.LiveLink(opt, "a.example.com")))
		if err := os.Chmod(marker, 0o666); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		refused(t, dir, filepath.Join(dir, "named-units.json"), file(consoleA, shopB))
	})
}

// breakGuardChain makes one directory on the walk to the marker fail the
// trust checks the way a box agent's /opt/carlos does in production (a
// test can't chown, so a group-writable or others-unreadable mode stands
// in for the wrong owner: the walk refuses all three alike).
func breakGuardChain(t *testing.T, opt, where string) {
	t.Helper()
	dir, mode := opt, os.FileMode(0o775)
	switch where {
	case "opt group-writable":
	case "system group-writable":
		dir = filepath.Join(opt, "system")
	case "system unreadable by others":
		dir, mode = filepath.Join(opt, "system"), 0o750
	case "guard group-writable":
		dir = filepath.Join(opt, "system", "guard")
	default:
		t.Fatalf("unknown chain break %q", where)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
}

var guardChainBreaks = []string{"opt group-writable", "system group-writable", "system unreadable by others", "guard group-writable"}

// Paul's ruling of 2026-11-19: a box whose directory chain to the marker
// is not root-trusted can't hold a guard root honours (the release path
// reads the same chain with the same rules), so the install treats it as
// unguarded rather than refusing every declaration.
func TestConsoleGuardHostUntrustedChainIsUnguarded(t *testing.T) {
	for _, where := range guardChainBreaks {
		for _, marker := range []bool{false, true} {
			name := where + ", no marker"
			if marker {
				name = where + ", marker present"
			}
			t.Run(name, func(t *testing.T) {
				opt := consoleGuardAt(t)
				if marker {
					writeConsoleGuardMarker(t, opt, []byte(release.LiveLink(opt, "a.example.com")))
				}
				breakGuardChain(t, opt, where)
				host, ok, unguarded, err := consoleGuardHost(opt)
				if err != nil || ok || host != "" || unguarded != consoleGuardUntrustedChain {
					t.Fatalf("untrusted chain: %q ok=%v unguarded=%q err=%v; want unguarded", host, ok, unguarded, err)
				}
			})
		}
	}
	t.Run("trusted chain, no marker", func(t *testing.T) {
		opt := consoleGuardAt(t)
		if err := os.MkdirAll(filepath.Join(opt, "system", "guard"), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{filepath.Join(opt, "system"), filepath.Join(opt, "system", "guard")} {
			if err := os.Chmod(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		host, ok, unguarded, err := consoleGuardHost(opt)
		if err != nil || ok || host != "" || unguarded != "" {
			t.Fatalf("absent marker in a trusted guard dir: %q ok=%v unguarded=%q err=%v", host, ok, unguarded, err)
		}
	})
}

// On a box whose chain is untrusted the install goes ahead: the empty
// declaration dennis refused on 2026-11-19, and even a file the marker
// would refuse, since nothing on that box can honour the marker.
func TestInstallNamedUnitsUntrustedGuardChain(t *testing.T) {
	for _, raw := range []string{
		`{"schema":1,"units":[]}`,
		`{"schema":1,"units":[{"host":"a.example.com","app":"shop","unit":"shop.service","addr":"127.0.0.1:1","health":{"path":"/"}}]}`,
	} {
		t.Run(raw, func(t *testing.T) {
			opt := consoleGuardAt(t)
			writeConsoleGuardMarker(t, opt, []byte(release.LiveLink(opt, "a.example.com")))
			breakGuardChain(t, opt, "opt group-writable")
			dir := t.TempDir()
			dst := filepath.Join(dir, "named-units.json")
			unguarded, err := InstallNamedUnits(dir, dst, []byte(raw))
			if err != nil {
				t.Fatalf("install on an untrusted chain: %v", err)
			}
			if unguarded != consoleGuardUntrustedChain {
				t.Fatalf("unguarded = %q, want the untrusted-chain reason", unguarded)
			}
			if got, err := os.ReadFile(dst); err != nil || string(got) != raw {
				t.Fatalf("installed = %q, %v", got, err)
			}
		})
	}
}

// The fetch step with the production guard read on an untrusted chain:
// the empty declaration installs, and the record says why the guard was
// not applied.
func TestNamedUnitsFetchUntrustedGuardChainInstalls(t *testing.T) {
	opt := consoleGuardAt(t)
	breakGuardChain(t, opt, "system group-writable")
	x := newFetchFixture(t)
	x.store.raw = declFile()
	f := x.fetch()
	f.guardHost = func() (string, bool, string, error) { return consoleGuardHost(opt) }
	st := f.run(context.Background())
	wantOutcome(t, st, "installed")
	if st.Reason != consoleGuardUntrustedChain {
		t.Fatalf("Reason = %q, want the untrusted-chain reason", st.Reason)
	}
	if line := namedUnitsLogLine(st); !strings.Contains(line, consoleGuardUntrustedChain) {
		t.Fatalf("journal line %q does not say why the guard was not applied", line)
	}
	if got, err := os.ReadFile(x.dst); err != nil || string(got) != string(declFile()) {
		t.Fatalf("file = %q, %v", got, err)
	}
}
