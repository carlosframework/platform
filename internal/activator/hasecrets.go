package activator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/release"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/registry"
)

// Region HA P1a, the instance's secrets (spec §8.2, r2.3, r3.8). An HA
// host's CARLOS_ADMIN_TOKEN and CARLOS_INSTANCE_KEY travel in its env file,
// which publishes as the files manifest's sealed env item (durability 3a),
// so any box that wakes the host next restores the same pair. Two rules
// keep them one pair:
//
//   - one mint decision (mintGuardFor) inside every producer of either
//     secret, asked in its missing-secret branch at the moment it would
//     mint (final review F2): once the host's files manifest exists,
//     nothing is minted, whatever an earlier read of the env saw. A
//     manifest is written only with the env acknowledged (below), so an
//     env without the pair beside one is a lost or damaged env, and a new
//     pair minted there would fork the instance's secrets. The launch is
//     deferred instead (ErrInstanceKeyDeferred).
//   - before every launch of an HA host, retries included, the launch's
//     env is read once (captureLaunchEnv), those bytes are the sealed env
//     item of the manifest last committed (haSecretsReady), or are published and
//     the commit acknowledged first, and the launch is handed the env
//     parsed from those same bytes, never a later read (launchEnvLayer).
//     A launch whose publish fails, or whose env changed under its
//     publish, fails; the app never starts with a secret no other box
//     could restore.
//
// On a first wake no manifest exists, so the launch's own ensure calls
// mint both, and haSecretsReady's publish (the env, the empty files tree
// and the wake state) writes the first manifest. A crash between the two
// leaves an unpublished pair on disk and no manifest: the restore that
// follows sets the env aside, and the next launch mints a new pair.

// haLaunchHooks are an HA launch's test seams: afterGate runs before
// either producer; afterPublish once the launch's env is acknowledged,
// before the launch is handed it.
var haLaunchHooks struct {
	afterGate, afterPublish func()
}

// haSecretsBudget bounds the gate's manifest read and the publish, on a
// launch path that has no context of its own (prepare).
const haSecretsBudget = 30 * time.Second

// haHostNow is the HA classification a launch acts on: the one this
// backend's Acquire recorded for the host's current wake, else the record
// facts (isHA).
func (b *ExecBackend) haHostNow(ctx context.Context, rt registry.Route) (bool, error) {
	if rt.IsDemo() {
		return false, demoDataShape(rt)
	}
	if s, ok := b.haWakes.get(rt.Host); ok {
		return s.ha, nil
	}
	_, ha, err := b.isHA(ctx, rt)
	return ha, err
}

// mintGuard is a producer's last word before it mints a missing secret,
// asked in its missing-secret branch with the variable it would mint
// ("CARLOS_ADMIN_TOKEN" or InstanceKeyVar): nil lets the mint go ahead; an
// error refuses it, and nothing is written. A nil mintGuard always mints
// (a host that is neither HA nor escrowed).
type mintGuard func(name string) error

// mintGuardFor is the one mint decision for rt's secrets. For an HA host
// (r2.3, final review F2), a guard that refuses with
// ErrInstanceKeyDeferred while the host's files manifest exists, and lets
// the mint go ahead only while it does not, whatever the name. For an
// eligible host (escrow.go): on a box that is ready, a guard that reads the
// bucket's manifest when a producer would mint (never the ledger) and
// refuses, wrapping ErrInstanceKeyDeferred, when the escrowed env holds
// the name; on a box that is not ready, one that refuses every mint
// (ErrEscrowNotReady). nil for any other host. No guard reads the env:
// the producer asks it only once its own read found the secret missing.
// The manifest is read at most once per guard, and only when a producer
// would mint.
func (b *ExecBackend) mintGuardFor(ctx context.Context, rt registry.Route) (mintGuard, error) {
	return b.mintGuardWith(ctx, rt, false)
}

// mintGuardWith is mintGuardFor with the escrow's read chosen: fresh false
// shares the read of the launch preparation in progress (escrowPrep);
// fresh true, for a mint outside a launch (the backfill), reads the bucket
// itself.
func (b *ExecBackend) mintGuardWith(ctx context.Context, rt registry.Route, fresh bool) (mintGuard, error) {
	ha, err := b.haHostNow(ctx, rt)
	if err != nil {
		return nil, fmt.Errorf("refusing to mint: %w", err)
	}
	return b.mintGuardAs(ctx, rt, ha, fresh), nil
}

// mintGuardAs is mintGuardWith on an HA classification already made.
func (b *ExecBackend) mintGuardAs(ctx context.Context, rt registry.Route, ha, fresh bool) mintGuard {
	switch {
	case ha:
		return b.haMintGuard(ctx, rt)
	case b.escrowEligible(rt):
		return b.escrowMintGuard(ctx, rt, fresh)
	}
	return nil
}

