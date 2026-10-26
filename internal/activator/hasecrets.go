package activator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
// which publishes as the files manifest's env item, so any box that wakes
// the host next restores the same pair. Two rules keep them one pair:
//
//   - one mint decision (haMintGuard) inside every producer of either
//     secret, asked in its missing-secret branch at the moment it would
//     mint (final review F2): once the host's files manifest exists,
//     nothing is minted, whatever an earlier read of the env saw. A
//     manifest is written only with the env acknowledged (below), so an
//     env without the pair beside one is a lost or damaged env, and a new
//     pair minted there would fork the instance's secrets. The launch is
//     deferred instead (ErrInstanceKeyDeferred).
//   - before every launch of an HA host, retries included, the launch's
//     env is read once (captureLaunchEnv), those bytes are the env item of
//     the manifest last committed (haSecretsReady), or are published and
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
	if s, ok := b.haWakes.get(rt.Host); ok {
		return s.ha, nil
	}
	_, ha, err := b.isHA(ctx, rt)
	return ha, err
}

// mintGuard is a producer's last word before it mints a missing secret,
// asked in its missing-secret branch: nil lets the mint go ahead; an error
// refuses it, and nothing is written. A nil mintGuard always mints (a host
// that is not HA).
type mintGuard func() error

// haMintGuard is the one mint decision for an HA host's secrets (r2.3,
// final review F2): nil for a host that is not HA. For an HA host, a
// guard that refuses with ErrInstanceKeyDeferred while the host's files
// manifest exists, and lets the mint go ahead only while it does not.
// It never reads the env: the producer asks it only once its own read
// found the secret missing. The manifest is read at most once per guard,
// and only when a producer would mint (from the wake's publisher when
// there is one, no request).
func (b *ExecBackend) haMintGuard(ctx context.Context, rt registry.Route) (mintGuard, error) {
	ha, err := b.haHostNow(ctx, rt)
	if err != nil {
		return nil, fmt.Errorf("refusing to mint: %w", err)
	}
	if !ha {
		return nil, nil
	}
	var (
		once    sync.Once
		verdict error
	)
	return func() error {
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
	}, nil
}

// ensureAdminTokenFor is the launch paths' admin token producer for rt on
// p's layout, with the host's mint decision inside it (haMintGuard).
func (b *ExecBackend) ensureAdminTokenFor(ctx context.Context, rt registry.Route, p instancePaths) error {
	guard, err := b.haMintGuard(ctx, rt)
	if err != nil {
		return err
	}
	return ensureAdminToken(p.dataDir, rt.Host+".env", p.layout == LayoutNested, guard)
}

// capturedEnv is a launch's env files, read once: the own file's bytes,
// and the env and key layer parsed from that same read.
type capturedEnv struct {
	own   []byte
	env   map[string]string
	layer instancekey.Layer
}

