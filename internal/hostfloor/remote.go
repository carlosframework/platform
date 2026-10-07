package hostfloor

import (
	"context"
	"crypto/ed25519"
	"errors"
	"github.com/aws/smithy-go"
	"github.com/carlosframework/platform/internal/release"
	"net"
)

func Offline(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var network net.Error
	if errors.As(err, &network) {
		return true
	}
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "SlowDown", "ServiceUnavailable", "InternalError":
			return true
		}
	}
	return false
}
func CheckRemote(ctx context.Context, s release.Store, pub ed25519.PublicKey, bucket string, local Verified) error {
	remote, err := Read(ctx, s, pub, bucket)
	if err != nil {
		if Offline(err) {
			return nil
		}
		return err
	}
	if remote.Digest != local.Digest {
		return ErrFloor
	}
	return nil
}
