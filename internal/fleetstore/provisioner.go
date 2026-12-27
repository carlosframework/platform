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

// ErrUnknownKeyLive refuses a rotation, before any key is minted, when a key
// exists that is neither keep nor delivered. No record proves that no box
// holds it: it is an undelivered mint whose answer was lost, or a key
// delivered after the backup the console's database was restored from
// (#2157). Only an operator can tell, so nothing deletes it automatically.
var ErrUnknownKeyLive = errors.New("unknown key still live")

type Credentials struct {
	ID     string `json:"id"`
	Secret []byte `json:"secret"`
}
type FleetStorage struct{ Bucket, Region string }
type Provisioner interface {
	EnsureFleetStorage(ctx context.Context, fleet, region string) (FleetStorage, error)
	FleetCredentials(ctx context.Context, fleet string) (Credentials, error)
	// RotateFleetCredentials mints one key beside keep and deletes none.
	// delivered is every key ID ever handed to a box; if any of them other
	// than keep still exists it returns ErrDeliveredKeyStillLive, and if any
	// other key does, ErrUnknownKeyLive. If keep is nonempty and a complete
	// listing proves it absent it returns ErrKeepKeyMissing, or deactivated
	// ErrKeepKeyInactive. Each changes nothing; the keep errors take
	// precedence, then ErrDeliveredKeyStillLive.
	// Implementations check a complete key listing.
	RotateFleetCredentials(ctx context.Context, fleet, keep string, delivered []string) (Credentials, error)
}
