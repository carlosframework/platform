package hostactors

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

// TestInitializeRefusesWhileAChannelHoldsABox: the actor roster starts
// activation reservations, so it is not created while any update hold is
// live (#1442 round 3).
func TestInitializeRefusesWhileAChannelHoldsABox(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	sg := release.RootSigner(key)
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	rel := release.SystemRelease{Version: "v0.44.0", Artifacts: map[string]release.SystemArtifact{
		"linux-arm64": {Key: release.SystemArtifactKey("v0.44.0", "linux-arm64"), SHA256: strings.Repeat("ab", 32)}}}
	if _, err := release.PromoteSystem(ctx, s, sg, "router", "canary", rel, release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := release.SetSystemHolds(ctx, s, sg, "router", "canary", now, func(h []release.SystemHold) ([]release.SystemHold, error) {
		return append(h, release.SystemHold{Label: "plat", SetBy: "ops@example.com", SetAt: now, Until: now.Add(time.Hour)}), nil
	}); err != nil {
		t.Fatal(err)
	}
	d := Directory{Store: s, PublicKey: pub, Bucket: "bucket"}
	if err := d.Initialize(ctx, sg); !errors.Is(err, release.ErrSystemHoldsLive) {
		t.Fatalf("err = %v, want ErrSystemHoldsLive", err)
	}
	if _, _, err := s.Get(ctx, Key); err == nil {
		t.Fatal("roster created despite the refusal")
	}
	if _, err := release.SetSystemHolds(ctx, s, sg, "router", "canary", now, func([]release.SystemHold) ([]release.SystemHold, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if err := d.Initialize(ctx, sg); err != nil {
		t.Fatalf("with no holds: %v", err)
	}
}
