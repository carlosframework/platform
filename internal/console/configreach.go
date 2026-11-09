package console

import (
	"context"
	"log"

	"github.com/carlosframework/platform/internal/appconfig"
)

// reachFacts gathers what the shared write classifier (appconfig.
// ClassifyWrite) needs beyond this box's registry: the app's provision
// records, fleet-wide, and what a qualifying box report says about each
// record's host.
//
// Both sources may be short, and each says so in the only way the
// classifier reads: a listing that failed or was truncated is
// RecordsComplete false, and a host no report can be joined to has no
// HostFact at all, which the classifier reads as unknown (never asleep,
// never managed). Reports are joined through remoteFacts' one accessor
// (TestRemoteFactsOneAccessor), so this answer and every page agree about
// which report belongs to a host.
func (s *Server) reachFacts(ctx context.Context, acct, app string) appconfig.ReachFacts {
	facts := appconfig.ReachFacts{Hosts: map[string]appconfig.HostFact{}}
	recs, truncated, err := s.listRecords(ctx, acct, app, instanceListMax)
	if err != nil {
		log.Printf("console: config reach %s/%s: records: %v", acct, app, err)
	}
	facts.RecordsComplete = err == nil && !truncated
	if len(recs) == 0 {
		return facts
	}
	remote := s.remoteFacts(ctx, acct, app)
	// A box report that did not read could hold a newer word about any
	// host (a move in flight): an incomplete read is unknown for every
	// host, never asleep or managed (spec: incomplete reports mean
	// unknown). The records are still collected.
	reportsOK := remote.complete()
	for _, rec := range recs {
		facts.Records = append(facts.Records, appconfig.ReachRecord{Host: rec.Host, Environment: rec.Environment})
		if !reportsOK {
			continue
		}
		rep := remote.host(rec)
		if rep == nil {
			continue
		}
		// Asleep only on a managed entry's word: an unmanaged process's
		// awake bit is not a sleep claim, and a down or mid-transition
		// host is not asleep either, it is something else.
		facts.Hosts[rec.Host] = appconfig.HostFact{
			Managed: rep.managed,
			Asleep:  rep.managed && !rep.awake && !rep.transient && !rep.down,
		}
	}
	return facts
}

// classifyConfigWrite is ClassifyWrite for one write to acct/app's envName
// bundle ("" = the default), over this box's registry and reachFacts: the
// settings page's Save and Retry, which say what reaches each copy fleet-
// wide. ok is false when this console has not looked: no registry
// configured, or one that will not open or list. A caller renders that as
// "could not tell", never as an empty answer.
//
// SCOPE: the registry is this console's OWN box's; routes on other boxes
// are not in it, which is what Unseen and the CLI's scope line are for.
func (s *Server) classifyConfigWrite(ctx context.Context, acct, app, envName string, keys []string) (appconfig.WriteReach, bool) {
	return s.classifyConfigWriteOver(ctx, acct, app, envName, keys, func() appconfig.ReachFacts {
		return s.reachFacts(ctx, acct, app)
	})
}

// classifyConfigWriteLocal is classifyConfigWrite over local facts only
// (appconfig.ReachFacts{}): no records listing and no box reports. It is the
// CLI config door's answer, whose notice already says "this machine's routes
// only", and it keeps that door's write inside its S3 and time budget
// (TestPerfWriteRoutesMeetTheBudget). Its honest local view has no Unseen
// hosts and no host facts, so no copy is called asleep.
func (s *Server) classifyConfigWriteLocal(ctx context.Context, acct, app, envName string, keys []string) (appconfig.WriteReach, bool) {
	return s.classifyConfigWriteOver(ctx, acct, app, envName, keys, func() appconfig.ReachFacts {
		return appconfig.ReachFacts{}
	})
}

// classifyConfigWriteOver is the two doors' shared body; facts is called
// only once the registry has answered.
func (s *Server) classifyConfigWriteOver(ctx context.Context, acct, app, envName string, keys []string, facts func() appconfig.ReachFacts) (appconfig.WriteReach, bool) {
	if s.cfg.Registry == "" {
		// Opening "" would hand sqlite a throwaway temp DB and answer
		// "no routes" having created a file to say it: handleAPIRoutes'
		// twin guard, and the same reasoning.
		return appconfig.WriteReach{}, false
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		log.Printf("console: api config: registry %s: %v", s.cfg.Registry, err)
		return appconfig.WriteReach{}, false
	}
	routes, err := reg.List()
	if err != nil {
		log.Printf("console: api config: registry list: %v", err)
		return appconfig.WriteReach{}, false
	}
	return appconfig.ClassifyWrite(ctx, s.cfg.Releases, routes, facts(), acct, app, envName, keys), true
}
