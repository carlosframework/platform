//go:build linux

package host

// The claim checks' nudge read on a real filesystem (Task 15 review): the
// trusted reader is linux's (instancectl.TrustedDropinReader); elsewhere it
// refuses every read.

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/instancectl"
)

// TestClaimNudgeDropinHookTakesEscapedNames: the production hook, with
// its owner check, pointed at a control directory the test owns, reaches a
// dashed unit's drop-in directory and finds it absent, then, with the
// directory made, reaches into it and finds the drop-in absent; rootstate's
// trusted open refused the escaped name before looking. Hermetic: a real
// root-owned directory (/usr) is not root's on every CI runner, where the
// owner check answered permission denied.
//
// Not parallel: it swaps claimNudgeReader.
func TestClaimNudgeDropinHookTakesEscapedNames(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "system.control")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := claimNudgeReader
	t.Cleanup(func() { claimNudgeReader = old })
	claimNudgeReader = instancectl.TrustedDropinReader{ControlDir: dir, Owner: uint32(os.Getuid())}
	for _, host := range []string{"shop.example", "shop-a.example"} {
		unit := instancectl.UnitName(instancectl.RoleRun, host)
		path := filepath.Join(dir, unit+".d", "50-IPAddressAllow.conf")
		if _, err := readClaimNudgeDropin(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("readClaimNudgeDropin(%s) with no drop-in directory = %v, want not found", path, err)
		}
		if err := os.Mkdir(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := readClaimNudgeDropin(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("readClaimNudgeDropin(%s) with no drop-in = %v, want not found", path, err)
		}
	}
	if unit := instancectl.UnitName(instancectl.RoleRun, "shop-a.example"); !strings.Contains(unit, `\x2d`) {
		t.Fatalf("fixture: %s is not an escaped unit name", unit)
	}
}

// TestClaimNudgeDropinReadsAnEscapedUnit (Task 15 review): the claim
// checks read root's nudge drop-in through instancectl's trusted reader,
// which takes a unit name as systemd escapes it. rootstate's trusted open
// refused the `\` in every unit of a host with a dash, so a claim start
// of such a unit failed once root had nudged it. The trust checks
// themselves are instancectl's TestTrustedDropinReaderEscapedNames.
func TestClaimNudgeDropinReadsAnEscapedUnit(t *testing.T) {
	t.Parallel()
	unit := instancectl.UnitName(instancectl.RoleRun, "shop-a.example.com")
	if !strings.Contains(unit, `\x2d`) {
		t.Fatalf("fixture: %s is not an escaped unit name", unit)
	}
	path := claimNudgeDropinPath(unit)
	if want := filepath.Join(instancectl.RuntimeControlDir, unit+".d", "50-IPAddressAllow.conf"); path != want {
		t.Fatalf("claimNudgeDropinPath = %s, want %s", path, want)
	}

	// The reader readClaimNudgeDropin uses, over a control directory the
	// test owns, reads the nudge systemd writes for the escaped unit.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "system.control")
	if err := os.MkdirAll(filepath.Join(dir, unit+".d"), 0o755); err != nil {
		t.Fatal(err)
	}
	nudge := "# This is a drop-in unit file extension, created via \"systemctl set-property\"\n# or an equivalent operation. Do not edit.\n[Service]\nIPAddressAllow=\n"
	local := filepath.Join(dir, unit+".d", "50-IPAddressAllow.conf")
	if err := os.WriteFile(local, []byte(nudge), 0o644); err != nil {
		t.Fatal(err)
	}
	body, err := instancectl.TrustedDropinReader{ControlDir: dir, Owner: uint32(os.Getuid())}.ReadPath(local)
	if err != nil || !claimNudgeDropinBody(body) {
		t.Fatalf("the nudge for %s: %q, %v; want it read and accepted", unit, body, err)
	}

	// The production hook reads only under systemd's control directory.
	if _, err := readClaimNudgeDropin(local); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("readClaimNudgeDropin(%s) = %v, want a refusal outside %s", local, err, instancectl.RuntimeControlDir)
	}
}
