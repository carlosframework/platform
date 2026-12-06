package provision

import (
	"context"
	"errors"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// HAIngressRoutes projects routing metadata from a complete cached record walk.
// A zero route retains a known name whose evidence refuses forwarding. No
// returned route contains a local path, proxy, or provisioning authority.
func (sn *ViewSnapshot) HAIngressRoutes(region string) (map[string]registry.Route, error) {
	if sn == nil || !sn.Complete {
		return nil, errors.New("HA ingress: incomplete record view")
	}
	s := sn.Store(uncachedStore{})
	records, unread, err := ListAllRecordsStrict(context.Background(), s)
	if err != nil {
		return nil, err
	}
	out, err := HAIngressRoutesFromRecords(context.Background(), s, records, region)
	for host := range unread {
		out[host] = registry.Route{}
	}
	return out, err
}

// HAIngressRoutesFromRecords consumes the instance pass's scan before its pool
// filter. Manifests are read once per app, through the same store as that pass.
func HAIngressRoutesFromRecords(ctx context.Context, s release.Store, records []Record, region string) (map[string]registry.Route, error) {
	out := map[string]registry.Route{}
	counts := map[string]int{}
	for _, rec := range records {
		counts[rec.Host]++
	}
	apps := map[string]bool{}
	for _, rec := range records {
		if rec.Region != region && (!rec.Retired || !rec.HA) {
			continue
		}
		if !rec.HA && !rec.Retired {
			continue
		}
		out[rec.Host] = registry.Route{}
		_, fleet := registry.FleetPlacement(rec.Region)
		if counts[rec.Host] != 1 || rec.Retired || !ValidHostShape(rec.Host) || ValidateShape(rec) != nil || rec.Channel == "" || !rec.HA || rec.KindOrDefault() != "instance" || !rec.HibernateOrDefault() || rec.Unit != "" || rec.Addr != "" || len(rec.Addrs) != 0 || fleet || rec.FleetBox != "" || rec.Role == "replica" || rec.ReplicaAssignment != nil || rec.Move != nil || len(rec.Maintenance) != 0 || rec.Seed.Unfinished() || rec.Seed.BlocksRun() || rec.Demo != nil || rec.DemoClaim != nil {
			continue
		}
		key := rec.Account + "/" + rec.App
		allowed, seen := apps[key]
		if !seen {
			tomb, err := release.ReadAppTombstone(ctx, s, rec.Account, rec.App)
			if err == nil && tomb == nil {
				m, err := GetManifest(ctx, s, rec.Account, rec.App)
				allowed = err == nil && m.Schema == 1 && m.App == rec.App
			}
			apps[key] = allowed
		}
		if !allowed {
			continue
		}
		out[rec.Host] = registry.Route{Host: rec.Host, Account: rec.Account, App: rec.App, Pool: rec.Pool, Region: rec.Region, HA: true, Incarnation: rec.Incarnation, ServingSeq: rec.MoveSeq}
	}
	return out, nil
}

// ScanHAIngress uses the instance pass's judged scan without changing routes,
// withdrawing pools, or running any reconciliation hooks.
func ScanHAIngress(ctx context.Context, s release.Store, cfg ReconcileConfig) ([]Record, error) {
	cfg.HAIngress = func([]Record, error) {}
	sc, err := scanInstanceRecords(WithLifetimes(ctx, cfg.Judge), s, cfg, nil, nil)
	return sc.ingress, sc.ingressError(err)
}

// ingressError is the scan's error for HA ingress: an incomplete scan, and a
// filtered one (Coverage.Certifies, the one whole-set rule), certify no
// ingress set. A pass with ingress from the scan never filters (rule 8), so
// the second holds only under ForceFilteredForTest, or if that rule broke.
func (sc recordScan) ingressError(err error) error {
	if sc.readFailed || sc.partial || len(sc.unread) > 0 || len(sc.protect) > 0 {
		err = errors.Join(err, errors.New("HA ingress: incomplete instance scan"))
	}
	if !sc.cov.Certifies(true) {
		err = errors.Join(err, errors.New("HA ingress: filtered scan certifies no ingress set"))
	}
	return err
}
