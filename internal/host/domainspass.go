package host

import (
	"context"

	"github.com/carlosframework/platform/internal/domains"
)

// The domains loop's pass, as domainsLoop (agent.go) arms it: the
// housekeeper duty it runs and the app index it reads through.

// armDomainsIndex gives the domains pass its app index (S3 polling 5 design
// §3.3) when the change index is armed: one index for the loop's life, read
// through the process's watch. Disarmed, and on a box whose watch was never
// armed (a fleet box), every pass lists apps/ flat as before; the pass logs
// "domains: index build (<n> keys)" per build and "domains: index plan has
// <n> changes; reconciling from the bucket" per live pass.
func armDomainsIndex(cfg *domains.Config, getenv func(string) string) {
	if !changeIndexArmed(getenv) {
		return
	}
	cfg.Index = domains.NewAppIndex()
	cfg.Watch = armedChangeWatch.Load
}

// domainsDuty wraps one domains reconcile pass as a housekeeper duty. The
// pass is deployment-wide state — materializing routes from claims, minting
// platform-domain and canary hosts, purging trashed apps — with one correct
// writer, and since multi-region (spec 2026-08-20) every platform box in a
// deployment carries PLATFORM_APPS_DOMAIN (the per-account wildcards and the
// steering probe need it), so an ungated loop would be N reconcilers racing
// over the same records. Gating on the lease is what makes the env safe to
// set fleet-wide. (The DNS/TLS health stamps are NOT in this pass: they are
// per-box, domains.StampHealth, run by domainsLoop on every box — #303.) Single-box
// deployments are unchanged: the one box always holds the lease. A box that
// never contends (a fleet box) never runs the pass — which is right, the
// pass is a platform-box job.
func domainsDuty(pass func(context.Context) error) housekeeperDuty {
	return housekeeperDuty{"domains reconcile", func(ctx context.Context) error {
		if pass == nil {
			return nil
		}
		return pass(ctx)
	}}
}
