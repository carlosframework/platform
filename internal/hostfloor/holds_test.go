package hostfloor

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// TestPublishRefusesWhileAChannelHoldsABox: a floor starts activation
// reservations, which update holds are not coordinated with, so it is not
// published while any hold is live, and nothing is written (#1442 round 3).
func TestPublishRefusesWhileAChannelHoldsABox(t *testing.T) {
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	sg := release.RootSigner(key)
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	rel := release.SystemRelease{Version: "v0.44.0", Artifacts: map[string]release.SystemArtifact{
		"linux-arm64": {Key: release.SystemArtifactKey("v0.44.0", "linux-arm64"), SHA256: strings.Repeat("ab", 32)}}}
	if _, err := release.PromoteSystem(ctx, s, sg, "router", "stable", rel, release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := release.SetSystemHolds(ctx, s, sg, "router", "stable", now, func(h []release.SystemHold) ([]release.SystemHold, error) {
		return append(h, release.SystemHold{Fleet: "pi", Label: "a", SetBy: "ops@example.com", SetAt: now, Until: now.Add(time.Hour)}), nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := Publish(ctx, s, sg, "bucket", Floor{1, "v1.2.3"}); !errors.Is(err, release.ErrSystemHoldsLive) {
		t.Fatalf("err = %v, want ErrSystemHoldsLive", err)
	}
	for _, k := range []string{Key, AuthKey} {
		if _, _, err := s.Get(ctx, k); err == nil {
			t.Fatalf("%s written despite the refusal", k)
		}
	}
}
