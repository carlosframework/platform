package zonehosttest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/carlosframework/platform/internal/zonehost"
)

type Fake struct {
	Zones             map[string]zonehost.Zone
	Managed           map[string]zonehost.ManagedSet
	Calls             []string
	CreateErr, SetErr error

	mu          sync.Mutex
	nameservers []string
	keys        map[string]zonehost.Zone
	nextID      int
}

var _ zonehost.Host = (*Fake)(nil)

func New(ns ...string) *Fake {
	f := &Fake{Zones: map[string]zonehost.Zone{}, Managed: map[string]zonehost.ManagedSet{}, keys: map[string]zonehost.Zone{}, nameservers: slices.Clone(ns)}
	for i, n := range f.nameservers {
		f.nameservers[i] = strings.TrimSuffix(n, ".")
	}
	return f
}
func (f *Fake) Nameservers() []string { return slices.Clone(f.nameservers) }
func (f *Fake) CreateZone(ctx context.Context, domain, key string) (zonehost.Zone, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	domain = strings.ToLower(strings.TrimSuffix(domain, "."))
	f.Calls = append(f.Calls, "create:"+domain)
	if err := ctx.Err(); err != nil {
		return zonehost.Zone{}, err
	}
	if domain == "" || key == "" {
		return zonehost.Zone{}, fmt.Errorf("zonehost: domain and key are required")
	}
	if z, ok := f.keys[key]; ok {
		if z.Domain != domain {
			return zonehost.Zone{}, fmt.Errorf("zonehost: key belongs to another domain")
		}
		return z, nil
	}
	if f.CreateErr != nil {
		err := f.CreateErr
		f.CreateErr = nil
		return zonehost.Zone{}, err
	}
	if _, ok := f.Zones[domain]; ok {
		return zonehost.Zone{}, fmt.Errorf("zonehost: domain already has a zone")
	}
	f.nextID++
	z := zonehost.Zone{ID: fmt.Sprintf("zone-%d", f.nextID), Domain: domain}
	f.Zones[domain] = z
	f.keys[key] = z
	return z, nil
}
func (f *Fake) SetManaged(ctx context.Context, z zonehost.Zone, m zonehost.ManagedSet) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, "set:"+z.Domain)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.ValidateForZone(z); err != nil {
		return err
	}
	if f.Zones[z.Domain] != z {
		return fmt.Errorf("zonehost: zone does not exist")
	}
	if f.SetErr != nil {
		err := f.SetErr
		f.SetErr = nil
		return err
	}
	m.Apex = slices.Clone(m.Apex)
	m.TXT = slices.Clone(m.TXT)
	f.Managed[z.Domain] = m
	return nil
}

// DeleteZone destroys the fake zone and all its records; absence is success.
func (f *Fake) DeleteZone(ctx context.Context, z zonehost.Zone) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls = append(f.Calls, "delete:"+z.Domain)
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.Zones[z.Domain] != z {
		return nil
	}
	delete(f.Zones, z.Domain)
	delete(f.Managed, z.Domain)
	for key, stored := range f.keys {
		if stored == z {
			delete(f.keys, key)
		}
	}
	return nil
}
