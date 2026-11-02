package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// RuntimeSelection carries the canonical declaration alongside its verified
// artifact. It belongs to one planning attempt, never a process-wide cache.
type RuntimeSelection struct {
	Identity       StagedIdentity
	Stateless      bool
	ManifestDigest string
}

// CanonicalRuntimeSelection preserves CanonicalDemand's hold fallback unless
// the caller already knows this is a stateless generation or route.
func CanonicalRuntimeSelection(ctx context.Context, s Store, acct, app, version, path string, knownStateless bool) (RuntimeSelection, error) {
	digest, err := FileSHA256Cached(path)
	selection := RuntimeSelection{Identity: StagedIdentity{Version: version, StagedPath: path, Digest: digest, Demand: DemandHold}}
	if err != nil {
		if knownStateless {
			return selection, err
		}
		return selection, nil
	}
	manifest, raw, err := GetManifestRaw(ctx, s, acct, app, version)
	if err != nil {
		if knownStateless {
			return selection, err
		}
		return selection, nil
	}
	artifact, ok := manifest.BoxArtifact(adoptPlatform)
	if !ok {
		if knownStateless || manifest.Stateless {
			return selection, ErrStagedDigestMismatch
		}
		return selection, nil
	}
	if !strings.EqualFold(artifact.SHA256, digest) {
		return selection, ErrStagedDigestMismatch
	}
	sum := sha256.Sum256(raw)
	selection.Identity.Demand = NormalizeDemand(manifest.Swap)
	selection.Stateless, selection.ManifestDigest = manifest.Stateless, hex.EncodeToString(sum[:])
	return selection, nil
}
