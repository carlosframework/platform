package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/moves"
)

// proxyFeatureLine is what a build with the feature prints for
// `version --json`.
const proxyFeatureLine = `{"version":"v9","features":["ingress-proxy-v2"]}` + "\n"

// armProxy writes a host.env under etcDir that arms the box for PROXY
// protocol, as the region's parameters put it there.
func armProxy(t *testing.T, etcDir string) {
	t.Helper()
	armProxyWith(t, etcDir, "10.0.1.5,10.0.2.6")
}

// armProxyWith is armProxy with the key's value given, valid or not.
func armProxyWith(t *testing.T, etcDir, value string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(etcDir, "carlos"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(etcDir, "carlos", "host.env"), []byte("CARLOS_REGION=ie\nCARLOS_INGRESS_PROXY_SOURCES="+value+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// answerVersionJSON makes the fixture's fake binaries answer `version
// --json`: with features(name)'s line when it gives one, otherwise as a
// binary from before the features list does, with its bare `version`
// line. Every such run is recorded as "run <base> version --json".
func answerVersionJSON(f *applyFixture, features func(name string) (string, bool)) {
	run := f.a.ops.run
	f.a.ops.run = func(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
		if len(args) == 2 && args[0] == "version" && args[1] == "--json" {
			f.calls = append(f.calls, "run "+filepath.Base(name)+" version --json")
			if out, ok := features(name); ok {
				return out, nil
			}
			return run(ctx, timeout, name, "version")
		}
		return run(ctx, timeout, name, args...)
	}
}

// noFeatures: every binary is from before the features list.
func noFeatures(string) (string, bool) { return "", false }

func TestBinaryHasFeature(t *testing.T) {
	for _, tc := range []struct {
		name string
		out  string
		err  error
		want bool
	}{
		{"json with the feature", proxyFeatureLine, nil, true},
		{"json with the feature among others", `{"version":"v9","features":["x","ingress-proxy-v2","y"]}`, nil, true},
		{"json without the feature", `{"version":"v9","features":["x"]}` + "\n", nil, false},
		{"json with no features", `{"version":"v9"}` + "\n", nil, false},
		{"json null", "null\n", nil, false},
		{"an old binary's bare line", "carlos v0.34.49\n", nil, false},
		{"json then more", proxyFeatureLine + "carlos v9\n", nil, false},
		{"a feature only by prefix", `{"features":["ingress-proxy-v2x"]}`, nil, false},
		{"run error", proxyFeatureLine, errors.New("exit status 1"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked []string
			run := func(_ context.Context, binary string, args ...string) ([]byte, error) {
				asked = append([]string{binary}, args...)
				return []byte(tc.out), tc.err
			}
			if got := binaryHasFeature(context.Background(), run, "/opt/carlos/carlos.prev", "ingress-proxy-v2"); got != tc.want {
				t.Fatalf("binaryHasFeature = %v, want %v", got, tc.want)
			}
			if strings.Join(asked, " ") != "/opt/carlos/carlos.prev version --json" {
				t.Fatalf("ran %q", asked)
			}
		})
	}
}

func TestProxyGuardArmed(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "CARLOS_INGRESS_PROXY_SOURCES" {
				return v
			}
			return ""
		}
	}
	file := func(v string, err error) func() (func(string) string, error) {
		return func() (func(string) string, error) { return env(v), err }
	}
	for _, tc := range []struct {
		name   string
		getenv func(string) string
		read   func() (func(string) string, error)
		want   bool
	}{
		{"nothing", nil, nil, false},
		{"neither sets the key", env(""), file("", nil), false},
		{"process environment", env("10.0.1.5"), file("", nil), true},
		{"host.env on disk", env(""), file("10.0.1.5", nil), true},
		{"host.env unreadable", env(""), file("", errors.New("permission denied")), true},
		// The guard fails closed on a value the edge refuses (it reads the
		// raw key, not proxySourcesSet), from either source.
		{"a value the edge refuses", env("8.8.8.8"), file("", nil), true},
		{"a value the edge refuses, on disk", env(""), file("not-an-address", nil), true},
		{"whitespace only", env("  "), file(" \t", nil), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := proxyGuardArmed(tc.getenv, tc.read); got != tc.want {
				t.Fatalf("armed = %v, want %v", got, tc.want)
			}
		})
	}
	// The applier's own host.env read is TestProxyHostEnvReadIsProtected
	// (linux: the protected open is linux-only).
}

