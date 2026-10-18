package host

import (
	"context"
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/carlosframework/platform/internal/cliflag"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/version"
)

// carlos system install-channel (region HA spec 2 §5 step 3, A1-6, A2-2).
//
// A group box boots from a bootstrap object, which is whatever build the
// deployment last uploaded there, not its neighbours' release. This puts
// the release the box's signed channel pointer names in place instead,
// through the same path `carlos system update` takes: the pointer verified
// with CARLOS_RELEASE_PUBKEY (verifyPointer), the artifact fetched against
// the signed sha256 into the agent's cache, then copied into root's
// staging, checked again and asked its version (stageCandidate).
//
// Both protected slots, carlos and carlos.prev, become that artifact
// (A2-2): guard-arm checks both against the release identity and refuses
// a box with any other build in either. The release identity is kept
// beside them (channelIdentityPath) for the join step's guard-arm, and the
// release must pass the published host floor (hostfloor.CheckImage, the
// check guard-arm makes) before anything is fetched.
//
// It is for a fresh box. A box whose guard is armed, or that already runs
// another release this way or through an update, is refused: its releases
// come through `carlos system update`. Run again on a box it has already
// installed, it changes nothing.

const installChannelUsage = "usage: carlos system install-channel\n\n" +
	"Install the release this box's channel names, as root, on a box that has none yet.\n"

const installChannelNotRoot = "carlos system install-channel runs as root: it installs the platform binary"

// channelIdentityPath is where the installed release's signed identity is
// kept for guard-arm (§5 step 5.3).
func channelIdentityPath(optDir string) string {
	return filepath.Join(systemRootDir(optDir), "channel-identity.json")
}

// channelInstall is one run. fetchTo is release.FetchToFile over the
// pointer's store, and own hands a directory tree to the service user
// (ownByService); both are seams for tests.
type channelInstall struct {
	a       *systemApplier
	bucket  string
	fetchTo func(ctx context.Context, s release.Store, key, dst, sha string) error
	own     func(path string) error
}

// slotKind is what one protected slot holds (slotState).
type slotKind int

const (
	slotAbsent  slotKind = iota // nothing there
	slotHolds                   // the signed artifact
	slotForeign                 // a symlink, a non-regular file or any other build
)

// channelInstalled is what a run did.
type channelInstalled struct {
	Version, Tag, Channel string
	Already               bool
}

