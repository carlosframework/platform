// Package zonehost manages DNS zones for bought domains.
package zonehost

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/domains"
)

type ApexTarget struct{ IP, Region, SetID, HealthCheckID string }
type TXT struct{ Name, Value string }

// ManagedSet is every record the platform owns in a bought domain's zone.
// The empty set is an unpointed zone: it exists, but nothing in it points
// anywhere. A pointed zone is always built by ManagedFor.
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
	// The empty ManagedSet deletes exactly those managed sets (unpointing).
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

// ManagedFor is the one canonical set for a pointed zone: the apex targets,
// www, and, when proof is non-nil, the proof TXT for the apex and for www.
// Every writer of a pointed zone uses it, so every write is the same set and
// rewriting it is a no-op. It names nothing beyond the apex and www.
func ManagedFor(domain string, apex []ApexTarget, proof func(host string) TXT) ManagedSet {
	m := ManagedSet{Apex: slices.Clone(apex), WWW: true}
	if proof != nil {
		m.TXT = []TXT{proof(domain), proof("www." + domain)}
	}
	return m
}

// Validate accepts the empty set (an unpointed zone) or a set with at least
// one apex target. www and proof records never stand without an apex.
func (m ManagedSet) Validate() error {
	if len(m.Apex) == 0 {
		if m.WWW || len(m.TXT) > 0 {
			return fmt.Errorf("zonehost: www and TXT records require an apex target")
		}
		return nil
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
