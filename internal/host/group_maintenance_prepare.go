package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/safefile"
)

// Session Manager shells need not have sourced host.env. Use only the checked
// root file for store/channel selection and restart settings, never shell input.
func configureMaintenanceApplier(a *systemApplier, env map[string]string) error {
	os.Clearenv()
	for k, v := range env {
		if err := os.Setenv(k, v); err != nil {
			return err
		}
	}
	for k, v := range map[string]string{"PATH": "/usr/sbin:/usr/bin:/sbin:/bin", "HOME": "/root", "AWS_MAX_ATTEMPTS": "1", "AWS_RETRY_MODE": "standard"} {
		if err := os.Setenv(k, v); err != nil {
			return err
		}
	}
	if err := registerProductionLaunchVerifier(); err != nil {
		return err
	}
	channel, _ := systemChannel(os.Getenv)
	configured := productionSystemApplier(channel)
	configured.groupMaintenance = a.groupMaintenance
	configured.optDir, configured.dataDir, configured.etcDir = a.optDir, a.dataDir, a.etcDir
	*a = *configured
	return nil
}

func (cmd *groupMaintenanceCommand) localConfiguration(c *hostenv.GroupConfig) (map[string]string, error) {
	a := cmd.a
	b, err := a.maintenance().read(filepath.Join(a.etcDir, "carlos", "host.env"), a.maintenance().owner, 0600)
	if err != nil {
		return nil, fmt.Errorf("host.env: %w", err)
	}
	env, err := hostenv.Parse(b)
	if err != nil {
		return nil, errors.New("host.env does not parse")
	}
	if env[hostenv.BoxReference] != hostenv.GroupReference {
		return nil, hostenv.ErrGroupConfig
	}
	// Reuse boot's required settings and marker bindings without fetching SSM.
	checked, err := hostenv.AssembleGroup(env, nil, *c, c.QueueURL)
	if err != nil {
		return nil, err
	}
	if env["CARLOS_TERMINATION_QUEUE_URL"] != checked["CARLOS_TERMINATION_QUEUE_URL"] {
		return nil, hostenv.ErrGroupConfig
	}
	for k := range env {
		if strings.HasPrefix(k, "CARLOS_HOST_CLAIM") {
			return nil, hostenv.ErrGroupConfig
		}
	}
	if _, err := release.ParsePublicKey(env["CARLOS_RELEASE_PUBKEY"], "CARLOS_RELEASE_PUBKEY"); err != nil {
		return nil, err
	}
	if _, err := appconfig.ParsePrivateKey(env["CARLOS_SECRETS_KEY"], "CARLOS_SECRETS_KEY"); err != nil {
		return nil, err
	}
	if _, invalid := systemChannel(func(k string) string { return env[k] }); invalid != "" {
		return nil, errors.New("invalid system channel")
	}
	return env, nil
}

type maintenancePrepared struct {
	V               int     `json:"v"`
	Version         string  `json:"version"`
	ReleaseTag      string  `json:"release_tag"`
	ArtifactSHA256  string  `json:"artifact_sha256"`
	CachePath       string  `json:"cache_path"`
	CacheState      string  `json:"cache_state"`
	RequestWritten  bool    `json:"request_written"`
	OldBinarySHA256 string  `json:"old_binary_sha256"`
	ConfigCheck     string  `json:"config_check"`
	PreviousResult  *string `json:"previous_result"`
}

// One deadline covers configuration, store opening and both GETs while the
// command holds the apply lock. A slow artifact never gets a fresh budget.
const maintenancePrepareTimeout = 5 * time.Minute
const maintenancePreparePrefix = ".prepare-"

