package host

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootstate"
)

// consoleGuardAt points the install path at a fresh opt directory and
// reads the marker with the trusted opener anchored there, so the real
// symlink, owner and mode checks run without root. Not parallel: it sets
// CARLOS_OPT_DIR and the opener variable.
func consoleGuardAt(t *testing.T) string {
	t.Helper()
	opt := t.TempDir()
	// t.TempDir honours the umask; the trust checks refuse a
	// group-writable anchor, so set the mode explicitly.
	if err := os.Chmod(opt, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CARLOS_OPT_DIR", opt)
	prior := openConsoleGuardMarker
	openConsoleGuardMarker = func(path string) (*os.File, error) { return rootstate.OpenTrustedFileFrom(opt, path) }
	t.Cleanup(func() { openConsoleGuardMarker = prior })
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
		host, ok, err := consoleGuardHost(opt)
		if err != nil || ok || host != "" {
			t.Fatalf("absent marker: %q %v %v", host, ok, err)
		}
	})
	t.Run("names a host", func(t *testing.T) {
		opt := consoleGuardAt(t)
		writeConsoleGuardMarker(t, opt, []byte(release.LiveLink(opt, "b.example.com")))
		host, ok, err := consoleGuardHost(opt)
		if err != nil || !ok || host != "b.example.com" {
			t.Fatalf("matching marker: %q %v %v", host, ok, err)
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
			host, ok, err := consoleGuardHost(opt)
			if err == nil || errors.Is(err, os.ErrNotExist) {
				t.Fatalf("marker %q read as %q ok=%v err=%v; want a refusing error", body(opt), host, ok, err)
			}
		})
	}
	t.Run("oversized", func(t *testing.T) {
		opt := consoleGuardAt(t)
		body := []byte(release.LiveLink(opt, "b.example.com"))
		body = append(body, make([]byte, rootstate.MaxRecord)...)
		writeConsoleGuardMarker(t, opt, body)
		host, ok, err := consoleGuardHost(opt)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			t.Fatalf("an oversized marker read as %q ok=%v err=%v; want a refusing error", host, ok, err)
		}
	})
	for _, attack := range []string{"symlink", "group-writable", "hard link", "group-writable directory"} {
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
			case "group-writable directory":
				if err := os.Chmod(filepath.Dir(marker), 0o775); err != nil {
					t.Fatal(err)
				}
			}
			host, ok, err := consoleGuardHost(opt)
			if err == nil || errors.Is(err, os.ErrNotExist) {
				t.Fatalf("an untrusted marker read as %q ok=%v err=%v; want a refusing error", host, ok, err)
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
		if err := InstallNamedUnits(dir, dst, raw); err == nil {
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
		if err := InstallNamedUnits(dir, dst, file(consoleA, shopB)); err != nil {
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
		if err := InstallNamedUnits(dir, dst, file(shopB)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("guarded host named by neither file", func(t *testing.T) {
		opt := consoleGuardAt(t)
		writeConsoleGuardMarker(t, opt, []byte(release.LiveLink(opt, "c.example.com")))
		dir := t.TempDir()
		dst := filepath.Join(dir, "named-units.json")
		if err := InstallNamedUnits(dir, dst, file(shopB)); err != nil {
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
