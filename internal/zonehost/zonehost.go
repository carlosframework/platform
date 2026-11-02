// Package zonehost manages DNS zones for bought domains.
package zonehost

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	"github.com/carlosframework/platform/internal/domains"
)

type ApexTarget struct{ IP, Region, SetID, HealthCheckID string }
type TXT struct{ Name, Value string }
type ManagedSet struct {
	Apex []ApexTarget
	WWW  bool
	TXT  []TXT
}
type Zone struct{ ID, Domain string }

type Host interface {
	// CreateZone is idempotent on key.
	CreateZone(ctx context.Context, domain, key string) (Zone, error)
	// DeleteZone destroys the zone's contents, including customer and email
	// records, then deletes the zone. A missing zone is success.
	DeleteZone(ctx context.Context, z Zone) error
	// SetManaged replaces apex A, www A and the apex/www challenge TXT sets.
	// All other name+type pairs belong to other writers and are left alone.
	SetManaged(ctx context.Context, z Zone, m ManagedSet) error
	Nameservers() []string
}

type ApexSource interface {
	ApexTargets(ctx context.Context) ([]ApexTarget, error)
}
type staticApex []ApexTarget

func StaticApex(ips []string) ApexSource {
	targets := make(staticApex, len(ips))
	for i, ip := range ips {
		targets[i] = ApexTarget{IP: ip}
	}
	return targets
}
func (s staticApex) ApexTargets(ctx context.Context) ([]ApexTarget, error) {
	return append([]ApexTarget(nil), s...), ctx.Err()
}

func (m ManagedSet) Validate() error {
	if len(m.Apex) == 0 {
		return fmt.Errorf("zonehost: at least one apex target is required")
	}
	latency := m.Apex[0].Region != ""
	ids := map[string]bool{}
	for _, a := range m.Apex {
		ip, err := netip.ParseAddr(a.IP)
		if err != nil || !ip.Is4() {
			return fmt.Errorf("zonehost: invalid apex IPv4 address %q", a.IP)
		}
		if (a.Region != "") != latency {
			return fmt.Errorf("zonehost: cannot mix plain and latency apex targets")
		}
		if latency {
			if a.SetID == "" {
				return fmt.Errorf("zonehost: latency target requires a set ID")
			}
			if ids[a.SetID] {
				return fmt.Errorf("zonehost: duplicate set ID %q", a.SetID)
			}
			ids[a.SetID] = true
		} else if a.SetID != "" || a.HealthCheckID != "" {
			return fmt.Errorf("zonehost: plain targets cannot carry a set ID or health check")
		}
	}
	return nil
}

// ValidateForZone applies the fixed TXT ownership boundary for both providers
// and test fakes. Plan 1 owns only the apex and www proof records.
func (m ManagedSet) ValidateForZone(z Zone) error {
	if err := m.Validate(); err != nil {
		return err
	}
	apex := strings.ToLower(strings.TrimSuffix(z.Domain, "."))
	if apex == "" || z.ID == "" {
		return fmt.Errorf("zonehost: zone ID and domain are required")
	}
	for _, txt := range m.TXT {
		name := strings.ToLower(strings.TrimSuffix(txt.Name, "."))
		if name != domains.ChallengeName(apex) && name != domains.ChallengeName("www."+apex) {
			return fmt.Errorf("zonehost: TXT name %q is outside the managed challenge names", txt.Name)
		}
	}
	return nil
}
