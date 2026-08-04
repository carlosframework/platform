package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeConfig plants a .carlos/config under dir, the way a checked-in
// project file or `carlos auth default` would.
func writeConfig(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, ".carlos", "config")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadConfigFile(t *testing.T) {
	useTempCredentials(t)
	dir := t.TempDir()

	// Missing file: no default at this level, not an error.
	if c, err := loadConfigFile(filepath.Join(dir, ".carlos", "config")); err != nil || c != "" {
		t.Fatalf("missing config = %q, %v; want empty, nil", c, err)
	}

	// A well-formed file: the console comes back normalized.
	p := writeConfig(t, dir, `{"console": "https://tito.example/"}`+"\n")
	if c, err := loadConfigFile(p); err != nil || c != "https://tito.example" {
		t.Fatalf("loadConfigFile = %q, %v; want the normalized console", c, err)
	}

	// Unknown fields are ignored (additive evolution), and a file WITHOUT
	// a console field is "no default at this level", not an error.
	os.WriteFile(p, []byte(`{"future": true}`), 0o644)
	if c, err := loadConfigFile(p); err != nil || c != "" {
		t.Fatalf("config without console = %q, %v; want empty, nil", c, err)
	}

	// Malformed JSON is an error naming the file — silently skipping a
	// typo'd config would ship to the wrong console.
	os.WriteFile(p, []byte(`{`), 0o644)
	if _, err := loadConfigFile(p); err == nil || !strings.Contains(err.Error(), p) {
		t.Fatalf("malformed config = %v, want an error naming %s", err, p)
	}

	// A console normalizeConsole rejects is an error too, same reasoning.
	os.WriteFile(p, []byte(`{"console": "ftp://nope"}`), 0o644)
	if _, err := loadConfigFile(p); err == nil || !strings.Contains(err.Error(), p) {
		t.Fatalf("bad-URL config = %v, want an error naming %s", err, p)
	}
}

func TestConfigDefaultWalk(t *testing.T) {
	useTempCredentials(t)
	home := os.Getenv("HOME")

	// Nothing anywhere: no default, no error.
	if c, src, err := configDefault(); err != nil || c != "" || src != "" {
		t.Fatalf("bare configDefault = %q %q %v, want empty", c, src, err)
	}

	// Only the global: the global wins, and the source names the file.
	globalPath := writeConfig(t, home, `{"console": "https://global.example"}`)
	c, src, err := configDefault()
	if err != nil || c != "https://global.example" || src != globalPath {
		t.Fatalf("global-only = %q %q %v", c, src, err)
	}

	// A project config anywhere up the cwd walk beats the global, and the
	// NEAREST project config beats a farther one.
	root := t.TempDir()
	writeConfig(t, root, `{"console": "https://outer.example"}`)
	nested := filepath.Join(root, "cmd", "deep")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(nested)
	if c, _, err = configDefault(); err != nil || c != "https://outer.example" {
		t.Fatalf("walk from nested = %q %v, want the ancestor's config", c, err)
	}
	nearest := writeConfig(t, nested, `{"console": "https://inner.example"}`)
	if c, src, err = configDefault(); err != nil || c != "https://inner.example" || src != nearest {
		t.Fatalf("nearest = %q %q %v", c, src, err)
	}

	// A level whose config has no console does not stop the walk.
	os.WriteFile(nearest, []byte(`{"future": true}`), 0o644)
	if c, _, err = configDefault(); err != nil || c != "https://outer.example" {
		t.Fatalf("empty-console level = %q %v, want the walk to continue", c, err)
	}

	// A malformed config mid-walk is an error, not a skip.
	os.WriteFile(nearest, []byte(`not json`), 0o644)
	if _, _, err = configDefault(); err == nil {
		t.Fatal("malformed project config must be an error, not a skip")
	}
}

func TestSaveConfigFile(t *testing.T) {
	useTempCredentials(t)
	dir := t.TempDir()
	path := filepath.Join(dir, ".carlos", "config")

	// The URL is validated and normalized on WRITE, so a bad default is
	// caught when set, not at first use.
	if err := saveConfigFile(path, "ftp://nope", 0o755); err == nil {
		t.Fatal("saving an invalid console must fail")
	}
	if err := saveConfigFile(path, "https://tito.example/", 0o755); err != nil {
		t.Fatal(err)
	}
	if c, err := loadConfigFile(path); err != nil || c != "https://tito.example" {
		t.Fatalf("round-trip = %q, %v", c, err)
	}
	// Not a secret: world-readable is fine and expected in a repo.
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Fatalf("config mode = %v, want 0644", fi.Mode().Perm())
	}
}
