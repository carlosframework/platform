package caps

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestUnknownCapabilityNameIsRefused pins the fail-closed half of spec §3b:
// a capability name this binary does not know must refuse the whole block,
// naming the capability and the fix — never silently drop it.
func TestUnknownCapabilityNameIsRefused(t *testing.T) {
	var s Set
	err := json.Unmarshal([]byte(`{"v":1,"daemon":true,"gpu":true}`), &s)
	if err == nil || !strings.Contains(err.Error(), "gpu") {
		t.Fatalf("err = %v, want a refusal naming gpu", err)
	}
	if !strings.Contains(err.Error(), "update the platform binary") {
		t.Fatalf("refusal %q does not name the fix", err)
	}
}

// TestUnknownFieldInsideAKnownCapabilityIsIgnoredAndNoted pins the tolerant
// half of spec §3b: room to grow a known capability additively without
// breaking an older binary that already understands its other fields.
func TestUnknownFieldInsideAKnownCapabilityIsIgnoredAndNoted(t *testing.T) {
	var s Set
	if err := json.Unmarshal([]byte(`{"v":1,"data":{"replicate":"platform","dbs":["console.db"],"future":7}}`), &s); err != nil {
		t.Fatalf("unknown field inside a known capability must NOT fail: %v", err)
	}
	if s.Data == nil || s.Data.Replicate != DataReplicatePlatform || len(s.Data.DBs) != 1 {
		t.Fatalf("known fields lost: %+v", s.Data)
	}
	if n := s.Notes(); len(n) != 1 || !strings.Contains(n[0], "future") {
		t.Fatalf("notes = %v, want one line naming future", n)
	}
}

// TestVersionBumpIsRefused pins fail-closed on "v": the box keeps serving
// what it has rather than materialize a unit missing something new.
func TestVersionBumpIsRefused(t *testing.T) {
	var s Set
	if err := json.Unmarshal([]byte(`{"v":2,"daemon":true}`), &s); err == nil {
		t.Fatal("v:2 must be refused — fail closed, the box keeps what it serves")
	}
}

// TestCapabilitiesEmptyObjectWithNoVIsRefused pins the reviewer's sharpest
// edge case: "capabilities": {} must NOT be read as "no capabilities" — an
// absent "v" on a PRESENT block decodes as the zero value, which is never
// Version, so it is refused exactly like an explicit mismatch. Only an
// absent capabilities KEY (a nil *Set, never constructed) means "none".
func TestCapabilitiesEmptyObjectWithNoVIsRefused(t *testing.T) {
	var s Set
	if err := json.Unmarshal([]byte(`{}`), &s); err == nil {
		t.Fatal("{} (no v) must be refused, not silently mean no capabilities")
	}
}

// TestRuntimeDirCharsetAndReservedNames pins the charset and the reserved
// list. NOTE: the plan's Step-1 listing included "" in this bad list, but
// that contradicts both TestNilSetIsValidAndMeansNothing and
// TestPortsReservedAndNonPrivilegedRefused's final assertion (a Set with
// only Ports set, RuntimeDir at its zero value "", must be valid) — an
// empty RuntimeDir means "not declared", not "declared as empty". "" is
// dropped here and pinned separately as valid below.
func TestRuntimeDirCharsetAndReservedNames(t *testing.T) {
	for _, bad := range []string{"../etc", "carlos/apps", "/run/keymail", "Keymail", "carlos", "systemd", "systemd-foo", "lock", "log", "user", "dbus", "sshd", "udev", strings.Repeat("a", 33)} {
		s := &Set{V: 1, RuntimeDir: bad}
		if err := ValidCapabilities("keymail", s); err == nil {
			t.Errorf("runtime_dir %q was accepted", bad)
		}
	}
	if err := ValidCapabilities("keymail", &Set{V: 1, RuntimeDir: "keymail"}); err != nil {
		t.Fatalf("keymail refused: %v", err)
	}
}

// TestRuntimeDirEmptyMeansNotDeclared pins the deviation explained in the
// comment above: the zero value is "not declared", not an invalid name.
func TestRuntimeDirEmptyMeansNotDeclared(t *testing.T) {
	if err := ValidCapabilities("keymail", &Set{V: 1, RuntimeDir: ""}); err != nil {
		t.Fatalf("empty runtime_dir (not declared) must be valid: %v", err)
	}
}

// TestPortsReservedAndNonPrivilegedRefused pins the port range and the
// absolute reservation of 22/80/443 — an operator typo must not be able to
// hand a tenant the edge's ports or the box's SSH (spec §7).
func TestPortsReservedAndNonPrivilegedRefused(t *testing.T) {
	for _, p := range []int{0, 22, 80, 443, 1024, 8080, 65535, -1} {
		if err := ValidCapabilities("keymail", &Set{V: 1, Ports: []Port{{Port: p}}}); err == nil {
			t.Errorf("port %d was accepted", p)
		}
	}
	if err := ValidCapabilities("keymail", &Set{V: 1, Ports: []Port{{Port: 25, Name: "mx"}}}); err != nil {
		t.Fatalf("port 25 refused: %v", err)
	}
}

// TestDuplicatePortIsRefused pins the plan's "Plus:" line item: the same
// port twice in one ports list is refused rather than silently deduplicated.
func TestDuplicatePortIsRefused(t *testing.T) {
	if err := ValidCapabilities("keymail", &Set{V: 1, Ports: []Port{{Port: 25}, {Port: 25}}}); err == nil {
		t.Fatal("duplicate port 25 was accepted")
	}
}

