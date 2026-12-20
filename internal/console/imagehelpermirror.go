package console

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/carlosframework/platform/internal/imagehelper"
	"github.com/carlosframework/platform/internal/publicrelease"
	"github.com/carlosframework/platform/internal/release"
)

// mirrorImageHelper copies a release's image helper for platform into the
// bucket, under the key its boxes fetch it by. The release's signed sums are
// the authority, not this console's pin: the release may pin a newer helper.
// A release without one (every release before the helper was published) has
// nothing to copy.
func (s *Server) mirrorImageHelper(ctx context.Context, feed publicrelease.Feed, tag, platform string, sums map[string]string) error {
	asset := imagehelper.AssetName(platform)
	want, present := sums[asset]
	if asset == "" || !present {
		return nil
	}
	key := imagehelper.ObjectKey(platform, want)
	if key == "" {
		return fmt.Errorf("%s: no SHA-256 in the release's checksum list", asset)
	}
	if same, err := s.systemArtifactMatches(ctx, key, want); err != nil || same {
		return err
	}
	data, sha, err := feed.AssetWithSums(ctx, tag, asset, systemAssetMaxBytes, sums)
	if err != nil {
		return err
	}
	if sha != want || fmt.Sprintf("%x", sha256.Sum256(data)) != want {
		return fmt.Errorf("%s: bytes do not match the signed checksum", asset)
	}
	if _, err := s.cfg.Releases.Put(ctx, key, data, ""); err != nil {
		if !errors.Is(err, release.ErrCASConflict) {
			return err
		}
		if same, err := s.systemArtifactMatches(ctx, key, want); err != nil || !same {
			if err == nil {
				err = fmt.Errorf("%s: a concurrent write disappeared; retry the update", key)
			}
			return err
		}
	}
	return nil
}
