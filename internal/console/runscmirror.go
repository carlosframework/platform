package console

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/publicrelease"
	"github.com/carlosframework/platform/internal/release"
)

// mirrorBoxFiles copies the files a release's boxes fetch besides carlos:
// the runtime set and the image helper. Fetch a complete signed manifest
// before writing any member. A later fetch must still match that manifest,
// even if the feed changes between requests.
func (s *Server) mirrorBoxFiles(ctx context.Context, feed publicrelease.Feed, tag, platform string) error {
	if platform != "linux-arm64" && platform != "linux-amd64" {
		return nil
	}
	sums, err := feed.Sums(ctx, tag)
	if err != nil {
		return err
	}
	if err := s.mirrorRunscRelease(ctx, feed, tag, platform, sums); err != nil {
		return err
	}
	if err := s.mirrorImageHelper(ctx, feed, tag, platform, sums); err != nil {
		return fmt.Errorf("image helper: %w", err)
	}
	return nil
}

func (s *Server) mirrorRunscRelease(ctx context.Context, feed publicrelease.Feed, tag, platform string, sums map[string]string) error {
	pin, present, err := publicrelease.RunscReleasePin(platform, sums)
	if err != nil || !present {
		return err
	}
	for _, member := range pin.Files {
		asset := publicrelease.RunscMemberAssetName(platform, member.Path)
		data, sha, err := feed.AssetWithSums(ctx, tag, asset, systemAssetMaxBytes, sums)
		if err != nil {
			return err
		}
		if sha != member.SHA256 {
			return fmt.Errorf("%s: runtime checksum list changed during mirror", asset)
		}
		if err := s.mirrorRunscArtifact(ctx, platform, pin, member.Path, data, sha); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) mirrorRunscArtifact(ctx context.Context, platform string, pin execsandbox.RunscPin, member string, data []byte, sha string) error {
	key := execsandbox.RunscObjectKey(platform, pin, member)
	if key == "" {
		return errors.New("invalid runtime set, platform or member")
	}
	want := ""
	for _, f := range pin.Files {
		if f.Path == member {
			want = f.SHA256
		}
	}
	if sha != want || fmt.Sprintf("%x", sha256.Sum256(data)) != want {
		return fmt.Errorf("%s: runtime bytes do not match signed checksum", key)
	}
	if same, err := s.systemArtifactMatches(ctx, key, sha); err != nil || same {
		return err
	}
	if _, err := s.cfg.Releases.Put(ctx, key, data, ""); err != nil {
		if !errors.Is(err, release.ErrCASConflict) {
			return err
		}
		same, err := s.systemArtifactMatches(ctx, key, sha)
		if err != nil {
			return err
		}
		if !same {
			return fmt.Errorf("%s: concurrent runtime write disappeared; retry the update", key)
		}
	}
	return nil
}