// TestStageRefusesBinaryWithoutFeature: on an armed box, apply refuses a
// candidate that does not report ingress-proxy-v2 once it is staged, and
// the box is as it was.
func TestStageRefusesBinaryWithoutFeature(t *testing.T) {
	f, req := applyHappy(t)
	armProxy(t, f.a.etcDir)
	answerVersionJSON(f, noFeatures)
	before, err := os.ReadFile(systemBinaryPath(f.a.optDir))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(f.a.stagingDir(), "carlos")
	want := (&proxyFeatureRefusal{binary: staged}).Error()
	r := f.result()
	if r == nil || r.Outcome != systemOutcomeRefused || !r.matches("stable", "v2", req.PromotedAt) || !strings.Contains(r.Reason, want) {
		t.Fatalf("result = %+v, want refused with %q", r, want)
	}
	if !strings.HasPrefix(want, "this box parses PROXY protocol from its load balancer (CARLOS_INGRESS_PROXY_SOURCES is set); "+staged+" does not, so it cannot run here. Roll forward, or to a build at or above the first one with ingress-proxy-v2.") {
		t.Fatalf("message %q", want)
	}
	after, _ := os.ReadFile(systemBinaryPath(f.a.optDir))
	if string(after) != string(before) {
		t.Fatal("the running binary changed")
	}
	if _, err := os.Stat(systemPrevPath(f.a.optDir)); !os.IsNotExist(err) {
		t.Fatalf("carlos.prev written: %v", err)
	}
	if j, _ := readSystemJournal(f.a.optDir); j != nil {
		t.Fatalf("journal written: %+v", j)
	}
	if !f.called("run carlos version --json") {
		t.Fatalf("the candidate was not asked: %v", f.calls)
	}
	if f.called("systemctl") {
		t.Fatalf("the refusal touched systemd: %v", f.calls)
	}
}

// TestStageRefusesOnAnInvalidKey: a CARLOS_INGRESS_PROXY_SOURCES the edge
// refuses still arms the guard (fail closed), so a candidate without the
// feature is refused.
func TestStageRefusesOnAnInvalidKey(t *testing.T) {
	f, _ := applyHappy(t)
	armProxyWith(t, f.a.etcDir, "8.8.8.8")
	answerVersionJSON(f, noFeatures)
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeRefused || !strings.Contains(r.Reason, "CARLOS_INGRESS_PROXY_SOURCES is set") {
		t.Fatalf("result = %+v", r)
	}
}

// TestStageAllowsWithoutKey: the same candidate on a box without the key
// installs as it always has, and nothing is asked for --json.
func TestStageAllowsWithoutKey(t *testing.T) {
	f, req := applyHappy(t)
	answerVersionJSON(f, noFeatures)
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied || !r.matches("stable", "v2", req.PromotedAt) {
		t.Fatalf("result = %+v", r)
	}
	if strings.Contains(strings.Join(f.calls, "\n"), "--json") {
		t.Fatalf("a box without the key asked for features: %v", f.calls)
	}
}

// TestStageAllowsBinaryWithFeature: on an armed box a candidate that
// reports the feature installs.
func TestStageAllowsBinaryWithFeature(t *testing.T) {
	f, req := applyHappy(t)
	armProxy(t, f.a.etcDir)
	staged := filepath.Join(f.a.stagingDir(), "carlos")
	answerVersionJSON(f, func(name string) (string, bool) { return proxyFeatureLine, name == staged })
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied || !r.matches("stable", "v2", req.PromotedAt) {
		t.Fatalf("result = %+v", r)
	}
}