// TestTooManyPortsIsRefused pins the len(ports) > 4 bound — a bound, not a
// feature.
func TestTooManyPortsIsRefused(t *testing.T) {
	ports := []Port{{Port: 1}, {Port: 2}, {Port: 3}, {Port: 4}, {Port: 5}}
	if err := ValidCapabilities("keymail", &Set{V: 1, Ports: ports}); err == nil {
		t.Fatal("5 ports (bound is 4) was accepted")
	}
	if err := ValidCapabilities("keymail", &Set{V: 1, Ports: ports[:4]}); err != nil {
		t.Fatalf("4 ports (at the bound) refused: %v", err)
	}
}

// TestPortNameCharsetIsRefused pins ports[].name's charset — it lands in
// logs.
func TestPortNameCharsetIsRefused(t *testing.T) {
	if err := ValidCapabilities("keymail", &Set{V: 1, Ports: []Port{{Port: 25, Name: "Mail Exchange!"}}}); err == nil {
		t.Fatal("port name with spaces and punctuation was accepted")
	}
}

// TestHostRoleRefusesAnAppNameTooLongForAUser pins the account-name limit,
// refused at ship where a human can rename.
func TestHostRoleRefusesAnAppNameTooLongForAUser(t *testing.T) {
	long := strings.Repeat("a", 30) // carlos-<30> = 37 > 32
	if err := ValidCapabilities(long, &Set{V: 1, HostRole: true}); err == nil {
		t.Fatal("host_role on an over-long app name must be refused at ship")
	}
}

// TestNilSetIsValidAndMeansNothing pins today's every-manifest behaviour:
// no capabilities key parses to a nil *Set, and a nil *Set is valid.
func TestNilSetIsValidAndMeansNothing(t *testing.T) {
	if err := ValidCapabilities("console", nil); err != nil {
		t.Fatalf("nil (today's every manifest) must be valid: %v", err)
	}
}

// TestCommandCharsetIsRefused pins the plan's "Plus:" line item: a command
// is one lowercase token, never flags or a capitalized subcommand.
func TestCommandCharsetIsRefused(t *testing.T) {
	for _, bad := range []string{"relay --flag", "Relay", "1relay", "-relay", "a b", strings.Repeat("a", 33)} {
		if err := ValidCapabilities("keymail", &Set{V: 1, Command: bad}); err == nil {
			t.Errorf("command %q was accepted", bad)
		}
	}
	if err := ValidCapabilities("keymail", &Set{V: 1, Command: "relay"}); err != nil {
		t.Fatalf("command \"relay\" refused: %v", err)
	}
}

// TestDataDBsCharsetAndSeparatorRefusals pins the "used only as
// filepath.Join(stateDir, name)" rail: dbs entries must be bare filenames,
// never ".", "..", or containing any separator.
func TestDataDBsCharsetAndSeparatorRefusals(t *testing.T) {
	for _, bad := range []string{".", "..", "console.db/../../etc/passwd", "a/b", "con*", strings.Repeat("a", 65)} {
		s := &Set{V: 1, Data: &Data{Replicate: DataReplicatePlatform, DBs: []string{bad}}}
		if err := ValidCapabilities("console", s); err == nil {
			t.Errorf("dbs entry %q was accepted", bad)
		}
	}
	if err := ValidCapabilities("console", &Set{V: 1, Data: &Data{Replicate: DataReplicatePlatform, DBs: []string{"console.db"}}}); err != nil {
		t.Fatalf("console.db refused: %v", err)
	}
}

// TestTooManyDBsIsRefused pins the len(data.dbs) > 8 bound.
func TestTooManyDBsIsRefused(t *testing.T) {
	dbs := make([]string, 9)
	for i := range dbs {
		dbs[i] = strings.Repeat("a", i+1) + ".db"
	}
	if err := ValidCapabilities("console", &Set{V: 1, Data: &Data{Replicate: DataReplicatePlatform, DBs: dbs}}); err == nil {
		t.Fatal("9 dbs (bound is 8) was accepted")
	}
}

// TestDataDBsWithAppReplicateIsRefused pins the two-replicators hazard: dbs
// is meaningless when the app streams its own WAL, so it is refused rather
// than silently ignored.
func TestDataDBsWithAppReplicateIsRefused(t *testing.T) {
	s := &Set{V: 1, Data: &Data{Replicate: DataReplicateApp, DBs: []string{"x.db"}}}
	if err := ValidCapabilities("keymail", s); err == nil {
		t.Fatal("dbs alongside replicate:\"app\" must be refused")
	}
}

// TestDataReplicateUnknownValueIsRefused pins the closed pair of
// replicate values.
func TestDataReplicateUnknownValueIsRefused(t *testing.T) {
	if err := ValidCapabilities("keymail", &Set{V: 1, Data: &Data{Replicate: "bogus"}}); err == nil {
		t.Fatal("data.replicate \"bogus\" was accepted")
	}
}

// TestGrantorReplicateValuesAreValidOnTheirOwn pins that replicate:"app"
// with no dbs, and replicate:"platform" with dbs, are both accepted —
// only replicate:"app" WITH dbs is refused.
func TestGrantorReplicateValuesAreValidOnTheirOwn(t *testing.T) {
	if err := ValidCapabilities("keymail", &Set{V: 1, Data: &Data{Replicate: DataReplicateApp}}); err != nil {
		t.Fatalf("replicate:\"app\" with no dbs refused: %v", err)
	}
	if err := ValidCapabilities("console", &Set{V: 1, Data: &Data{Replicate: DataReplicatePlatform, DBs: []string{"console.db"}}}); err != nil {
		t.Fatalf("replicate:\"platform\" with dbs refused: %v", err)
	}
}