// haMintGuard is an HA host's guard (mintGuardFor): it refuses while the
// host's files manifest exists, read from the wake's publisher when there
// is one (no request), and ignores the name.
func (b *ExecBackend) haMintGuard(ctx context.Context, rt registry.Route) mintGuard {
	var (
		once    sync.Once
		verdict error
	)
	return func(string) error {
		once.Do(func() {
			found, err := b.haManifestFound(ctx, rt)
			switch {
			case err != nil:
				verdict = fmt.Errorf("refusing to mint: read the files manifest: %w", err)
			case found:
				verdict = fmt.Errorf("%w: the host's files manifest exists and its env file lacks CARLOS_ADMIN_TOKEN or %s, so nothing is minted beside it", ErrInstanceKeyDeferred, InstanceKeyVar)
			}
		})
		return verdict
	}
}

// ensureAdminTokenFor is the launch paths' admin token producer for rt on
// p's layout, with the host's mint decision inside it (mintGuardFor). For
// an eligible host it begins the launch's preparation (escrowPrep: the one
// bucket read the restore and both producers share) and first restores,
// from the bucket, whichever escrowed file is missing
// (restoreEscrowIfMissing): every launch path comes here before it reads
// the env.
func (b *ExecBackend) ensureAdminTokenFor(ctx context.Context, rt registry.Route, p instancePaths) error {
	ha, err := b.haHostNow(ctx, rt)
	if err != nil {
		return fmt.Errorf("refusing to mint: %w", err)
	}
	if !ha && b.escrowEligible(rt) {
		b.beginPrep(rt.Host)
		if err := b.restoreEscrowIfMissing(ctx, rt, p); err != nil {
			return err
		}
	}
	return ensureAdminToken(p.dataDir, rt.Host+".env", p.layout == LayoutNested, b.mintGuardAs(ctx, rt, ha, false))
}

// capturedEnv is a launch's env files, read once: the own file's bytes,
// and the env and key layer parsed from that same read.
type capturedEnv struct {
	own   []byte
	env   map[string]string
	layer instancekey.Layer
}

// captureLaunchEnv reads rt's own env file and its rendered configuration
// once, beneath the row's data directory on either layout (no link
// followed, no FIFO waited on, at most haEnvReadLimit), and parses the
// launch's env from those bytes. An own file that is absent is an error:
// the launch's producers have just written it.
func (b *ExecBackend) captureLaunchEnv(rt registry.Route) (capturedEnv, error) {
	p := b.pathsFor(rt)
	read := func(path string) ([]byte, error) {
		return instancefs.ReadBeneathLimit(filepath.Dir(path), filepath.Base(path), haEnvReadLimit)
	}
	own, err := read(p.envFile)
	if err != nil {
		return capturedEnv{}, fmt.Errorf("read env file: %w", err)
	}
	cfg, err := read(p.configEnv)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return capturedEnv{}, fmt.Errorf("read config env file: %w", err)
	}
	cfgEnv, ownEnv := parseEnvBytes(cfg), parseEnvBytes(own)
	_, layer := instancekey.Effective(cfgEnv, ownEnv)
	return capturedEnv{own: own, env: mergeEnv(cfgEnv, ownEnv), layer: layer}, nil
}

// launchEnvLayer is a launch's env and the layer its key came from
// (instanceEnvLayer's answer). For an HA host the env is captured once,
// those bytes are published and acknowledged (haSecretsReady), and the
// env parsed from them is the one returned: a replacement of the file
// after the read is never what the launch is handed. An eligible host's
// takes the same capture into its escrow (escrowedLaunchEnv). Any other
// host's is instanceEnvLayer, unchanged.
func (b *ExecBackend) launchEnvLayerForMode(ctx context.Context, rt registry.Route) (map[string]string, instancekey.Layer, error) {
	ha, err := b.haHostNow(ctx, rt)
	if err != nil {
		return nil, instancekey.LayerNone, fmt.Errorf("secrets for %s: %w", rt.Host, err)
	}
	if !ha {
		if b.escrowEligible(rt) {
			return b.escrowedLaunchEnv(ctx, rt)
		}
		return b.instanceEnvLayer(rt)
	}
	c, err := b.captureLaunchEnv(rt)
	if err != nil {
		return nil, instancekey.LayerNone, fmt.Errorf("secrets for %s: %w", rt.Host, err)
	}
	if err := b.haSecretsReady(ctx, rt, c.own); err != nil {
		return nil, instancekey.LayerNone, fmt.Errorf("secrets for %s: %w", rt.Host, err)
	}
	if haLaunchHooks.afterPublish != nil {
		haLaunchHooks.afterPublish()
	}
	return c.env, c.layer, nil
}