// TestInstallChannelRefusesBinaryWithoutFeature: install-channel (member
// boot's install) stages through the same guard: nothing reaches either
// slot.
func TestInstallChannelRefusesBinaryWithoutFeature(t *testing.T) {
	f := newChannelFixture(t, "v1.2.0")
	armProxy(t, f.a.etcDir)
	answerVersionJSON(f.applyFixture, noFeatures)
	_, err := f.in.run(context.Background())
	var refusal *proxyFeatureRefusal
	if !errors.As(err, &refusal) {
		t.Fatalf("install result: %v", err)
	}
	current, prev := f.slots(t)
	if len(current) != 0 || len(prev) != 0 {
		t.Fatal("install-channel populated executable slots")
	}
	if applied, _ := readSystemApplied(f.a.optDir); applied != nil {
		t.Fatalf("applied.json written: %+v", applied)
	}
}

// TestApplyRollbackRefusedBeforeDisruption: apply's own rollback, after a
// candidate with the feature fails its gate, is refused at its start when
// carlos.prev lacks the feature: no second drain, quiesce, copy or
// restart; the candidate stays, the journal stays open, and the result
// says why.
func TestApplyRollbackRefusedBeforeDisruption(t *testing.T) {
	f, req := applyHappy(t)
	armProxy(t, f.a.etcDir)
	staged := filepath.Join(f.a.stagingDir(), "carlos")
	answerVersionJSON(f, func(name string) (string, bool) { return proxyFeatureLine, name == staged })
	drains := 0
	f.a.askIngressDrain = func(context.Context) (drainCallResult, error) {
		drains++
		return drainCallResult{}, nil
	}
	f.edgeUp = false
	if err := f.a.Run(context.Background(), false); err == nil {
		t.Fatal("a refused rollback must exit non-zero")
	}
	want := (&proxyFeatureRefusal{binary: systemPrevPath(f.a.optDir)}).Error()
	r := f.result()
	if r == nil || r.Outcome != systemOutcomeRollbackFailed || !r.matches("stable", "v2", req.PromotedAt) || !strings.Contains(r.Reason, want) {
		t.Fatalf("result = %+v, want rollback-failed with %q", r, want)
	}
	bin, _ := os.ReadFile(systemBinaryPath(f.a.optDir))
	if !strings.Contains(string(bin), "carlos v2") {
		t.Fatal("the candidate was replaced")
	}
	if j, _ := readSystemJournal(f.a.optDir); j == nil {
		t.Fatal("the journal was closed")
	}
	if _, err := os.Stat(systemBinaryPath(f.a.optDir) + ".restore"); !os.IsNotExist(err) {
		t.Fatalf("a restore copy was made: %v", err)
	}
	joined := strings.Join(f.calls, "\n")
	if drains != 1 || strings.Count(joined, "systemctl stop carlos-adopt.timer") != 1 || strings.Count(joined, "systemctl restart carlos-edge") != 1 {
		t.Fatalf("the rollback disrupted the box (drains %d):\n%s", drains, joined)
	}
}

// recoveryOnArmedBox is a box rebooted with an apply of v2 interrupted
// after the install: v2 on disk, carlos.prev v1, the journal open, and
// host.env armed for PROXY protocol.
func recoveryOnArmedBox(t *testing.T) *applyFixture {
	t.Helper()
	f, _ := applyHappy(t)
	os.WriteFile(systemPrevPath(f.a.optDir), []byte("#!/bin/sh\necho carlos v1\n"), 0o755)
	os.WriteFile(systemBinaryPath(f.a.optDir), []byte("#!/bin/sh\necho carlos v2\n"), 0o755)
	writeJSONDurable(filepath.Join(systemRootDir(f.a.optDir), "journal.json"),
		systemJournal{Phase: systemPhaseInstalled, Target: "v2", PrevBuild: "v1", StartedAt: f.now}, 0o600)
	f.edgeStartedThisBoot = false
	armProxy(t, f.a.etcDir)
	return f
}

