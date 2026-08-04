package carbon

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/status"
)

var labelShape = regexp.MustCompile(`^[a-z]+-[a-z]+$`)

// saltFileIn points the package at a fresh salt file under a temp dir and
// returns its path. The env var is the whole seam: nothing in these tests
// may touch a real ~/.carlos/ledger-source.
func saltFileIn(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "carlos", "ledger-source")
	t.Setenv("CARLOS_LEDGER_SOURCE_FILE", path)
	t.Setenv("CARLOS_LEDGER_SOURCE", "")
	return path
}

// TestSourceLabelIsStableAcrossCalls: the label is the chain's per-machine
// watermark key. If it moved between runs, every accrual would look like a
// new machine and the overlap refusal would never fire.
func TestSourceLabelIsStableAcrossCalls(t *testing.T) {
	path := saltFileIn(t)

	first, err := SourceLabel()
	if err != nil {
		t.Fatal(err)
	}
	if !labelShape.MatchString(first) {
		t.Fatalf("label %q is not a name-pair", first)
	}
	salt, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("first call did not create the salt file: %v", err)
	}

	for i := 0; i < 3; i++ {
		again, err := SourceLabel()
		if err != nil {
			t.Fatal(err)
		}
		if again != first {
			t.Fatalf("call %d returned %q, want %q — the label must be stable", i+2, again, first)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(salt) {
		t.Fatal("a later call regenerated the salt — the label would move with it")
	}
	// The label is exactly the deployment's one label space, applied to the
	// salt: same word lists as the box names, a different input (ruling 11).
	if want := status.Label(strings.TrimSpace(string(salt))); first != want {
		t.Fatalf("label = %q, want status.Label(salt) = %q", first, want)
	}
}

// TestSourceLabelChangesWithSalt: deleting the salt file splits a machine's
// own history, which is honest but must be real — a label that survived the
// file's deletion would mean the label came from somewhere else.
func TestSourceLabelChangesWithSalt(t *testing.T) {
	path := saltFileIn(t)
	first, err := SourceLabel()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	second, err := SourceLabel()
	if err != nil {
		t.Fatal(err)
	}
	if second == first {
		t.Fatalf("a regenerated salt produced the same label %q — the salt is not what the label is made of", first)
	}
	if !labelShape.MatchString(second) {
		t.Fatalf("label %q is not a name-pair", second)
	}
}

// TestSourceLabelFileIs0600: the salt's only job is to make a public label
// reveal nothing, which makes it a secret (Global Constraints: local state
// written by these tools is 0600 and never published).
func TestSourceLabelFileIs0600(t *testing.T) {
	path := saltFileIn(t)
	if _, err := SourceLabel(); err != nil {
		t.Fatal(err)
	}

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("salt file mode = %04o, want 0600", perm)
	}
	di, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if perm := di.Mode().Perm(); perm != 0o700 {
		t.Fatalf("salt directory mode = %04o, want 0700", perm)
	}
	// Nothing but the salt is left behind: a temp file surviving the rename
	// would be the secret sitting on disk under another name.
	ents, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 1 || ents[0].Name() != filepath.Base(path) {
		names := make([]string, 0, len(ents))
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Fatalf("salt directory holds %v, want only %s", names, filepath.Base(path))
	}
}

