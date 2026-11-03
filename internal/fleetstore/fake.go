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
	nextKey uint64
}

var _ Provisioner = (*Fake)(nil)

func NewFake() *Fake {
	return &Fake{storage: make(map[string]FleetStorage), keys: make(map[string]map[string]bool), latest: make(map[string]string)}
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
func (f *Fake) RotateFleetCredentials(ctx context.Context, fleet, keep string) (Credentials, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Credentials{}, err
	}
	keys := f.keys[fleet]
	if keep != "" && !keys[keep] {
		return Credentials{}, errors.New("fleet credential to keep not found")
	}
	if keys == nil {
		keys = make(map[string]bool)
		f.keys[fleet] = keys
	}
	for id := range keys {
		if id != keep {
			delete(keys, id)
		}
	}
	f.nextKey++
	id := fmt.Sprintf("fake-key-%d", f.nextKey)
	keys[id] = true
	f.latest[fleet] = id
	return Credentials{ID: id, Secret: []byte(fmt.Sprintf("fake-secret-%d", f.nextKey))}, nil
}
