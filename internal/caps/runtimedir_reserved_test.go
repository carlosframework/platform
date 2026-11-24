package caps

import (
	"os"
	"path/filepath"
	"testing"
)

// TestCarlosRuntimeDirPrefixIsReserved: the platform owns every /run
// directory whose name starts carlos- (Paul, 2026-11-24; the hub console
// spec §4a). An app holding /run/carlos-console could bind the console's
// fleet socket while the console is down and receive fleet bearer tokens,
// so ValidCapabilities refuses the whole prefix, and RenderService with
// it. A name that only starts "carlos" without the hyphen is an app's.
func TestCarlosRuntimeDirPrefixIsReserved(t *testing.T) {
	for _, name := range []string{"carlos-console", "carlos-runsc", "carlos-x", "carlos-devbox"} {
		if !ReservedRuntimeDir(name) {
			t.Errorf("ReservedRuntimeDir(%q) = false", name)
		}
		s := &Set{V: 1, RuntimeDir: name}
		if err := ValidCapabilities("keymail", s); err == nil {
			t.Errorf("ValidCapabilities accepted runtime_dir %q", name)
		}
		if out, err := RenderService("keymail", s, Grants{}); err == nil {
			t.Errorf("RenderService rendered runtime_dir %q:\n%s", name, out)
		}
	}
	for _, name := range []string{"carlosx", "keymail", "console"} {
		if ReservedRuntimeDir(name) {
			t.Errorf("ReservedRuntimeDir(%q) = true", name)
		}
		if err := ValidCapabilities("keymail", &Set{V: 1, RuntimeDir: name}); err != nil {
			t.Errorf("runtime_dir %q refused: %v", name, err)
		}
	}
	// The existing reservations still hold through the one function.
	for _, name := range []string{"carlos", "systemd", "systemd-foo", "shm"} {
		if !ReservedRuntimeDir(name) {
			t.Errorf("ReservedRuntimeDir(%q) = false", name)
		}
	}
}

// TestConvergeRefusesAReservedRuntimeDir: a staged manifest naming a
// carlos- directory writes nothing at converge, through the same gate.
func TestConvergeRefusesAReservedRuntimeDir(t *testing.T) {
	o, f, _, _ := testOps(t)
	var s Set
	if err := s.UnmarshalJSON([]byte(`{"v":1,"command":"serve","runtime_dir":"carlos-console"}`)); err != nil {
		t.Fatal(err)
	}
	p := Plan{Host: "claim.example.com", App: "claim", Set: &s}
	if _, err := Converge(o, p); err == nil {
		t.Fatal("converge accepted runtime_dir carlos-console")
	}
	if len(f.calls) != 0 {
		t.Fatalf("systemctl calls on a refusal: %v", f.calls)
	}
	svcPath, _ := DropInPaths(o.EtcDir, p.Host)
	mustNotExist(t, svcPath)
}

// TestRuntimeDirClaimant: root's console step asks whether any capability
// drop-in on the box claims a directory, including one installed before the
// prefix was reserved. An unreadable systemd directory cannot show the name
// is free, so it answers claimed.
func TestRuntimeDirClaimant(t *testing.T) {
	etc := t.TempDir()
	if host, ok := RuntimeDirClaimant(etc, "carlos-console"); ok {
		t.Fatalf("empty etc: claimed by %q", host)
	}
	svcPath, _ := DropInPaths(etc, "old.example.com")
	if err := os.MkdirAll(filepath.Dir(svcPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(svcPath, []byte("[Service]\nRuntimeDirectory=carlos-console\nRuntimeDirectoryMode=0700\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if host, ok := RuntimeDirClaimant(etc, "carlos-console"); !ok || host != "old.example.com" {
		t.Fatalf("pre-existing claim: %q %v", host, ok)
	}
	// A trailing space, a CR, or a list still claim it (whole-branch review P3).
	for i, line := range []string{"RuntimeDirectory=carlos-console \n", "RuntimeDirectory=carlos-console\r\n", "RuntimeDirectory=keymail carlos-console\n"} {
		etc3 := t.TempDir()
		p, _ := DropInPaths(etc3, "odd.example.com")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("[Service]\n"+line), 0o644); err != nil {
			t.Fatal(err)
		}
		if host, ok := RuntimeDirClaimant(etc3, "carlos-console"); !ok || host != "odd.example.com" {
			t.Errorf("form %d: %q %v", i, host, ok)
		}
	}
	if host, ok := RuntimeDirClaimant(etc, "keymail"); ok {
		t.Fatalf("keymail: claimed by %q", host)
	}
	if host, ok := RuntimeDirClaimant(filepath.Join(etc, "missing"), "carlos-console"); !ok || host == "" {
		t.Fatalf("unreadable etc: %q %v, want claimed", host, ok)
	}
	// A readable directory holding a drop-in that cannot be read (here a
	// directory where the file should be, unreadable even to root): the
	// claim it might hold is unknown, so claimed.
	etc2 := t.TempDir()
	bad, _ := DropInPaths(etc2, "broken.example.com")
	if err := os.MkdirAll(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	if host, ok := RuntimeDirClaimant(etc2, "carlos-console"); !ok || host != "?" {
		t.Fatalf("unreadable drop-in: %q %v, want claimed by ?", host, ok)
	}
}