// haPublisherNow is the files publisher a launch of rt publishes through:
// the one this wake's restore opened for the entry (wakeFiles), else the
// awake entry's own (a generation start). Nil when there is neither.
func (b *ExecBackend) haPublisherNow(host string) *hostFiles {
	if f, ok := b.wakeFiles(host); ok {
		return f
	}
	if b.entryFiles != nil {
		return b.entryFiles(host)
	}
	return nil
}

// haManifestFound reports whether rt's files manifest exists, from the
// publisher this wake already holds, else by one read, both decoded the
// same way: into a zero manifest, so a body without a version (or with a
// null one) reads as version 0 and is never the placeholder (no default
// is filled in, unlike baselineManifest's). One manifest answers false as
// no manifest does: the
// placeholder a storage generations files fence creates over an empty
// tree (fencePlaceholder; region HA storage generations §7,
// hostfiles.FenceManifest). Its seq is 0, so no publisher ever committed
// to it (every stage and delete takes a sequence number, and a fence
// keeps the seq it found), and no launch was ever handed a secret beside
// it.
//
// A writer of the bucket can make a manifest look like that placeholder
// by overwriting it, and so make the next wake mint a new pair. That is
// no new power: such a writer is a box of the deployment, which already
// holds the secrets key and can publish a sealed env of its choosing,
// and the overwritten manifest stays in the bucket's versions.
func (b *ExecBackend) haManifestFound(ctx context.Context, rt registry.Route) (bool, error) {
	var base hostfiles.Baseline
	if f := b.haPublisherNow(rt.Host); f != nil {
		base = f.pub.Baseline()
	} else {
		if b.FilesStore == nil {
			return false, errors.New("no files store configured")
		}
		body, etag, err := b.FilesStore.Get(ctx, hostfiles.ManifestKey(b.filesPrefix(rt.Host)))
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return false, err
		default:
			base = hostfiles.Baseline{Found: true, Body: body, ETag: etag}
		}
	}
	if !base.Found {
		return false, nil
	}
	var m hostfiles.Manifest
	if err := json.Unmarshal(base.Body, &m); err != nil {
		return false, fmt.Errorf("the files manifest: %w", err)
	}
	return !fencePlaceholder(m), nil
}

// fencePlaceholder reports the manifest a files fence's create writes
// over an empty tree, and a later fence's re-stamp of it: this binary's
// version, a lock generation, seq 0, and no entry, platform item or
// origin.
func fencePlaceholder(m hostfiles.Manifest) bool {
	return m.V == hostfiles.ManifestVersion && m.LockGeneration > 0 && m.Seq == 0 &&
		len(m.Entries) == 0 && len(m.Platform) == 0 && len(m.Origins) == 0
}

// haSecretsReady is the step between an HA host's ensure calls and its
// launch: nil once env, the bytes the launch captured, is the plaintext of
// the sealed env item of the manifest last committed (its keyed digest).
// Otherwise it publishes the platform items (the sealed trio and the wake
// state) through the wake's or the entry's publisher, or a publisher of
// its own when there is neither (one read), waits for the commit, and
// checks again: an env file
// that changed after the capture is committed as other bytes, and fails
// the launch. A box with no escrow key (EscrowKeys) publishes nothing and
// fails the launch. Every error fails the launch. The caller has
// classified rt HA (launchEnvLayer).
func (b *ExecBackend) haSecretsReady(ctx context.Context, rt registry.Route, env []byte) error {
	f := b.haPublisherNow(rt.Host)
	own := false
	if f == nil {
		if b.FilesStore == nil {
			return errors.New("publish the host's secrets: no files store configured")
		}
		if _, err := b.sealerFor(rt); err != nil {
			return fmt.Errorf("publish the host's secrets: %w", err)
		}
		pub, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
		if err != nil {
			return fmt.Errorf("publish the host's secrets: %w", err)
		}
		if f, err = b.newHostFiles(rt, pub); err != nil {
			return fmt.Errorf("publish the host's secrets: %w", err)
		}
		own = true
	}
	// Validate all local secrets even when the env already matches: a
	// divergent trio or a persistent conflict marker must still refuse.
	if err := f.PublishPlatformNow(ctx); err != nil {
		return fmt.Errorf("publish the host's secrets: %w", err)
	}
	ok, err := f.envAcknowledged(env)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("publish the host's secrets: the env file changed while it was published")
	}
	if own {
		// The wake's entry continues from the manifest this read or
		// committed (openHostFiles), with no second read.
		b.haWakes.setFiles(rt.Host, f)
	}
	return nil
}

