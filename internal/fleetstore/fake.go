package fleetstore

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
)

type Fake struct {
	mu      sync.Mutex
	storage map[string]FleetStorage
	keys    map[string]map[string]bool
	latest  map[string]string
	// inactive holds "<fleet>/<id>" for keys an operator deactivated.
	inactive map[string]bool
	nextKey  uint64
}

var _ Provisioner = (*Fake)(nil)

func NewFake() *Fake {
	return &Fake{storage: make(map[string]FleetStorage), keys: make(map[string]map[string]bool), latest: make(map[string]string), inactive: make(map[string]bool)}
}
func (f *Fake) EnsureFleetStorage(ctx context.Context, fleet, region string) (FleetStorage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return FleetStorage{}, err
	}
	if s, ok := f.storage[fleet]; ok {
		if s.Region != region {
			return FleetStorage{}, errors.New("fleet storage region mismatch")
		}
		return s, nil
	}
	s := FleetStorage{Bucket: fmt.Sprintf("fake-fleet-%x", sha256.Sum256([]byte(fleet))), Region: region}
	f.storage[fleet] = s
	return s, nil
}
func (f *Fake) FleetCredentials(ctx context.Context, fleet string) (Credentials, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Credentials{}, err
	}
	return Credentials{ID: f.latest[fleet]}, nil
}
func (f *Fake) RotateFleetCredentials(ctx context.Context, fleet, keep string, delivered []string) (Credentials, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Credentials{}, err
	}
	keys := f.keys[fleet]
	// As the AWS adapter: the keep key first, then the delivered keys.
	if keep != "" && !keys[keep] {
		return Credentials{}, ErrKeepKeyMissing
	}
	if keep != "" && f.inactive[fleet+"/"+keep] {
		return Credentials{}, ErrKeepKeyInactive
	}
	for _, id := range delivered {
		if id != keep && keys[id] {
			return Credentials{}, fmt.Errorf("%w: %s", ErrDeliveredKeyStillLive, id)
		}
	}
	for id := range keys {
		if id != keep {
			return Credentials{}, fmt.Errorf("%w: %s", ErrUnknownKeyLive, id)
		}
	}
	if keys == nil {
		keys = make(map[string]bool)
		f.keys[fleet] = keys
	}
	f.nextKey++
	id := fmt.Sprintf("fake-key-%d", f.nextKey)
	keys[id] = true
	f.latest[fleet] = id
	return Credentials{ID: id, Secret: []byte(fmt.Sprintf("fake-secret-%d", f.nextKey))}, nil
}

// DeleteKey removes one key, as an operator deleting it in IAM would.
func (f *Fake) DeleteKey(fleet, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.keys[fleet], id)
}

// DeactivateKey marks one key inactive, as an operator deactivating it in
// IAM would; ActivateKey undoes that.
func (f *Fake) DeactivateKey(fleet, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inactive[fleet+"/"+id] = true
}
func (f *Fake) ActivateKey(fleet, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.inactive, fleet+"/"+id)
}

// KeyLive reports whether the fleet still holds key id.
func (f *Fake) KeyLive(fleet, id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.keys[fleet][id]
}
