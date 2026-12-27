package host

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/version"
)

// The activation guard (edge PPv2 spec §7.3). A box whose host.env carries
// CARLOS_INGRESS_PROXY_SOURCES has an edge that parses PROXY protocol from
// its load balancer; once the load balancer sends the header, a build whose
// edge cannot parse it answers every connection with a 400 or a TLS error
// and fails its health checks. So such a box activates no binary that does
// not report the ingress-proxy-v2 feature in `carlos version --json`, on
// every activation path, before that path changes anything: apply and
// install-channel (stageCandidate), the operator's rollback
// (rollbackCompletedApply), apply's own rollback (rollback), boot and
// failure recovery (recoverIfNeeded, and the recovery unit's
// proxy-allows-prev gate), and the restore copy just before its rename
// (restoreFiles). A box without the key never runs the check.

// ingressProxyFeature is the feature the guard asks a binary for.
const ingressProxyFeature = version.FeatureIngressProxyV2

// proxyFeatureRefusal is the guard's refusal of binary.
type proxyFeatureRefusal struct{ binary string }

func (e *proxyFeatureRefusal) Error() string {
	return "this box parses PROXY protocol from its load balancer (CARLOS_INGRESS_PROXY_SOURCES is set); " + e.binary +
		" does not, so it cannot run here. Roll forward, or to a build at or above the first one with ingress-proxy-v2."
}

// binaryHasFeature runs `<binary> version --json` and reports whether its
// output is one JSON object whose features list names feature. A binary
// older than the list prints its bare `carlos <build>` line for any flag
// (versionCommand's DefaultOn), which is not JSON, so it has no feature; a
// run that fails has none either.
func binaryHasFeature(ctx context.Context, run func(ctx context.Context, binary string, args ...string) ([]byte, error), binary, feature string) bool {
	features, ok := binaryFeatures(ctx, run, binary)
	return ok && slices.Contains(features, feature)
}