// TestSourceLabelNeverDerivedFromHostname is ruling 11's whole point. A
// 1600-wide label over a guessable input space (hostnames, instance ids) is
// a confirmation oracle: anyone with a guess can compute its label and check
// it against the public feed. Over 256 random bits it is nothing at all.
func TestSourceLabelNeverDerivedFromHostname(t *testing.T) {
	path := saltFileIn(t)
	label, err := SourceLabel()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	salt := strings.TrimSpace(string(raw))

	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	if salt == host {
		t.Fatal("the salt IS the hostname")
	}
	if strings.Contains(strings.ToLower(salt), strings.ToLower(host)) {
		t.Fatalf("the salt %q contains the hostname", salt)
	}
	if label == status.Label(host) {
		t.Fatalf("the label equals status.Label(hostname) — that is a confirmation oracle")
	}
	// 32 random bytes, hex.
	if len(salt) != 64 {
		t.Fatalf("salt is %d chars, want 64 hex chars (32 random bytes)", len(salt))
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(salt) {
		t.Fatalf("salt %q is not lowercase hex", salt)
	}

	// Two salt files on this same hostname produce two different labels: the
	// hostname cannot be what either of them is made of.
	other := filepath.Join(t.TempDir(), "carlos", "ledger-source")
	t.Setenv("CARLOS_LEDGER_SOURCE_FILE", other)
	second, err := SourceLabel()
	if err != nil {
		t.Fatal(err)
	}
	if second == label {
		t.Fatalf("two salt files on one hostname gave the same label %q", label)
	}
}

// TestSourceLabelEnvOverride: a machine that wants to carry its label
// somewhere else may, but only as a well-formed name-pair — the label goes
// straight into a public payload.
func TestSourceLabelEnvOverride(t *testing.T) {
	path := saltFileIn(t)
	t.Setenv("CARLOS_LEDGER_SOURCE", "bea-foraging")

	got, err := SourceLabel()
	if err != nil {
		t.Fatal(err)
	}
	if got != "bea-foraging" {
		t.Fatalf("label = %q, want the override", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the override still generated a salt file — a machine carrying its label elsewhere should not be given a second identity")
	}

	for _, bad := range []string{"Bea-Foraging", "bea foraging", "bea", "bea-foraging-x", "bea_foraging", "../etc/passwd", strings.Repeat("a", MaxSourceLabel) + "-b"} {
		t.Setenv("CARLOS_LEDGER_SOURCE", bad)
		if got, err := SourceLabel(); err == nil {
			t.Fatalf("CARLOS_LEDGER_SOURCE=%q was accepted as %q", bad, got)
		}
	}
}

// TestSourceLabelRefusesWorldReadableSaltFile: writing it 0600 is only half
// the guarantee. A salt restored from a backup, copied between machines, or
// left by an earlier tool can be world-readable — and a secret whose only
// job is to make a public label reveal nothing reveals everything once
// anyone on the box can read it.
func TestSourceLabelRefusesWorldReadableSaltFile(t *testing.T) {
	path := saltFileIn(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	salt := strings.Repeat("ab", 32)

	for _, mode := range []os.FileMode{0o644, 0o640, 0o604, 0o666} {
		if err := os.WriteFile(path, []byte(salt+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// WriteFile's mode is masked by the umask, so set it explicitly.
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		got, err := SourceLabel()
		if err == nil {
			t.Fatalf("a %04o salt file was accepted, giving %q", mode, got)
		}
		if !strings.Contains(err.Error(), path) {
			t.Fatalf("error %q does not name the file", err)
		}
		if !strings.Contains(err.Error(), "chmod 600") {
			t.Fatalf("error %q does not name the fix", err)
		}
	}

	// Fixed, it is used.
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := SourceLabel(); err != nil {
		t.Fatalf("a 0600 salt file was refused: %v", err)
	} else if got != status.Label(salt) {
		t.Fatalf("label = %q, want status.Label(salt) = %q", got, status.Label(salt))
	}
}

// TestSourceLabelRefusesCorruptSaltFile: a salt file that is not what this
// package wrote means the label is not what the chain's history was written
// under. Guessing a replacement would silently split the feed.
func TestSourceLabelRefusesCorruptSaltFile(t *testing.T) {
	path := saltFileIn(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not hex at all\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := SourceLabel(); err == nil {
		t.Fatalf("a corrupt salt file was accepted, giving %q", got)
	}
}

// TestPeekSourceLabelNoFileReturnsSentinelWithoutCreatingOne: `carlos ledger
// check` must be able to ask whether a source label exists yet without the
// asking itself generating one — PeekSourceLabel's whole reason to exist.
func TestPeekSourceLabelNoFileReturnsSentinelWithoutCreatingOne(t *testing.T) {
	path := saltFileIn(t)

	_, err := PeekSourceLabel()
	if !errors.Is(err, ErrNoSourceLabel) {
		t.Fatalf("err = %v, want ErrNoSourceLabel", err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatal("PeekSourceLabel created the salt file — it must only ever read")
	}
}

// TestPeekSourceLabelMatchesSourceLabelOnceOneExists: once a salt file (or
// an env override) exists, PeekSourceLabel must answer exactly what
// SourceLabel would — it is a read-only VIEW of the same state, not a
// second source of truth.
func TestPeekSourceLabelMatchesSourceLabelOnceOneExists(t *testing.T) {
	saltFileIn(t)
	want, err := SourceLabel() // generates the salt file
	if err != nil {
		t.Fatal(err)
	}
	got, err := PeekSourceLabel()
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("PeekSourceLabel = %q, want SourceLabel's %q", got, want)
	}

	// The env override path too.
	saltFileIn(t)
	t.Setenv("CARLOS_LEDGER_SOURCE", "bea-foraging")
	got, err = PeekSourceLabel()
	if err != nil {
		t.Fatal(err)
	}
	if got != "bea-foraging" {
		t.Fatalf("PeekSourceLabel = %q, want the override", got)
	}
}

// TestPeekSourceLabelRefusesCorruptOrWorldReadableSaltFileLikeSourceLabel:
// every OTHER error SourceLabel reports (a corrupt salt, a world-readable
// one) PeekSourceLabel reports identically — only the "no file yet" case
// differs between them.
func TestPeekSourceLabelRefusesCorruptOrWorldReadableSaltFileLikeSourceLabel(t *testing.T) {
	path := saltFileIn(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not hex at all\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := PeekSourceLabel(); err == nil {
		t.Fatalf("a corrupt salt file was accepted, giving %q", got)
	} else if errors.Is(err, ErrNoSourceLabel) {
		t.Fatalf("a corrupt salt file was reported as ErrNoSourceLabel — that sentinel means no file at all, not a bad one: %v", err)
	}

	salt := strings.Repeat("ab", 32)
	if err := os.WriteFile(path, []byte(salt+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := PeekSourceLabel(); err == nil {
		t.Fatalf("a world-readable salt file was accepted, giving %q", got)
	} else if !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("error %q does not name the fix", err)
	}
}
