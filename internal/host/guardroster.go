package host

import (
	"context"
	"crypto/ed25519"
	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/release"
)

func readGuardRoster(ctx context.Context, s release.Store, pub ed25519.PublicKey, bucket string) (hostactors.Roster, error) {
	o, err := (hostactors.Directory{Store: s, PublicKey: pub, Bucket: bucket}).Read(ctx)
	return o.Roster, err
}