// RunSystemInstallChannel is `carlos system install-channel`.
func RunSystemInstallChannel(args []string) {
	fs := flag.NewFlagSet("system install-channel", flag.ExitOnError)
	fs.Usage = cliflag.Usage(fs, installChannelUsage)
	_ = fs.Parse(args)
	if fs.NArg() != 0 {
		fs.Usage()
		os.Exit(2)
	}
	if os.Geteuid() != 0 {
		fmt.Fprintln(os.Stderr, installChannelNotRoot)
		os.Exit(1)
	}
	channel, invalid := systemChannel(os.Getenv)
	if invalid != "" {
		fmt.Fprintln(os.Stderr, fmt.Sprintf("%s=%q is not a channel, so nothing was installed", systemChannelEnv, invalid))
		os.Exit(1)
	}
	in := channelInstall{
		a: &systemApplier{ops: productionSysOps(), openStore: openSystemStore, channel: channel, optDir: release.OptDir(),
			dataDir: dataDir(), etcDir: "/etc", build: version.Build, platform: runtime.GOOS + "-" + runtime.GOARCH},
		bucket: os.Getenv("CARLOS_DEPLOYMENT_BUCKET"),
		fetchTo: func(ctx context.Context, s release.Store, key, dst, sha string) error {
			return release.FetchToFile(ctx, s, key, dst, systemArtifactLimit, sha)
		},
		own: ownByService,
	}
	got, err := in.run(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(installedLine(got))
}

func installedLine(got channelInstalled) string {
	if got.Already {
		return fmt.Sprintf("%s (%s) from the %s channel is already installed", got.Version, got.Tag, got.Channel)
	}
	return fmt.Sprintf("installed %s (%s) from the %s channel as carlos and carlos.prev", got.Version, got.Tag, got.Channel)
}

// run takes the apply lock, so no update runs beside it, and installs.
func (in channelInstall) run(ctx context.Context) (channelInstalled, error) {
	a := in.a
	if err := os.MkdirAll(a.rootDir(), 0o755); err != nil {
		return channelInstalled{}, err
	}
	lock, err := os.OpenFile(a.lockPath(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return channelInstalled{}, err
	}
	defer lock.Close()
	if err := flockExclusiveNonblock(lock); err != nil {
		return channelInstalled{}, fmt.Errorf("an update is running on this box, so nothing was installed: %w", err)
	}
	return in.install(ctx)
}

func (in channelInstall) install(ctx context.Context) (channelInstalled, error) {
	a := in.a
	var pub ed25519.PublicKey
	open := a.openStore
	a.openStore = func(ctx context.Context) (release.Store, ed25519.PublicKey, error) {
		s, k, err := open(ctx)
		pub = k
		return s, k, err
	}
	p, err := a.verifyPointer(ctx)
	if err != nil {
		return channelInstalled{}, fmt.Errorf("the %s channel could not be read, so nothing was installed: %w", a.channel, err)
	}
	got := channelInstalled{Version: p.Current.Version, Tag: p.Current.ReleaseTag, Channel: a.channel}
	art, ok := p.Current.Artifacts[a.platform]
	if !ok {
		return got, fmt.Errorf("the %s channel names %s with no artifact for %s, so nothing was installed", a.channel, p.Current.Version, a.platform)
	}
	// A box whose guard is armed takes releases only through an update.
	guard := hostfloor.Disk{Dir: systemGuardDir(a.optDir), Bucket: in.bucket, PublicKey: pub}
	if policy, _, err := guard.Load(); err == nil && policy.Mode != "unpublished" {
		return got, errors.New("this box's host lifecycle guard is armed, so carlos system update installs its releases")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return got, fmt.Errorf("this box's host lifecycle guard could not be read, so nothing was installed: %w", err)
	}
	applied, err := readSystemApplied(a.optDir)
	if err != nil {
		return got, fmt.Errorf("this box's install record could not be read, so nothing was installed: %w", err)
	}
	if applied != nil && applied.Version != p.Current.Version {
		return got, fmt.Errorf("this box already runs %s, so carlos system update installs its releases", applied.Version)
	}
	wire, err := in.checkFloor(ctx, p, art, pub)
	if err != nil {
		return got, err
	}
	already := systemCacheHolds(systemBinaryPath(a.optDir), art.SHA256) && systemCacheHolds(systemPrevPath(a.optDir), art.SHA256) &&
		systemCacheHolds(channelIdentityPath(a.optDir), hostfloor.Digest(wire))
	if applied != nil {
		// applied.json is the last thing a run writes, so a box with one is
		// either this install, complete, or a box an update has since
		// managed: its releases come through carlos system update.
		if already {
			got.Already = true
			return got, nil
		}
		return got, fmt.Errorf("this box already runs %s, so carlos system update installs its releases", applied.Version)
	}
	// With no applied.json, a slot that holds anything but the signed
	// artifact is a build this command did not install, and is refused and
	// left as it is. A run cut off part way leaves only the artifact behind
	// (carlos.prev is written first), so a retry passes. Each slot is opened
	// without following a symlink and hashed from the descriptor, against the
	// verified pointer's sha256; nothing is executed to learn its version.
	for _, slot := range []string{systemBinaryPath(a.optDir), systemPrevPath(a.optDir)} {
		state, err := slotState(slot, art.SHA256)
		if err != nil {
			return got, fmt.Errorf("this box's install record could not be read, so nothing was installed: %w", err)
		}
		if state == slotForeign {
			return got, fmt.Errorf("%s holds a build this command did not install, so nothing was installed", slot)
		}
	}
	cache := systemCachePath(a.dataDir, p.Current.Version)
	defer os.RemoveAll(a.stagingDir())
	if err := in.cacheDir(p.Current.Version); err != nil {
		return got, err
	}
	// Only now is the version directory ours to remove, and it is removed
	// through the held router directory, never by a path that could pass a
	// symlink (the service user owns the parents).
	defer func() { _ = removeCacheEntry(a.dataDir, p.Current.Version) }()
	if err := in.fetchTo(ctx, a.store, art.Key, cache, art.SHA256); err != nil {
		return got, fmt.Errorf("%s could not be fetched, so nothing was installed: %w", p.Current.Version, err)
	}
	staged, err := a.stageCandidate(ctx, p, systemRequest{Version: p.Current.Version, PromotedAt: p.PromotedAt})
	if err != nil {
		return got, fmt.Errorf("%s did not verify, so nothing was installed: %w", p.Current.Version, err)
	}
	// carlos.prev first: a run cut off between the two copies leaves the
	// new build in .prev and none in the current slot, which the next run
	// replaces, never the other way round.
	for _, slot := range []string{systemPrevPath(a.optDir), systemBinaryPath(a.optDir)} {
		if err := copyFileDurable(staged, slot, 0o755); err != nil {
			return got, err
		}
		if !systemCacheHolds(slot, art.SHA256) {
			return got, fmt.Errorf("%s does not hold %s after the copy", slot, p.Current.Version)
		}
	}
	if err := hostfloor.Durable(channelIdentityPath(a.optDir), wire, 0o644); err != nil {
		return got, err
	}
	seen, err := readSystemSeen(a.optDir)
	if err != nil {
		return got, err
	}
	seen[a.channel] = p.PromotedAt
	if err := writeJSONDurable(a.file("seen.json"), seen, 0o644); err != nil {
		return got, err
	}
	if err := writeJSONDurable(a.file("applied.json"), systemApplied{Version: p.Current.Version, Channel: a.channel, At: a.ops.now().UTC()}, 0o644); err != nil {
		return got, err
	}
	return got, nil
}

// checkFloor reads the published host floor and the release's signed
// identity, and returns the identity once the release passes the floor
// exactly as guard-arm will check it. No floor, or one that cannot be read,
// refuses: a joining box could not arm its guard without one, and a read
// that failed says nothing about where the floor is.
func (in channelInstall) checkFloor(ctx context.Context, p *release.SystemPointer, art release.SystemArtifact, pub ed25519.PublicKey) ([]byte, error) {
	s := in.a.store
	raw, _, err := s.Get(ctx, hostfloor.Key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("no host floor is published, so this box could not arm its guard and nothing was installed")
	}
	if err != nil {
		return nil, fmt.Errorf("the host floor could not be read, so nothing was installed: %w", err)
	}
	auth, _, err := s.Get(ctx, hostfloor.AuthKey)
	if err != nil {
		return nil, fmt.Errorf("the host floor could not be read, so nothing was installed: %w", err)
	}
	floor, err := hostfloor.Verify(pub, in.bucket, raw, auth)
	if err != nil {
		return nil, fmt.Errorf("the host floor does not verify, so nothing was installed: %w", err)
	}
	key, err := release.IdentityKey(p.Current.ReleaseTag)
	if err != nil {
		return nil, fmt.Errorf("the %s channel names %s with no release tag, so nothing was installed", in.a.channel, p.Current.Version)
	}
	wire, _, err := s.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("the release identity for %s could not be read, so nothing was installed: %w", p.Current.ReleaseTag, err)
	}
	if err := hostfloor.CheckImage(pub, floor, wire, p.Current.Version, in.a.platform, art.SHA256); err != nil {
		return nil, fmt.Errorf("%s (%s) is below the host floor %s or is not the release its identity names, so nothing was installed", p.Current.Version, p.Current.ReleaseTag, floor.Floor.MinRelease)
	}
	return wire, nil
}

// cacheDir makes the agent's cache entry for version and reconciles the
// ownership of every directory on its path below the data dir, on every
// run: system, system/router and system/router/<version> are created as
// bootstrap creates directories (bootstrapMakeDir: each component opened
// with no symlink followed, so a symlinked parent is refused) and each is
// handed to the service user, as bootstrap's chown of /data does
// (privilegedPlan), whether this run created it or an earlier run that
// failed before its handoff did. Nothing else is chowned. The agent
// (User=carlos) later downloads releases beside the entry and writes its
// update requests there. Only the entry itself is removed after the
// install; its parents stay, owned by the agent.
func (in channelInstall) cacheDir(version string) error {
	parts := systemCacheParts(version)
	dir := in.a.dataDir
	for _, part := range parts[:len(parts)-1] {
		dir = filepath.Join(dir, part)
		if err := bootstrapMakeDir(dir, 0o755); err != nil {
			return err
		}
		if err := in.own(dir); err != nil {
			return err
		}
	}
	return nil
}
