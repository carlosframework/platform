package fleetstore

import "context"

type Credentials struct {
	ID     string `json:"id"`
	Secret []byte `json:"secret"`
}
type FleetStorage struct{ Bucket, Region string }
type Provisioner interface {
	EnsureFleetStorage(ctx context.Context, fleet, region string) (FleetStorage, error)
	FleetCredentials(ctx context.Context, fleet string) (Credentials, error)
	RotateFleetCredentials(ctx context.Context, fleet, keep string) (Credentials, error)
}
