package instancectl

import (
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
)

// Escape follows systemd-escape(1) for unit instance names. The cases are
// the ones our identifiers can produce (hosts are [a-z0-9.-]; a hashed
// identifier adds a leading underscore), plus the general rules so a
// surprise character can never yield an unloadable unit name.
func TestEscapeFollowsSystemd(t *testing.T) {
	cases := map[string]string{
		"bill.go.tito.io":    "bill.go.tito.io",
		"bill-2.example.com": `bill\x2d2.example.com`,
		"_aaaa-1234abcd":     `_aaaa\x2d1234abcd`,
		"a/b":                "a-b",
		".hidden":            `\x2ehidden`,
		"x y":                `x\x20y`,
		"":                   "",
		"UPPER_ok:1":         "UPPER_ok:1",
	}
	for in, want := range cases {
		if got := Escape(in); got != want {
			t.Errorf("Escape(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUnitAndSliceNamesAreKeyedByEscapedInstanceID(t *testing.T) {
	host := "bill-2.example.com"
	esc := `bill\x2d2.example.com`
	if got := UnitName(RoleRun, host); got != "carlos-instance@"+esc+".service" {
		t.Errorf("run unit = %q", got)
	}
	if got := UnitName(RoleSeed, host); got != "carlos-instance-seed@"+esc+".service" {
		t.Errorf("seed unit = %q", got)
	}
	if got := UnitName(RoleSidecar, host); got != "carlos-instance-sidecar@"+esc+".service" {
		t.Errorf("sidecar unit = %q", got)
	}
	if got := SliceName(host); got != "carlos-instances-"+esc+".slice" {
		t.Errorf("slice = %q", got)
	}
	long := strings.Repeat("a", 60) + ".example.com"
	if got := UnitName(RoleRun, long); !strings.HasPrefix(got, "carlos-instance@_") || !strings.HasSuffix(got, ".service") {
		t.Errorf("long host unit = %q, want the hashed identifier", got)
	}
	if got, want := UnitName(RoleRun, long), "carlos-instance@"+Escape(provision.InstanceID(long))+".service"; got != want {
		t.Errorf("long host unit = %q, want %q", got, want)
	}
}

func TestParseUnitNameRoundTrips(t *testing.T) {
	for _, role := range []Role{RoleRun, RoleSeed, RoleSidecar, RoleCmd} {
		u := UnitName(role, "bill-2.example.com")
		gotRole, esc, ok := ParseUnitName(u)
		if !ok || gotRole != role || esc != `bill\x2d2.example.com` {
			t.Errorf("ParseUnitName(%q) = %q %q %v", u, gotRole, esc, ok)
		}
	}
	if got := UnitName(RoleCmd, "bill-2.example.com"); got != `carlos-instance-cmd@bill\x2d2.example.com.service` {
		t.Errorf("cmd unit = %q", got)
	}
	for _, bad := range []string{"carlos-edge.service", "carlos-app@x.service", "carlos-instance@x.socket", "carlos-instance@.service", "carlos-instance-cmd@.service", "carlos-instances-x.slice"} {
		if _, _, ok := ParseUnitName(bad); ok {
			t.Errorf("ParseUnitName(%q) accepted", bad)
		}
	}
}

func TestParseRole(t *testing.T) {
	for _, s := range []string{"run", "seed", "sidecar", "cmd"} {
		if r, ok := ParseRole(s); !ok || string(r) != s {
			t.Errorf("ParseRole(%q) = %q %v", s, r, ok)
		}
	}
	for _, s := range []string{"", "Run", "exec", "run ", "Cmd", "cmd-err"} {
		if _, ok := ParseRole(s); ok {
			t.Errorf("ParseRole(%q) accepted", s)
		}
	}
}

func TestFileNames(t *testing.T) {
	if got := LaunchFileName(RoleSidecar); got != "launch.sidecar.json" {
		t.Errorf("LaunchFileName = %q", got)
	}
	if got := ExitRecordName(RoleRun, "abc123"); got != "exit.run.abc123.json" {
		t.Errorf("ExitRecordName = %q", got)
	}
	if provision.ValidHostShape(ProbeDirName) {
		t.Errorf("ProbeDirName %q is a valid host; it must never collide with one", ProbeDirName)
	}
}

func TestSliceControlGroupIsTheSlicesCgroupPath(t *testing.T) {
	if got, want := SliceControlGroup("shop-a.example.com"), `carlos.slice/carlos-instances.slice/carlos-instances-shop\x2da.example.com.slice`; got != want {
		t.Errorf("SliceControlGroup = %q, want %q", got, want)
	}
}

func TestWorkerInstanceRoundTripsAndNeverParsesAsAGeneration(t *testing.T) {
	iid := provision.InstanceID("shop.example.com")
	s := WorkerInstance(iid, "jobs")
	if s != "shop.example.com:jobs" {
		t.Fatalf("WorkerInstance = %q", s)
	}
	gotIID, name, ok := ParseWorkerInstance(s)
	if !ok || gotIID != iid || name != "jobs" {
		t.Fatalf("ParseWorkerInstance(%q) = %q %q %v", s, gotIID, name, ok)
	}
	// Review Focus 4: the two domains never meet. A worker name starts with
	// a letter (release.ValidWorkerName); a generation is canonical digits.
	if _, _, ok := ParseGenInstance(s); ok {
		t.Errorf("%q parses as a generation", s)
	}
	if _, _, ok := ParseWorkerInstance(GenInstance("shop.example.com", 7)); ok {
		t.Errorf("a generation parses as a worker")
	}
	for _, bad := range []string{"shop.example.com:", ":jobs", "shop.example.com:7", "shop.example.com:Jobs", "shop.example.com:a/b", "shop.example.com:" + strings.Repeat("a", 17), "..:jobs"} {
		if _, _, ok := ParseWorkerInstance(bad); ok {
			t.Errorf("ParseWorkerInstance(%q) accepted", bad)
		}
	}
}

func TestWorkerKeyIsNeverAGenerationKeyOrAHostDirectory(t *testing.T) {
	key := WorkerKey("shop.example.com", "jobs")
	if key != "shop.example.com@jobs" {
		t.Fatalf("WorkerKey = %q", key)
	}
	if _, _, ok := ParseGenKey(key); ok {
		t.Errorf("%q parses as a generation key", key)
	}
	if _, _, ok := ParseWorkerKey(GenKey("shop.example.com", 3)); ok {
		t.Errorf("a generation key parses as a worker key")
	}
	if _, _, ok := ParseWorkerKey("shop.example.com"); ok {
		t.Errorf("a host's own exe directory parses as a worker key")
	}
	iid, name, ok := ParseWorkerKey(key)
	if !ok || iid != "shop.example.com" || name != "jobs" {
		t.Errorf("ParseWorkerKey = %q %q %v", iid, name, ok)
	}
}

func TestRootfsUnitNamesAndParse(t *testing.T) {
	host := "shop.example.com"
	esc := Escape(provision.InstanceID(host))
	cases := map[string]struct {
		role Role
		esc  string
	}{
		RootfsUnitName(RoleRun, host): {RoleRun, esc},
		RootfsUnitName(RoleCmd, host): {RoleCmd, esc},
		RootfsGenUnitName(host, 4):    {RoleRun, esc},
		WorkerUnitName(host, "jobs"):  {RoleWorker, esc},
	}
	for unit, want := range cases {
		role, got, ok := ParseUnitName(unit)
		if !ok || role != want.role || got != want.esc {
			t.Errorf("ParseUnitName(%q) = %s %q %v, want %s %q", unit, role, got, ok, want.role, want.esc)
		}
		if !IsRootfsUnit(unit) {
			t.Errorf("IsRootfsUnit(%q) = false", unit)
		}
	}
	if RootfsUnitName(RoleRun, host) != "carlos-instance-rootfs@shop.example.com.service" {
		t.Errorf("rootfs run unit = %q", RootfsUnitName(RoleRun, host))
	}
	if WorkerUnitName(host, "jobs") != `carlos-instance-rootfs-worker@shop.example.com:jobs.service` {
		t.Errorf("worker unit = %q", WorkerUnitName(host, "jobs"))
	}
	if RootfsUnitName(RoleSeed, host) != "" || RootfsUnitName(RoleSidecar, host) != "" {
		t.Error("seed and sidecar have no rootfs template")
	}
	if IsRootfsUnit(UnitName(RoleRun, host)) || IsRootfsUnit(GenUnitName(host, 1)) {
		t.Error("a binary unit reports as rootfs")
	}
	e, name, ok := ParseWorkerUnitName(WorkerUnitName(host, "jobs"))
	if !ok || e != esc || name != "jobs" {
		t.Errorf("ParseWorkerUnitName = %q %q %v", e, name, ok)
	}
	e, n, ok := ParseRootfsGenUnitName(RootfsGenUnitName(host, 4))
	if !ok || e != esc || n != 4 {
		t.Errorf("ParseRootfsGenUnitName = %q %d %v", e, n, ok)
	}
}

func TestWorkerFileNamesFitAndAreKeyed(t *testing.T) {
	long := strings.Repeat("a", 60) + ".example.com"
	name := strings.Repeat("w", 16)
	if p := WorkerLogSocket(long, name); len(p) > provision.MaxUnixPath {
		t.Errorf("worker log socket %q is %d bytes", p, len(p))
	}
	if got := WorkerLogSocket("shop.example.com", "jobs"); got != "/run/carlos/logs/shop.example.com@jobs.worker.sock" {
		t.Errorf("WorkerLogSocket = %q", got)
	}
	if got := WorkerLaunchFileName("jobs"); got != "launch.worker.jobs.json" {
		t.Errorf("WorkerLaunchFileName = %q", got)
	}
	inv := strings.Repeat("ab", 16)
	if got := WorkerExitRecordName("jobs", inv); got != "exit.worker.jobs."+inv+".json" || !strings.HasPrefix(got, WorkerExitPrefix("jobs")) {
		t.Errorf("WorkerExitRecordName = %q", got)
	}
	// A worker's record is never under the run role's sweep prefix.
	if strings.HasPrefix(WorkerExitRecordName("jobs", inv), "exit.run.") {
		t.Error("worker exit record collides with the run role's")
	}
}

func TestRootfsExeDirAndRoles(t *testing.T) {
	if got := RootfsExeDir("/run/carlos-control/exe", "shop.example.com", RoleRun); got != "/run/carlos-control/exe/shop.example.com/rootfs/run" {
		t.Errorf("RootfsExeDir = %q", got)
	}
	if r, ok := ParseRole("worker"); !ok || r != RoleWorker {
		t.Error("ParseRole does not accept worker")
	}
}

// Preflight 1.1: a worker has no binary unit. Before this, prefixFor's
// default arm made UnitName(RoleWorker, h) the host's binary RUN unit, so a
// stop or reset naming role=worker would have ended the run unit.
func TestAWorkerHasNoBinaryUnitName(t *testing.T) {
	if got := UnitName(RoleWorker, "shop.example.com"); got != "" {
		t.Fatalf("UnitName(RoleWorker) = %q, want \"\"", got)
	}
	if UnitName(RoleRun, "shop.example.com") != "carlos-instance@shop.example.com.service" {
		t.Error("the run unit's name moved")
	}
}

// Hosts and worker names both hold '-', which Escape turns into \x2d. The
// worker unit parses back only from the escape WorkerUnitNameOf builds.
func TestWorkerUnitNameEscapesHyphensAndRefusesOtherSpellings(t *testing.T) {
	host := "bill-2.example.com"
	unit := WorkerUnitName(host, "bg-jobs")
	if unit != `carlos-instance-rootfs-worker@bill\x2d2.example.com:bg\x2djobs.service` {
		t.Fatalf("WorkerUnitName = %q", unit)
	}
	esc, name, ok := ParseWorkerUnitName(unit)
	if !ok || esc != Escape(host) || name != "bg-jobs" {
		t.Errorf("ParseWorkerUnitName(%q) = %q %q %v", unit, esc, name, ok)
	}
	for _, bad := range []string{
		`carlos-instance-rootfs-worker@bill\x2d2.example.com:bg\x2Djobs.service`,    // upper-case hex
		`carlos-instance-rootfs-worker@bill\x2d2.example.com:b\x67\x2djobs.service`, // an escaped letter
		`carlos-instance-rootfs-worker@bill-2.example.com:jobs.service`,             // '-' is '/'
		`carlos-instance-rootfs-worker@shop.example.com:4.service`,                  // a generation
		`carlos-instance-rootfs-worker@.service`,
	} {
		if _, _, ok := ParseWorkerUnitName(bad); ok {
			t.Errorf("ParseWorkerUnitName(%q) accepted", bad)
		}
		if role, _, ok := ParseUnitName(bad); ok {
			t.Errorf("ParseUnitName(%q) = %s, want not ours", bad, role)
		}
	}
}

// The tty role (rootfs Plan 6, Task 5): one interactive session's unit,
// binary and rootfs, named like the cmd role's and parsed back to RoleTTY.
func TestRoleTTYNames(t *testing.T) {
	const host = "bill-2.example.com"
	esc := `bill\x2d2.example.com`
	if r, ok := ParseRole("tty"); !ok || r != RoleTTY {
		t.Fatalf("ParseRole(tty) = %q %v", r, ok)
	}
	for _, s := range []string{"TTY", "tty ", "pty", "tty-app"} {
		if _, ok := ParseRole(s); ok {
			t.Errorf("ParseRole(%q) accepted", s)
		}
	}
	// The five earlier literals still parse.
	for _, r := range []Role{RoleRun, RoleSeed, RoleSidecar, RoleCmd, RoleWorker} {
		if got, ok := ParseRole(string(r)); !ok || got != r {
			t.Errorf("ParseRole(%q) = %q %v", r, got, ok)
		}
	}
	if UnitPrefixTTY != "carlos-instance-tty@" || UnitPrefixRootfsTTY != "carlos-instance-rootfs-tty@" {
		t.Errorf("prefixes = %q %q", UnitPrefixTTY, UnitPrefixRootfsTTY)
	}
	if TTYExeApp != "tty-app" || TTYExeLive != "tty-live" || TTYHello != "carlos-tty/1" {
		t.Errorf("tty constants = %q %q %q", TTYExeApp, TTYExeLive, TTYHello)
	}
	unit := UnitName(RoleTTY, host)
	if unit != `carlos-instance-tty@bill\x2d2.example.com.service` {
		t.Errorf("UnitName(RoleTTY) = %q", unit)
	}
	if r, e, ok := ParseUnitName(unit); !ok || r != RoleTTY || e != esc {
		t.Errorf("ParseUnitName(%q) = %q %q %v", unit, r, e, ok)
	}
	if IsRootfsUnit(unit) {
		t.Errorf("IsRootfsUnit(%q) = true for the binary tty unit", unit)
	}
	rootfs := RootfsUnitName(RoleTTY, host)
	if rootfs != `carlos-instance-rootfs-tty@bill\x2d2.example.com.service` {
		t.Errorf("RootfsUnitName(RoleTTY) = %q", rootfs)
	}
	if r, e, ok := ParseUnitName(rootfs); !ok || r != RoleTTY || e != esc {
		t.Errorf("ParseUnitName(%q) = %q %q %v", rootfs, r, e, ok)
	}
	if !IsRootfsUnit(rootfs) {
		t.Errorf("IsRootfsUnit(%q) = false", rootfs)
	}
	// The templates themselves are not instances.
	for _, bad := range []string{"carlos-instance-tty@.service", "carlos-instance-rootfs-tty@.service"} {
		if _, _, ok := ParseUnitName(bad); ok {
			t.Errorf("ParseUnitName(%q) accepted a template", bad)
		}
		if IsRootfsUnit(bad) {
			t.Errorf("IsRootfsUnit(%q) = true for a template", bad)
		}
	}
	// The tty units are never the cmd role's, either way round.
	if r, _, _ := ParseUnitName(UnitName(RoleCmd, host)); r != RoleCmd {
		t.Errorf("the cmd unit parses as %q", r)
	}
	if r, _, _ := ParseUnitName(RootfsUnitName(RoleCmd, host)); r != RoleCmd {
		t.Errorf("the rootfs cmd unit parses as %q", r)
	}
	if got := RootfsExeDir("/run/carlos-control/exe", "shop.example.com", RoleTTY); got != "/run/carlos-control/exe/shop.example.com/rootfs/tty" {
		t.Errorf("RootfsExeDir(RoleTTY) = %q", got)
	}
	for r, want := range map[Role]bool{RoleCmd: true, RoleTTY: true, RoleRun: false, RoleSeed: false, RoleSidecar: false, RoleWorker: false} {
		if OneShot(r) != want {
			t.Errorf("OneShot(%q) = %v, want %v", r, !want, want)
		}
	}
}