// captureLaunchEnv reads rt's own env file and its rendered configuration
// once, the way instanceEnvParts reads them (beneath on the nested
// layout), and parses the launch's env from those bytes. An own file that
// is absent is an error: the launch's producers have just written it.
func (b *ExecBackend) captureLaunchEnv(rt registry.Route) (capturedEnv, error) {
	p := b.pathsFor(rt)
	read := func(path string) ([]byte, error) {
		if p.layout == LayoutNested {
			return instancefs.ReadBeneathLimit(filepath.Dir(path), filepath.Base(path), haEnvReadLimit)
		}
		return os.ReadFile(path)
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
// after the read is never what the launch is handed. Any other host's is
// instanceEnvLayer, unchanged.
func (b *ExecBackend) launchEnvLayer(ctx context.Context, rt registry.Route) (map[string]string, instancekey.Layer, error) {
	ha, err := b.haHostNow(ctx, rt)
	if err != nil {
		return nil, instancekey.LayerNone, fmt.Errorf("secrets for %s: %w", rt.Host, err)
	}
	if !ha {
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

// haManifestFound reports whether rt's files manifest exists: from the
// publisher this wake already holds, else by one read.
func (b *ExecBackend) haManifestFound(ctx context.Context, rt registry.Route) (bool, error) {
	if f := b.haPublisherNow(rt.Host); f != nil {
		return f.pub.Baseline().Found, nil
	}
	if b.FilesStore == nil {
		return false, errors.New("no files store configured")
	}
	_, found, err := hostfiles.Load(ctx, b.FilesStore, b.filesPrefix(rt.Host))
	return found, err
}

// haSecretsReady is the step between an HA host's ensure calls and its
// launch: nil once env, the bytes the launch captured, has the SHA-256 of
// the env item of the manifest last committed. Otherwise it publishes the
// platform items (the env, the trio and the wake state) through the wake's
// or the entry's publisher, or a publisher of its own when there is
// neither (one read), waits for the commit, and checks again: an env file
// that changed after the capture is committed as other bytes, and fails
// the launch. Every error fails the launch. The caller has classified rt
// HA (launchEnvLayer).
func (b *ExecBackend) haSecretsReady(ctx context.Context, rt registry.Route, env []byte) error {
	f := b.haPublisherNow(rt.Host)
	own := false
	if f == nil {
		if b.FilesStore == nil {
			return errors.New("publish the host's secrets: no files store configured")
		}
		pub, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
		if err != nil {
			return fmt.Errorf("publish the host's secrets: %w", err)
		}
		f, own = b.newHostFiles(rt, pub), true
	}
	ok, err := f.envAcknowledged(env)
	if err != nil {
		return err
	}
	if !ok {
		if err := f.PublishPlatformNow(ctx); err != nil {
			return fmt.Errorf("publish the host's secrets: %w", err)
		}
		if ok, err = f.envAcknowledged(env); err != nil {
			return err
		}
		if !ok {
			return errors.New("publish the host's secrets: the env file changed while it was published")
		}
	}
	if own {
		// The wake's entry continues from the manifest this read or
		// committed (openHostFiles), with no second read.
		b.haWakes.setFiles(rt.Host, f)
	}
	return nil
}

// envAcknowledged reports whether env, the bytes a launch captured, are
// the env item of the manifest f last committed. It reads no file.
func (f *hostFiles) envAcknowledged(env []byte) (bool, error) {
	base := f.pub.Baseline()
	if !base.Found {
		return false, nil
	}
	var m hostfiles.Manifest
	if err := json.Unmarshal(base.Body, &m); err != nil {
		return false, fmt.Errorf("the committed files manifest: %w", err)
	}
	item, ok := m.Platform[hostfiles.EnvItem]
	sum := sha256.Sum256(env)
	return ok && !item.Deleted && item.SHA256 == hex.EncodeToString(sum[:]), nil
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

// haScheduledTokener is the Backend capability ServeScheduled asks after a
// tick's wake (ExecBackend's; SplitBackend dispatches it).
type haScheduledTokener interface {
	haScheduledToken(ctx context.Context, rt registry.Route) (token string, ha bool, err error)
}

// haScheduledToken is an HA host's CARLOS_ADMIN_TOKEN as its env file holds
// it now, after the wake that restored it. ha is false, and nothing is
// read, for a host that is not HA.
func (b *ExecBackend) haScheduledToken(ctx context.Context, rt registry.Route) (string, bool, error) {
	ha, err := b.haHostNow(ctx, rt)
	if err != nil || !ha {
		return "", ha, err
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

func (b *SplitBackend) haScheduledToken(ctx context.Context, rt registry.Route) (string, bool, error) {
	if t, ok := b.pick(rt).(haScheduledTokener); ok {
		return t.haScheduledToken(ctx, rt)
	}
	return "", false, nil
}

// fillScheduledToken sets a scheduled tick's bearer token for an HA host
// from the env file its wake restored: the runner's own read ran before
// the wake and never mints for an HA host (internal/host scheduleToken),
// so it may have found none, or a stale one. Any other host's tick is left
// as the runner built it.
func (a *Service) fillScheduledToken(r *http.Request, rt registry.Route) error {
	t, ok := a.backend.(haScheduledTokener)
	if !ok {
		return nil
	}
	tok, ha, err := t.haScheduledToken(r.Context(), rt)
	if err != nil || !ha {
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