// TestRecoveryRefusesPrevWithoutFeature: `apply --recover` by the current
// binary (the unit's gate refused carlos.prev) refuses to restore a
// carlos.prev without the feature, exits non-zero, and leaves the current
// binary and the journal.
func TestRecoveryRefusesPrevWithoutFeature(t *testing.T) {
	f := recoveryOnArmedBox(t)
	answerVersionJSON(f, noFeatures)
	journal, _ := os.ReadFile(filepath.Join(systemRootDir(f.a.optDir), "journal.json"))
	err := f.a.Run(context.Background(), true)
	var refusal *proxyFeatureRefusal
	if !errors.As(err, &refusal) || refusal.binary != systemPrevPath(f.a.optDir) {
		t.Fatalf("recovery: %v", err)
	}
	bin, _ := os.ReadFile(systemBinaryPath(f.a.optDir))
	if !strings.Contains(string(bin), "carlos v2") {
		t.Fatal("the current binary was replaced")
	}
	if after, _ := os.ReadFile(filepath.Join(systemRootDir(f.a.optDir), "journal.json")); string(after) != string(journal) {
		t.Fatal("the journal changed")
	}
	if f.called("systemctl") {
		t.Fatalf("the refusal touched systemd: %v", f.calls)
	}
	if r := f.result(); r != nil {
		t.Fatalf("a result was written: %+v", r)
	}
}