// binaryFeatures is binaryHasFeature's one run: the features binary
// reports, and false when the run fails or its output is not one JSON
// object.
func binaryFeatures(ctx context.Context, run func(ctx context.Context, binary string, args ...string) ([]byte, error), binary string) ([]string, bool) {
	out, err := run(ctx, binary, "version", "--json")
	if err != nil {
		return nil, false
	}
	var v struct {
		Features []string `json:"features"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &v); err != nil {
		return nil, false
	}
	return v.Features, true
}

// proxyKeySet is the guard's own reading of CARLOS_INGRESS_PROXY_SOURCES:
// any value but empty or whitespace arms it, whether or not it parses. A
// value the edge refuses still means the box was set up for PROXY protocol
// (its vN edge will not start on it), so the guard fails closed rather than
// allow a build below vN back. proxySourcesSet, which needs a value that
// parses, stays the edge trust routes' predicate.
func proxyKeySet(getenv func(string) string) bool {
	return strings.TrimSpace(getenv("CARLOS_INGRESS_PROXY_SOURCES")) != ""
}

// proxyGuardArmed is whether the guard applies: proxyKeySet on the process
// environment (the system units load host.env; group maintenance and
// member boot pass its values in), or on host.env itself, read from disk
// so that a run without the file in its environment (a recovery run by
// hand) is guarded too. A host.env that exists but cannot be read arms the
// guard: not knowing restricts activation (a binary with the feature still
// passes); it does not lift the guard. No file is no key.
func proxyGuardArmed(getenv func(string) string, readHostEnv func() (func(string) string, error)) bool {
	if getenv != nil && proxyKeySet(getenv) {
		return true
	}
	if readHostEnv == nil {
		return false
	}
	fileEnv, err := readHostEnv()
	if err != nil {
		return true
	}
	return proxyKeySet(fileEnv)
}

// productionProxyArmed is proxyGuardArmed for a root process outside an
// applier: its own environment and /etc/carlos/host.env, read through the
// exec-sandbox reader's protected open (sandboxHostEnvironment): no symlink
// at any component, non-blocking, a regular file only, bounded. Anything
// else is an error, which arms the guard.
func productionProxyArmed() bool {
	return proxyGuardArmed(os.Getenv, sandboxHostEnvironment)
}

// proxyPrevAllowed is the guard for a predecessor outside an applier (the
// recovery unit's gate and guard-exec's choice of carlos.prev): nil when
// the box is not armed, without running anything, or when prev reports
// the feature; otherwise the refusal.
func proxyPrevAllowed(ctx context.Context, prev string, armed func() bool, run func(ctx context.Context, binary string, args ...string) ([]byte, error)) error {
	if !armed() || binaryHasFeature(ctx, run, prev, ingressProxyFeature) {
		return nil
	}
	return &proxyFeatureRefusal{binary: prev}
}

// proxyArmedHere is proxyGuardArmed for this applier: its process
// environment seam (os.Getenv in production, nil in tests) and the host.env
// under its etcDir, through the same protected reader
// (sandboxHostEnvironmentAt).
func (a *systemApplier) proxyArmedHere() bool {
	var read func() (func(string) string, error)
	if a.etcDir != "" {
		read = func() (func(string) string, error) {
			return sandboxHostEnvironmentAt(filepath.Join(a.etcDir, "carlos", "host.env"))
		}
	}
	return proxyGuardArmed(a.proxyEnv, read)
}

// requiredFeatures is what this box asks of every binary it activates, in
// order: ingress-proxy-v2 when it is armed for PROXY protocol, then
// what its storage generations floors ask for (genfloor.go):
// replica-generations-1, and on a single box replica-generations-single-1
// too. Empty, the guards do not apply.
func (a *systemApplier) requiredFeatures() []string {
	var required []string
	if a.proxyArmedHere() {
		required = append(required, ingressProxyFeature)
	}
	return append(required, a.generationsRequiredHere()...)
}

// featureRefusal is the refusal of binary for lacking feature.
func featureRefusal(feature, binary string) error {
	if feature == generationsFeature || feature == generationsSingleFeature {
		return &generationsFeatureRefusal{binary: binary, single: feature == generationsSingleFeature}
	}
	return &proxyFeatureRefusal{binary: binary}
}

// requireFeatures is the activation guard for binary: nil on a box where
// no guard is armed (requiredFeatures), without running anything;
// otherwise nil only when binary reports every required feature, asked
// the way the box runs every binary it activates (guardRun, bounded by
// systemVersionWait), and the refusal for the first it lacks. The
// exec-sandbox rule comes first, so a binary it refuses is never run.
func (a *systemApplier) requireFeatures(ctx context.Context, binary string) error {
	_, err := a.featureDigest(ctx, binary)
	return err
}

// featureDigest is requireFeatures that also returns the "sha256:<hex>" of
// the bytes it found the features in ("" when the box is not armed). The
// file is hashed before and after the run, and must not change between.
func (a *systemApplier) featureDigest(ctx context.Context, binary string) (string, error) {
	required := a.requiredFeatures()
	if len(required) == 0 {
		return "", nil
	}
	if err := a.sandboxAllows(binary); err != nil {
		return "", err
	}
	refused := featureRefusal(required[0], binary)
	before, err := fileSHA256(binary)
	if err != nil {
		return "", refused
	}
	run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		out, err := a.guardRun(ctx, systemVersionWait, name, args...)
		return []byte(out), err
	}
	features, ok := binaryFeatures(ctx, run, binary)
	for _, feature := range required {
		if !ok || !slices.Contains(features, feature) {
			return "", featureRefusal(feature, binary)
		}
	}
	if after, err := fileSHA256(binary); err != nil || after != before {
		return "", refused
	}
	return before, nil
}

// requirePrevFeatures is the guard on carlos.prev for rollback and
// recovery, before either changes anything. It records the digest of the
// carlos.prev it passed, for restoreCopyAllowed.
func (a *systemApplier) requirePrevFeatures(ctx context.Context) error {
	a.proxyPrevDigest = ""
	digest, err := a.featureDigest(ctx, systemPrevPath(a.optDir))
	if err != nil {
		return err
	}
	a.proxyPrevDigest = digest
	return nil
}

// restoreCopyAllowed is the guards' last word on the restore copy, just
// before its rename: on a box with either guard armed the copy must be byte for byte the
// carlos.prev requirePrevFeatures passed in this run. The copy is never run
// itself: the box's rules run carlos.prev under its own name (a certified
// predecessor below a raised moves floor, say), and its identical copy
// carries that verdict rather than being judged again under another name.
func (a *systemApplier) restoreCopyAllowed(restore string) error {
	required := a.requiredFeatures()
	if len(required) == 0 {
		return nil
	}
	refused := featureRefusal(required[0], restore)
	if a.proxyPrevDigest == "" {
		return refused
	}
	if digest, err := fileSHA256(restore); err != nil || digest != a.proxyPrevDigest {
		return refused
	}
	return nil
}

// RunSystemProxyAllowsPrev is `carlos system proxy-allows-prev
// /opt/carlos/carlos.prev`: the recovery unit's gate on running
// carlos.prev, the same shape as exec-sandbox-allows-prev. Exit 0 when the
// box is not armed for PROXY protocol, without running or reading anything
// more, or when carlos.prev passes the exec-sandbox rule and reports
// ingress-proxy-v2; 1 when it is armed and carlos.prev does not, or the
// exec-sandbox rule refuses it (then it is never run); 2 for any other
// arguments. Any non-zero exit makes the unit run the current binary's
// recovery, which refuses the same carlos.prev itself.
func RunSystemProxyAllowsPrev(args []string) {
	run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		out, err := productionSysOps().run(ctx, systemVersionWait, name, args...)
		return []byte(out), err
	}
	os.Exit(proxyAllowsPrevAt(context.Background(), args, "/opt/carlos/carlos.prev", "/etc/carlos/host.env", os.Getenv, run, log.Printf))
}

// proxyAllowsPrevAt is the verb as production wires it, over the
// predecessor and host.env paths: arming from the process environment and
// host.env, and the exec-sandbox rule (sandboxAllowsPrev), both through the
// protected host.env reader.
func proxyAllowsPrevAt(ctx context.Context, args []string, prev, hostEnvPath string, getenv func(string) string, run func(ctx context.Context, binary string, args ...string) ([]byte, error), logf func(string, ...any)) int {
	hostEnv := func() (func(string) string, error) { return sandboxHostEnvironmentAt(hostEnvPath) }
	armed := func() bool { return proxyGuardArmed(getenv, hostEnv) }
	sandbox := func(path string) error { return sandboxAllowsPrev(hostEnv, path) }
	return proxyAllowsPrev(ctx, args, prev, armed, sandbox, run, logf)
}

// proxyAllowsPrev is the verb with its seams: the one path it accepts,
// whether the box is armed, the exec-sandbox rule, how a binary is run,
// and where a refusal is logged. On an armed box the exec-sandbox rule
// comes first, so a predecessor it refuses is never run.
func proxyAllowsPrev(ctx context.Context, args []string, prev string, armed func() bool, sandbox func(string) error, run func(ctx context.Context, binary string, args ...string) ([]byte, error), logf func(string, ...any)) int {
	if len(args) != 1 || args[0] != prev {
		logf("usage: carlos system proxy-allows-prev %s", prev)
		return 2
	}
	if !armed() {
		return 0
	}
	if err := sandbox(prev); err != nil {
		logf("%s: %v; not running it", prev, err)
		return 1
	}
	if err := proxyPrevAllowed(ctx, prev, func() bool { return true }, run); err != nil {
		logf("%v", err)
		return 1
	}
	return 0
}
