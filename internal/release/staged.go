// The identity of a staged artifact (zero-downtime deploys spec §4.2, §7.9,
// §8.5): which bytes a process was exec'd from, kept so that recovery runs
// exactly those bytes again and can tell when they have changed.
package release

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// StagedIdentity is the retained identity of a staged artifact (spec §4.2,
// §8.5): the version name it was staged under, the immutable path it is
// exec'd from, the sha256 of its bytes, and the release's own swap demand as
// verified for those bytes ("hold" or ""). The agent captures it at exec,
// never from the live link afterwards, because the link moves under a
// running process.
type StagedIdentity struct {
	Version    string
	StagedPath string
	Digest     string
	Demand     string
}

// ErrStagedCopyChanged is recovery's refusal (spec §4.2): the staged file no
// longer hashes to the digest retained for it, so it is not the build that
// passed, and running it would be running something nobody verified.
var ErrStagedCopyChanged = errors.New("staged copy no longer matches the digest it was verified with")

// ErrVersionReused is root staging's refusal (spec §4.2): the store holds
// different bytes under a version name this box already staged, and
// something on the box still refers to the staged copy, so it is not
// overwritten. The text is the spec's.
var ErrVersionReused = errors.New("version name reused with different content, ship under a new name")

// maxLinkHops caps a live link's symlink chain, as Linux caps the symlinks
// one path lookup follows.
const maxLinkHops = 40

// linkChain follows link's leaf symlink chain one hop at a time: link's own
// target, then that target's target for as long as it is a symlink. An
// absolute target is a hop as written (cleaned). A relative target is
// resolved as the OS resolves it: against the REAL directory of the link
// that holds it (filepath.EvalSymlinks of that link's parent), so a link
// reached through a symlinked directory reaches what the OS reaches (Astra r2
// N3, ruling R17). A parent that does not exist leaves the lexical join,
// whose hop then does not exist either; any other error resolving a parent
// is an error.
//
// It returns link's raw first target, every hop in order (the last is where
// the chain ends), and aliases: the lexical join of each relative hop whose
// real path differs from it. BoxPins pins those too, so a box whose opt dir
// is itself reached through a symlink keeps the pin it had under the opt
// dir's own name, which is how VersionPath names a staged copy. A hop that
// does not exist ends the chain and is included. A loop, more than
// maxLinkHops hops, or any other error reading a hop is an error: a chain
// that cannot be followed to its end names nothing for certain. ResolveLive
// and BoxPins both walk links with it, so the build a worker execs and the
// copies the pin set protects cannot disagree.
func linkChain(link string) (raw string, hops, aliases []string, err error) {
	raw, err = os.Readlink(link)
	if err != nil {
		return "", nil, nil, fmt.Errorf("read live link %s: %w", link, err)
	}
	seen := map[string]bool{filepath.Clean(link): true}
	holder, target := link, raw
	for {
		if len(hops) == maxLinkHops {
			return "", nil, nil, fmt.Errorf("live link %s: more than %d symlink hops", link, maxLinkHops)
		}
		if !filepath.IsAbs(target) {
			parent := filepath.Dir(holder)
			lexical := filepath.Join(parent, target)
			realParent, err := filepath.EvalSymlinks(parent)
			switch {
			case errors.Is(err, os.ErrNotExist):
				target = lexical
			case err != nil:
				return "", nil, nil, fmt.Errorf("live link %s: resolve %s: %w", link, parent, err)
			default:
				target = filepath.Join(realParent, target)
				if target != lexical {
					aliases = append(aliases, lexical)
				}
			}
		}
		target = filepath.Clean(target)
		if seen[target] {
			return "", nil, nil, fmt.Errorf("live link %s: symlink loop at %s", link, target)
		}
		seen[target] = true
		hops = append(hops, target)
		fi, err := os.Lstat(target)
		if errors.Is(err, os.ErrNotExist) {
			return raw, hops, aliases, nil
		}
		if err != nil {
			return "", nil, nil, fmt.Errorf("live link %s: %w", link, err)
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			return raw, hops, aliases, nil
		}
		next, err := os.Readlink(target)
		if err != nil {
			return "", nil, nil, fmt.Errorf("live link %s: %w", link, err)
		}
		holder, target = target, next
	}
}

