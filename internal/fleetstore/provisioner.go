package fleetstore

import (
	"context"
	"errors"
)

// ErrDeliveredKeyStillLive refuses a rotation, before any key is removed or
// minted, while a delivered key other than keep still exists.
var ErrDeliveredKeyStillLive = errors.New("delivered key still live")

// ErrKeepKeyMissing refuses a rotation, before any key is removed or minted,
// when a complete key listing succeeded and the nonempty keep key is not in
// it: the key boxes use was deleted outside the console. Only a listing that
// proves absence returns it; a failed or partial listing is another error.
var ErrKeepKeyMissing = errors.New("key to keep does not exist")

// ErrKeepKeyInactive refuses a rotation, before any key is removed or
// minted, when a complete listing shows the nonempty keep key deactivated.
// Nothing reactivates or replaces it automatically.
var ErrKeepKeyInactive = errors.New("key to keep is not active")

type Credentials struct {
	ID     string `json:"id"`
	Secret []byte `json:"secret"`
}
type FleetStorage struct{ Bucket, Region string }
type Provisioner interface {
	EnsureFleetStorage(ctx context.Context, fleet, region string) (FleetStorage, error)
	FleetCredentials(ctx context.Context, fleet string) (Credentials, error)
	// RotateFleetCredentials keeps keep, removes every other key and mints
	// one. delivered is every key ID ever handed to a box; if any of them
	// other than keep still exists it returns ErrDeliveredKeyStillLive and
	// changes nothing. If keep is nonempty and a complete listing proves it
	// absent it returns ErrKeepKeyMissing, or deactivated ErrKeepKeyInactive,
	// and changes nothing; both take precedence over
	// ErrDeliveredKeyStillLive.
	// Implementations check a complete key listing.
	RotateFleetCredentials(ctx context.Context, fleet, keep string, delivered []string) (Credentials, error)
}