// envAcknowledged reports whether env, the bytes a launch captured, are
// the sealed env item of the manifest f last committed (its keyed digest
// of the plaintext). It reads no file and no object.
func (f *hostFiles) envAcknowledged(env []byte) (bool, error) {
	base := f.pub.Baseline()
	if !base.Found {
		return false, nil
	}
	var m hostfiles.Manifest
	if err := json.Unmarshal(base.Body, &m); err != nil {
		return false, fmt.Errorf("the committed files manifest: %w", err)
	}
	return hostfiles.SealedAcknowledged(m, hostfiles.SealedEnvItem, env, f.seal), nil
}

// entryFilesUser is the Backend capability New hands the service's entry
// lookup to, so a launch while the host is awake publishes through the
// entry's own publisher: a second publisher on the prefix would supersede
// it.
type entryFilesUser interface {
	useEntryFiles(func(host string) *hostFiles)
}

func (b *ExecBackend) useEntryFiles(f func(host string) *hostFiles) { b.entryFiles = f }

func (b *SplitBackend) useEntryFiles(f func(host string) *hostFiles) {
	for _, half := range []Backend{b.Exec, b.Unit} {
		if u, ok := half.(entryFilesUser); ok {
			u.useEntryFiles(f)
		}
	}
}

// entryFilesFor is the awake (or waking) entry's files publisher for host,
// nil when it has none.
func (a *Service) entryFilesFor(host string) *hostFiles {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.entries[host]; e != nil {
		return e.files
	}
	return nil
}

// escrowedScheduledTokener is the Backend capability ServeScheduled asks
// after a tick's wake (ExecBackend's; SplitBackend dispatches it).
type escrowedScheduledTokener interface {
	escrowedScheduledToken(ctx context.Context, rt registry.Route) (token string, escrowed bool, err error)
}

// escrowedScheduledToken is the CARLOS_ADMIN_TOKEN of a host whose secrets
// are escrowed (HA, or eligible for escrow) as its env file holds it now,
// after the wake that restored or minted it. escrowed is false, and
// nothing is read, for any other host.
func (b *ExecBackend) escrowedScheduledToken(ctx context.Context, rt registry.Route) (string, bool, error) {
	escrowed, err := b.SecretsEscrowed(ctx, rt)
	if err != nil || !escrowed {
		return "", escrowed, err
	}
	p := b.pathsFor(rt)
	raw, err := instancefs.ReadBeneathLimit(filepath.Dir(p.envFile), filepath.Base(p.envFile), haEnvReadLimit)
	if err != nil {
		return "", true, fmt.Errorf("read the instance token: %w", err)
	}
	tok := parseEnvBytes(raw)["CARLOS_ADMIN_TOKEN"]
	if tok == "" {
		return "", true, errors.New("no CARLOS_ADMIN_TOKEN after the wake")
	}
	return tok, true, nil
}

func (b *SplitBackend) escrowedScheduledToken(ctx context.Context, rt registry.Route) (string, bool, error) {
	if t, ok := b.pick(rt).(escrowedScheduledTokener); ok {
		return t.escrowedScheduledToken(ctx, rt)
	}
	return "", false, nil
}

// fillScheduledToken sets a scheduled tick's bearer token for a host whose
// secrets are escrowed (HA, or eligible for escrow) from the env file its
// wake restored or minted: the runner's own read ran before the wake and
// never mints for such a host (internal/host scheduleToken), so it may
// have found none, or a stale one. Any other host's tick is left as the
// runner built it.
func (a *Service) fillScheduledToken(r *http.Request, rt registry.Route) error {
	t, ok := a.backend.(escrowedScheduledTokener)
	if !ok {
		return nil
	}
	tok, escrowed, err := t.escrowedScheduledToken(r.Context(), rt)
	if err != nil || !escrowed {
		return err
	}
	r.Header.Set("Authorization", "Bearer "+tok)
	return nil
}

// haClassifier is the Backend capability IsHA asks.
type haClassifier interface {
	IsHA(ctx context.Context, rt registry.Route) (bool, error)
}

func (b *SplitBackend) IsHA(ctx context.Context, rt registry.Route) (bool, error) {
	if c, ok := b.Exec.(haClassifier); ok {
		return c.IsHA(ctx, rt)
	}
	return rt.HA, nil
}

// IsHA is the box's HA classification of rt (ExecBackend.IsHA) for the
// rest of the box (internal/host): the row's sticky mark alone on a
// Service whose backend cannot classify.
func (a *Service) IsHA(ctx context.Context, rt registry.Route) (bool, error) {
	if a != nil {
		if c, ok := a.backend.(haClassifier); ok {
			return c.IsHA(ctx, rt)
		}
	}
	return rt.HA, nil
}

func (b *ExecBackend) launchEnvLayer(ctx context.Context, rt registry.Route) (map[string]string, instancekey.Layer, error) {
	if rt.Stateless {
		return b.statelessLaunchEnv(ctx, rt, release.StagedIdentity{})
	}
	return b.launchEnvLayerForMode(ctx, rt)
}