// ResolveLive reads host's live link ONCE and reports the file at the end of
// its symlink chain (linkChain) and that file's sha256. Version is the link's
// version as LiveVersion reads it, from the link's own target, "" for a link
// outside the version store; the path and digest identify the bytes either
// way. Demand is left empty: only CanonicalDemand can vouch for it.
func ResolveLive(optDir, host string) (StagedIdentity, error) {
	id, err := ResolveLiveLink(optDir, host)
	if err != nil {
		return StagedIdentity{}, err
	}
	sum, err := FileSHA256(id.StagedPath)
	if err != nil {
		return StagedIdentity{}, fmt.Errorf("hash %s: %w", id.StagedPath, err)
	}
	id.Digest = sum
	return id, nil
}

// ResolveLiveLink is ResolveLive without the hash: the file at the end of
// the live link's chain and the version that same reading of the link names,
// for a caller that opens and hashes the file itself (the claimed launch
// snapshot). Digest is left empty.
func ResolveLiveLink(optDir, host string) (StagedIdentity, error) {
	raw, hops, _, err := linkChain(LiveLink(optDir, host))
	if err != nil {
		return StagedIdentity{}, err
	}
	return StagedIdentity{Version: versionOfTarget(optDir, raw), StagedPath: hops[len(hops)-1]}, nil
}

// RetainedStaged is ver's staged build of app on this box (a binary, or a
// rootfs image), when its bytes still hash to this platform's artifact
// digest in its staged manifest sibling (Manifest.BoxArtifact): the manifest
// the copy was verified against when it was staged (settings spec §4.1's
// recovery check; root's stageAuthorized and the held wake check both use
// it). nil when the sibling is absent or unreadable, names no artifact for
// this platform, or the bytes differ. The manifest's kind is the caller's to
// check against the row (adoptHost's runtimeMatches). Demand is left
// empty, as ResolveLive leaves it: only CanonicalDemand can vouch for it.
func RetainedStaged(optDir, acct, app, ver string) (*StagedIdentity, *Manifest) {
	return RetainedStagedOn(adoptPlatform, optDir, acct, app, ver)
}

// RetainedStagedOn is RetainedStaged for a box of platform: the seam a
// caller outside this package tests a rootfs image through on a box of
// another platform (the image's key names linux-arm64 only).
func RetainedStagedOn(platform, optDir, acct, app, ver string) (*StagedIdentity, *Manifest) {
	m, err := ReadStagedManifest(optDir, acct, ver, app)
	if err != nil || m == nil {
		return nil, nil
	}
	a, ok := m.BoxArtifact(platform)
	if !ok {
		return nil, nil
	}
	id := StagedIdentity{Version: ver, StagedPath: VersionPath(optDir, acct, ver, app), Digest: strings.ToLower(a.SHA256)}
	if VerifyStaged(id) != nil {
		return nil, nil
	}
	return &id, m
}

// ResolveLivePath is ResolveLiveLink: one read of host's live link, the file
// at the end of its chain (linkChain) and the link's version, with Digest
// empty. It is for a start that needs only to exec exactly the build it
// named (the activator's live exec gate, Task 9), where hashing a build of
// up to a hundred megabytes at every wake would buy nothing.
func ResolveLivePath(optDir, host string) (StagedIdentity, error) {
	return ResolveLiveLink(optDir, host)
}

// VerifyStaged checks the file at id.StagedPath against id.Digest, the digest
// retained when the build was exec'd (spec §4.2's recovery check). It never
// consults the canonical manifest: a later re-ship of the same name must not
// revoke local recovery.
func VerifyStaged(id StagedIdentity) error {
	if id.StagedPath == "" || id.Digest == "" {
		return fmt.Errorf("%w: no retained path and digest for %q", ErrStagedCopyChanged, id.Version)
	}
	sum, err := FileSHA256Cached(id.StagedPath)
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrStagedCopyChanged, id.StagedPath, err)
	}
	if !strings.EqualFold(sum, id.Digest) {
		return stagedDigestMismatch{fmt.Errorf("%w: %s hashes to %s, retained %s", ErrStagedCopyChanged, id.StagedPath, sum, id.Digest)}
	}
	return nil
}

type stagedDigestMismatch struct{ error }

func (e stagedDigestMismatch) Unwrap() []error {
	return []error{e.error, ErrStagedDigestMismatch}
}
