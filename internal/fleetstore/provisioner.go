package fleetstore

import (
	"context"
	"errors"
)

// ErrDeliveredKeyStillLive refuses a rotation, before any key is removed or
// minted, while a delivered key other than keep still exists.
var ErrDeliveredKeyStillLive = errors.New("delivered key still live")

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
	// changes nothing. Implementations check a complete key listing.
	RotateFleetCredentials(ctx context.Context, fleet, keep string, delivered []string) (Credentials, error)
}