// Only MkdirTemp's decimal suffixes in the root-owned apply directory belong
// to prepare. The command holds the apply lock; no active preparation can race
// this sweep. Do not follow symlinks or touch another operation's scratch.
func sweepMaintenancePreparation(root string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		suffix, ok := strings.CutPrefix(entry.Name(), maintenancePreparePrefix)
		if !ok || !entry.IsDir() {
			continue
		}
		n, err := strconv.ParseUint(suffix, 10, 32)
		if err != nil || strconv.FormatUint(n, 10) != suffix {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func (cmd *groupMaintenanceCommand) apply(ctx context.Context, c *hostenv.GroupConfig) error {
	env, err := cmd.localConfiguration(c)
	if err != nil {
		return err
	}
	if cmd.configure != nil {
		if err := cmd.configure(cmd.a, env); err != nil {
			return err
		}
	}
	a := cmd.a
	return a.withSystemRelease(ctx, func(ctx context.Context) error { return a.runLocked(ctx, false, nil) })
}

func (cmd *groupMaintenanceCommand) prepare(ctx context.Context, c *hostenv.GroupConfig, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, maintenancePrepareTimeout)
	defer cancel()
	if err := sweepMaintenancePreparation(cmd.a.rootDir()); err != nil {
		return err
	}
	if !groupDigest(cmd.sha256) {
		return errors.New("invalid artifact digest")
	}
	env, err := cmd.localConfiguration(c)
	if err != nil {
		return err
	}
	if cmd.configure != nil {
		if err := cmd.configure(cmd.a, env); err != nil {
			return err
		}
	}
	a := cmd.a
	old, err := maintenanceBinaryDigest(systemBinaryPath(a.optDir))
	if err != nil {
		return err
	}
	store, pub, err := a.openStore(ctx)
	if err != nil {
		return err
	}
	l := systemLegForPreparation(store, pub, func(k string) string { return env[k] }, a.dataDir, a.optDir)
	l.platform = a.platform
	p, _, err := release.GetSystemPointer(ctx, l.store, l.pub, release.SystemComponentRouter, l.channel)
	if err != nil {
		return err
	}
	art, ok := p.Current.Artifacts[l.platform]
	if !ok || art.SHA256 != cmd.sha256 {
		return errors.New("pointer artifact does not match requested digest")
	}
	if !validSystemVersion(p.Current.Version) {
		return errors.New("invalid pointer version")
	}
	// groupReaderTargetAllowed is the fixed-reader automatic-update gate. This
	// group-only entry is the serialized operator's path; it has no cached fold
	// and cannot manufacture the operator's deployment-wide retirement evidence.
	// The promote's stamp, as the leg keys it (observe): root matches the
	// request against the pointer's Moved.
	pending := &systemPending{version: p.Current.Version, source: p.Current.Source, promotedAt: p.Moved(), artifact: art}
	prior, err := readSystemResult(a.optDir)
	if err != nil {
		return err
	}
	var previousResult *string
	completed := false
	if prior.matches(l.channel, pending.version, pending.promotedAt) {
		previousResult = &prior.Outcome
		completed = prior.Outcome == systemOutcomeApplied || prior.Outcome == systemOutcomeRolledBack || prior.Outcome == systemOutcomeRollbackFailed
	}
	// Root never feeds an agent path to fetch/writeRequest's ordinary mkdirs.
	// Work in root's private scratch, then publish with safefile's descriptor
	// traversal and private temporary files. Apply re-verifies the published copy.
	scratch, err := os.MkdirTemp(a.rootDir(), maintenancePreparePrefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	l.dataDir = scratch
	cache := systemCachePath(scratch, pending.version)
	if err := os.MkdirAll(filepath.Dir(cache), 0700); err != nil {
		return err
	}
	src, err := openBeneath(a.dataDir, systemCacheParts(pending.version)...)
	if err == nil {
		defer src.Close()
		if err := writeDurable(cache, 0600, func(w io.Writer) error { _, err := io.Copy(w, io.LimitReader(src, systemArtifactLimit+1)); return err }); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := l.fetch(ctx, pending); err != nil {
		return err
	}
	if !systemCacheHolds(cache, art.SHA256) {
		return errors.New("cached artifact digest mismatch")
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	dst := systemCachePath(a.dataDir, pending.version)
	if err := safefile.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	if err := copyFileDurable(cache, dst, 0644); err != nil {
		return err
	}
	if !completed {
		if err := l.writeRequest(pending, a.ops.now()); err != nil {
			return err
		}
		if err := copyFileDurable(systemRequestPath(scratch), systemRequestPath(a.dataDir), 0644); err != nil {
			return err
		}
	}
	result := maintenancePrepared{V: 1, Version: p.Current.Version, ReleaseTag: p.Current.ReleaseTag, ArtifactSHA256: art.SHA256, CachePath: dst, CacheState: "verified", RequestWritten: !completed, OldBinarySHA256: old, ConfigCheck: "valid", PreviousResult: previousResult}
	b, err := json.Marshal(result)
	if err != nil {
		return err
	}
	if len(b)+1 > 8192 {
		return errors.New("prepare result exceeds 8192 bytes")
	}
	_, err = out.Write(append(b, '\n'))
	return err
}

// Apply reports a completed failure rollback as an error. The attended
// rollback command alone translates that specific completion into success.
type systemRollbackCompleted struct{ target, reason string }

func (e *systemRollbackCompleted) Error() string {
	return fmt.Sprintf("system apply: %s rolled back: %s", e.target, e.reason)
}

func (cmd *groupMaintenanceCommand) rollback(ctx context.Context, c *hostenv.GroupConfig) error {
	a := cmd.a
	if err := a.requireGroupMaintenance("check"); err != nil {
		return err
	}
	g := a.maintenance()
	raw, err := g.read(filepath.Join(g.dir, "permit.json"), g.owner, 0600)
	if err != nil {
		return err
	}
	p, err := a.validateMaintenancePermit(raw, c)
	if err != nil {
		return err
	}
	// R12 binds the return to the apply transaction, even across CLI processes.
	appliedAction, err := g.read(filepath.Join(g.dir, "used-"+p.Transaction+"-apply"), g.owner, 0600)
	if err != nil || string(appliedAction) != "consumed\n" {
		return errGroupMaintenance
	}
	// Check both slots before consuming, clearing admission, staging or executing.
	if p.Action != "rollback" || !groupArtifactHolds(systemPrevPath(a.optDir), p.OldSHA256) || !groupArtifactHolds(systemBinaryPath(a.optDir), p.NewSHA256) {
		return errGroupMaintenance
	}
	if j, err := readSystemJournal(a.optDir); err != nil {
		return err
	} else if j != nil {
		return errors.New("unfinished apply requires recovery")
	}
	env, err := cmd.localConfiguration(c)
	if err != nil {
		return err
	}
	if cmd.configure != nil {
		if err := cmd.configure(a, env); err != nil {
			return err
		}
	}
	return a.withSystemRelease(ctx, func(ctx context.Context) error { return a.runLocked(ctx, false, a.rollbackCompletedApply) })
}

func (a *systemApplier) rollbackCompletedApply(ctx context.Context) error {
	// The activation guard (edge PPv2 spec §7.3) first, before groupTarget
	// consumes the permit and clears the hairpin, and before anything is
	// staged, begun or journaled: on a box armed for PROXY protocol, a
	// carlos.prev without ingress-proxy-v2 is refused with no journal
	// written and nothing drained or quiesced. rollback checked both slots'
	// digests before taking the lock, so the binary asked is the permit's.
	if err := a.requireFeatures(ctx, systemPrevPath(a.optDir)); err != nil {
		return err
	}
	if err := a.groupTarget(systemPrevPath(a.optDir), true); err != nil {
		return err
	}
	previous, err := a.restoreVersion()
	if err != nil {
		return err
	}
	if !validSystemVersion(previous) {
		return errors.New("previous artifact version unavailable")
	}
	current := a.onDiskBuild(ctx)
	applied, err := readSystemApplied(a.optDir)
	if err != nil {
		return err
	}
	result, err := readSystemResult(a.optDir)
	if err != nil {
		return err
	}
	if applied == nil || applied.Version != current || result == nil || result.Outcome != systemOutcomeApplied || result.Version != current || result.Channel != a.channel {
		return errors.New("completed apply record required")
	}
	newDir, prevDir := filepath.Join(a.stagingDir(), "new"), filepath.Join(a.stagingDir(), "prev")
	_, newUnits, err := a.stagePlan(ctx, systemBinaryPath(a.optDir), newDir)
	if err != nil {
		return err
	}
	_, prevUnits, err := a.stagePlan(ctx, systemPrevPath(a.optDir), prevDir)
	if err != nil {
		return err
	}
	if err := a.beginExecutableChange(ctx, previous, result.PromotedAt); err != nil {
		return err
	}
	j := systemJournal{Phase: systemPhaseInstalled, Target: current, PromotedAt: result.PromotedAt, PrevBuild: previous, UnitsAdded: unitsMinus(newUnits, prevUnits), UnitsRemoved: unitsMinus(prevUnits, newUnits), StartedAt: a.ops.now().UTC()}
	if err := a.journal(j); err != nil {
		return err
	}
	req := systemRequest{Version: current, PromotedAt: result.PromotedAt}
	err = a.rollback(ctx, req, "operator rollback", &j)
	var completed *systemRollbackCompleted
	if !errors.As(err, &completed) {
		return err
	}
	return writeJSONDurable(a.file("applied.json"), systemApplied{Version: previous, Channel: a.channel, At: a.ops.now().UTC()}, 0644)
}