// TestRecoveryRestoresPrevWithFeature: on the same armed box, a
// carlos.prev with the feature is restored as before.
func TestRecoveryRestoresPrevWithFeature(t *testing.T) {
	f := recoveryOnArmedBox(t)
	answerVersionJSON(f, func(string) (string, bool) { return proxyFeatureLine, true })
	if err := f.a.Run(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	bin, _ := os.ReadFile(systemBinaryPath(f.a.optDir))
	if !strings.Contains(string(bin), "carlos v1") {
		t.Fatal("carlos.prev not restored")
	}
	if !f.called("run carlos.prev version --json") {
		t.Fatalf("carlos.prev not asked: %v", f.calls)
	}
	if f.called("run carlos.restore") {
		t.Fatalf("the restore copy was run: %v", f.calls)
	}
}

// TestRestoreCopyCarriesPrevVerdict: the restore copy is never run; it
// carries the verdict of the carlos.prev it is a byte-for-byte copy of.
// Here the box's run rules refuse the copy under its own name, as guardRun
// does for carlos.restore when a raised moves floor is met only by a
// certified predecessor (allowed as carlos.prev, guardtransaction.go): the
// restore still goes through.
func TestRestoreCopyCarriesPrevVerdict(t *testing.T) {
	f := recoveryOnArmedBox(t)
	answerVersionJSON(f, func(string) (string, bool) { return proxyFeatureLine, true })
	run := f.a.ops.run
	f.a.ops.run = func(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
		if filepath.Base(name) == "carlos.restore" {
			f.calls = append(f.calls, "run carlos.restore "+strings.Join(args, " "))
			return "", errRootFloorHistory
		}
		return run(ctx, timeout, name, args...)
	}
	if err := f.a.Run(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	bin, _ := os.ReadFile(systemBinaryPath(f.a.optDir))
	if !strings.Contains(string(bin), "carlos v1") {
		t.Fatal("carlos.prev not restored")
	}
	if f.called("run carlos.restore") {
		t.Fatalf("the restore copy was run: %v", f.calls)
	}
}

// TestRestoreRefusesACopyWithoutFeature: the restore copy is checked again
// under the activation guard, just before its rename; a copy that is not
// the carlos.prev the guard passed, byte for byte, is not renamed in, is
// removed, and the journal stays.
func TestRestoreRefusesACopyWithoutFeature(t *testing.T) {
	f := recoveryOnArmedBox(t)
	answerVersionJSON(f, func(string) (string, bool) { return proxyFeatureLine, true })
	restore := systemBinaryPath(f.a.optDir) + ".restore"
	f.a.beforeSwap = func() {
		if err := os.WriteFile(restore, []byte("#!/bin/sh\necho carlos v0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	err := f.a.Run(context.Background(), true)
	var refusal *proxyFeatureRefusal
	if !errors.As(err, &refusal) || refusal.binary != systemBinaryPath(f.a.optDir)+".restore" {
		t.Fatalf("recovery: %v", err)
	}
	bin, _ := os.ReadFile(systemBinaryPath(f.a.optDir))
	if !strings.Contains(string(bin), "carlos v2") {
		t.Fatal("the copy was renamed in")
	}
	if _, err := os.Stat(systemBinaryPath(f.a.optDir) + ".restore"); !os.IsNotExist(err) {
		t.Fatalf("the restore copy was left behind: %v", err)
	}
	if j, _ := readSystemJournal(f.a.optDir); j == nil {
		t.Fatal("the journal was closed")
	}
}

func TestProxyAllowsPrevVerb(t *testing.T) {
	prev := "/opt/carlos/carlos.prev"
	for _, tc := range []struct {
		name  string
		args  []string
		armed bool
		out   string
		err   error
		want  int
		ran   bool
	}{
		{"not armed", []string{prev}, false, "carlos v0.34.49\n", nil, 0, false},
		{"armed, feature", []string{prev}, true, proxyFeatureLine, nil, 0, true},
		{"armed, no feature", []string{prev}, true, "carlos v0.34.49\n", nil, 1, true},
		{"armed, run fails", []string{prev}, true, "", errors.New("exit status 2"), 1, true},
		{"no path", nil, true, proxyFeatureLine, nil, 2, false},
		{"another path", []string{"/tmp/carlos"}, false, proxyFeatureLine, nil, 2, false},
		{"two paths", []string{prev, prev}, false, proxyFeatureLine, nil, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ran := false
			run := func(_ context.Context, binary string, args ...string) ([]byte, error) {
				ran = true
				if binary != prev || strings.Join(args, " ") != "version --json" {
					t.Fatalf("ran %s %v", binary, args)
				}
				return []byte(tc.out), tc.err
			}
			var logged []string
			logf := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
			sandbox := func(path string) error {
				if path != prev {
					t.Fatalf("sandbox asked about %s", path)
				}
				return nil
			}
			if got := proxyAllowsPrev(context.Background(), tc.args, prev, func() bool { return tc.armed }, sandbox, run, logf); got != tc.want {
				t.Fatalf("exit %d, want %d", got, tc.want)
			}
			if ran != tc.ran {
				t.Fatalf("ran %v, want %v", ran, tc.ran)
			}
			if tc.want == 1 && (len(logged) != 1 || logged[0] != (&proxyFeatureRefusal{binary: prev}).Error()) {
				t.Fatalf("logged %q", logged)
			}
		})
	}
}

// recoverUnitCommand is the recovery unit's ExecStart shell body.
func recoverUnitCommand(t *testing.T) string {
	t.Helper()
	raw, err := unitsFS.ReadFile("units/" + systemRecoverUnit)
	if err != nil {
		t.Fatal(err)
	}
	var command string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "ExecStart=") {
			command = strings.TrimSuffix(strings.TrimPrefix(line, "ExecStart=/bin/sh -c '"), "'")
		}
	}
	return command
}

// proxyRecoveryGate is the recovery unit's PROXY protocol gate.
const proxyRecoveryGate = " && /opt/carlos/carlos system proxy-allows-prev /opt/carlos/carlos.prev"

// TestRecoverUnitGatesPrev: the recovery unit runs carlos.prev only when
// the current binary's proxy-allows-prev passes it, inside the .prev
// condition chain, and runs the current binary's recovery when it fails.
func TestRecoverUnitGatesPrev(t *testing.T) {
	command := recoverUnitCommand(t)
	chain := strings.Index(command, "if [ -f /opt/carlos/system/router/journal.json ] && [ -x /opt/carlos/carlos.prev ]")
	gate := strings.Index(command, proxyRecoveryGate)
	then := strings.Index(command, "; then exec /opt/carlos/carlos.prev system apply --recover; fi;")
	if strings.Count(command, proxyRecoveryGate) != 1 || chain < 0 || !(chain < gate && gate < then) || strings.ContainsAny(command, "%$") {
		t.Fatalf("the recovery unit does not gate carlos.prev on proxy-allows-prev: %s", command)
	}
	for _, tc := range []struct {
		gate string // the stub's answer to proxy-allows-prev
		want string
	}{
		{"exit 0", "prev"},
		{"exit 1", "current"},
		{"exit 2", "current"},
	} {
		t.Run(tc.gate, func(t *testing.T) {
			root := t.TempDir()
			current, prev := filepath.Join(root, "current"), filepath.Join(root, "prev")
			receipt := filepath.Join(root, "receipt")
			// The current stub passes every other gate and answers the
			// proxy gate as told; asked to recover, it records itself.
			body := "#!/bin/sh\ncase \"$1 $2\" in\n'system proxy-allows-prev') " + tc.gate + ";;\n'system apply') echo current > '" + receipt + "';;\n*) exit 0;;\nesac\n"
			os.WriteFile(current, []byte(body), 0o755)
			os.WriteFile(prev, []byte("#!/bin/sh\ncase \"$1 $2\" in\n'system apply') echo prev > '"+receipt+"';;\n*) exit 0;;\nesac\n"), 0o755)
			cmd := strings.ReplaceAll(command, "/opt/carlos/carlos.prev", prev)
			cmd = strings.ReplaceAll(cmd, "/opt/carlos/carlos", current)
			for _, p := range []string{"/opt/carlos/system/guard/carlos", "/var/lib/carlos-claims/authority/exec/census.json", "/opt/carlos/system/guard/moves", "/data/.moves/floor.min-release", "/data/.moves/floor.json", "/opt/carlos/moves-floor.min-release", "/data/.moves/seeds-floor.min-release", "/data/.moves/seeds-floor.json", "/opt/carlos/seeds-floor.min-release"} {
				cmd = strings.ReplaceAll(cmd, p, filepath.Join(root, "absent", filepath.Base(p)))
			}
			journal := filepath.Join(root, "journal")
			os.WriteFile(journal, nil, 0o600)
			cmd = strings.ReplaceAll(cmd, "/opt/carlos/system/router/journal.json", journal)
			if out, err := exec.Command("/bin/sh", "-c", cmd).CombinedOutput(); err != nil {
				t.Fatalf("recovery: %v %s", err, out)
			}
			if b, _ := os.ReadFile(receipt); string(b) != tc.want+"\n" {
				t.Fatalf("recovery ran %q, want %s", b, tc.want)
			}
		})
	}
}

// TestGuardExecRecoveryPassesOverFeaturelessPrev: guard-exec recover and
// apply on a guarded box (the guard binary and its marker present, so the
// recovery unit never reaches proxy-allows-prev) choose carlos.prev only
// when the activation guard allows it, with or without a root moves
// floor, and run the current binary otherwise.
func TestGuardExecRecoveryPassesOverFeaturelessPrev(t *testing.T) {
	oldRun := func(_ context.Context, binary string, args ...string) ([]byte, error) {
		return []byte("carlos v0.34.49\n"), nil
	}
	newRun := func(_ context.Context, binary string, args ...string) ([]byte, error) {
		return []byte(proxyFeatureLine), nil
	}
	armed := func() bool { return true }
	for _, tc := range []struct {
		name     string
		mode     string
		journal  bool
		required bool
		run      func(context.Context, string, ...string) ([]byte, error)
		want     string // "current" or "prev"
	}{
		{"recover, featureless prev", "recover", true, false, oldRun, "current"},
		{"apply, featureless prev", "apply", true, false, oldRun, "current"},
		{"recover, prev with the feature", "recover", true, false, newRun, "prev"},
		{"recover, no journal", "recover", false, false, oldRun, "current"},
		{"recover under a moves floor, featureless prev", "recover", true, true, oldRun, "current"},
		{"recover under a moves floor, prev with the feature", "recover", true, true, newRun, "prev"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := t.TempDir()
			if tc.journal {
				os.MkdirAll(systemRootDir(opt), 0o755)
				writeJSONDurable(filepath.Join(systemRootDir(opt), "journal.json"), systemJournal{Phase: systemPhaseInstalled, Target: "v2", PrevBuild: "v1"}, 0o600)
			}
			var ran, ranArgs string
			asked := 0
			b := guardExecRouterBox{
				opt:       opt,
				rootMoves: func() (rootFloorIdentity, bool, error) { return rootFloorIdentity{}, tc.required, nil },
				journal: func(opt string) (bool, error) {
					_, err := os.Stat(filepath.Join(systemRootDir(opt), "journal.json"))
					return err == nil, nil
				},
				// The floor judge's own choice is prev whenever its reader
				// passes; the reader it is handed must carry the guard.
				withFloor: func(ctx context.Context, opt string, _ rootFloorIdentity, journal bool, prevAllowed func(context.Context, string) error, effect func(string) error) error {
					reader := guardPrevReader(func(context.Context, string) error { return nil }, prevAllowed)
					if journal && reader(ctx, systemPrevPath(opt)) == nil {
						return effect(systemPrevPath(opt))
					}
					return effect(systemBinaryPath(opt))
				},
				prevAllowed: func(ctx context.Context, prev string) error {
					asked++
					return proxyPrevAllowed(ctx, prev, armed, tc.run)
				},
				exec: func(path string, args []string) error {
					ran, ranArgs = path, strings.Join(args, " ")
					return nil
				},
				logf: t.Logf,
			}
			if err := guardExecRouter(context.Background(), tc.mode, b); err != nil {
				t.Fatal(err)
			}
			want := systemBinaryPath(opt)
			if tc.want == "prev" {
				want = systemPrevPath(opt)
			}
			wantArgs := "system apply"
			if tc.mode == "recover" {
				wantArgs += " --recover"
			}
			if ran != want || ranArgs != wantArgs {
				t.Fatalf("ran %s %q, want %s %q", ran, ranArgs, want, wantArgs)
			}
			if !tc.journal && asked != 0 {
				t.Fatal("asked carlos.prev with no journal open")
			}
		})
	}
}

// TestGuardBootJudgeRefusesFeaturelessPrev: under a root moves floor the
// real boot judge, given guardPrevReader, passes over a carlos.prev the
// activation guard refuses and falls back to the current binary through
// its own checks; with the guard allowing (or absent) it keeps carlos.prev.
func TestGuardBootJudgeRefusesFeaturelessPrev(t *testing.T) {
	f := rootMovesFloors{private: &rollbackMemory{files: map[string][]byte{}}, public: &rollbackMemory{files: map[string][]byte{}}, identity: rootFloorIdentity{Deployment: "d", Box: "b", Enrollment: "e"}}
	bound := moves.Floor{Min: 1, MinRelease: "v2.0.0"}
	if err := f.reconstruct(t.Context(), rootFloorReconstruction{Identity: f.identity, Floor: &bound, Source: "history", Digest: floorTestDigest, Authorization: floorTestAuthorization(t, f)}); err != nil {
		t.Fatal(err)
	}
	b := rootFloorBinary{Version: "v2.0.0", Protocol: 1, Digest: floorTestDigest}
	j := rootFloorJudge{floors: f, current: "current", prev: "prev", binary: func(string) (rootFloorBinary, error) { return b, nil }, idle: func(context.Context) error { return nil }}
	if err := j.judge(t.Context()); err != nil {
		t.Fatal(err)
	}
	gate := func(context.Context, string) error { return nil }
	idle := func(context.Context) error { return nil }
	refuse := func(_ context.Context, prev string) error { return &proxyFeatureRefusal{binary: prev} }
	allow := func(context.Context, string) error { return nil }
	for _, tc := range []struct {
		name  string
		guard func(context.Context, string) error
		want  string
	}{
		{"refused", refuse, "current"},
		{"allowed", allow, "prev"},
		{"no guard", nil, "prev"},
	} {
		got, err := rootFloorBootCandidate(t.Context(), j, true, guardPrevReader(gate, tc.guard), idle)
		if err != nil || got != tc.want {
			t.Fatalf("%s: got %q %v, want %s", tc.name, got, err, tc.want)
		}
	}
}
