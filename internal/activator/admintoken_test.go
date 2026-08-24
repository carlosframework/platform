package activator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureAdminTokenMintsOnce(t *testing.T) {
	p := filepath.Join(t.TempDir(), "h.env")
	if err := EnsureAdminToken(p); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o", st.Mode().Perm())
	}
	env, _ := readEnvFile(p)
	tok := env["CARLOS_ADMIN_TOKEN"]
	if len(tok) != 64 {
		t.Fatalf("token = %q", tok)
	}
	if err := EnsureAdminToken(p); err != nil {
		t.Fatal(err)
	}
	env, _ = readEnvFile(p)
	if env["CARLOS_ADMIN_TOKEN"] != tok {
		t.Fatal("token rotated on second call")
	}
}

func TestEnsureAdminTokenPreservesOtherVars(t *testing.T) {
	p := filepath.Join(t.TempDir(), "h.env")
	os.WriteFile(p, []byte("DATABASE_URL=sqlite\n# comment\n"), 0o600)
	if err := EnsureAdminToken(p); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(p)
	if !strings.HasPrefix(string(raw), "DATABASE_URL=sqlite\n# comment\n") || !strings.Contains(string(raw), "CARLOS_ADMIN_TOKEN=") {
		t.Fatalf("file = %q", raw)
	}
	env, _ := readEnvFile(p)
	if env["DATABASE_URL"] != "sqlite" {
		t.Fatal("other var lost")
	}
}

// A looser-mode file that already exists is tightened by the mint: O_CREATE's
// 0600 only ever applied to a file created here, and a 0644 file now holds a
// secret every other UNIX user on the box could read.
func TestEnsureAdminTokenTightensAnExistingFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "h.env")
	os.WriteFile(p, []byte("DATABASE_URL=sqlite\n"), 0o644)
	if err := EnsureAdminToken(p); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode after mint = %o, want 600", st.Mode().Perm())
	}
}
