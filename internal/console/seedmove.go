package console

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"slices"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// refuseSeedMove answers a move of a seed that is not placed (--from) or
// not committed (import) with the deck's sentence (spec §5.8). Both move
// doors call it after their gate and before their transition, so each
// answers the sentence itself; the transitions refuse it again under the
// record CAS.
func (s *Server) refuseSeedMove(w http.ResponseWriter, rec *provision.Record) bool {
	if b := rec.Seed.MoveBlock(); b != "" {
		jsonError(w, http.StatusConflict, provision.SeedMoveSentence(b))
		return true
	}
	return false
}

// haRegion reports whether new hosts in region are born HA (region HA
// P1a): the region is listed in CONSOLE_HA_REGIONS. The home region "" is
// matched by the console's home code.
func (s *Server) haRegion(region string) bool {
	if region == "" {
		region = s.cfg.HomeRegion
	}
	return region != "" && slices.Contains(s.cfg.HARegions, region)
}

func (s *Server) haCreate(region, pool string) bool {
	if !s.haRegion(region) {
		return false
	}
	if region == "" {
		region = s.cfg.HomeRegion
	}
	pools := s.haPools[region]
	return s.haScopeInvalid || len(pools) == 0 || slices.Contains(pools, pool)
}

func (s *Server) poolInHAPools(region, pool string) bool {
	pools := s.haPools[s.homeRegionOut(region)]
	return len(pools) > 0 && slices.Contains(pools, pool)
}

// shouldStampHA is the one place a create decides a record is born HA: an
// instance-kind record with no role, in an HA region. Static records and
// replicas are never stamped: boxes ignore non-instance kinds, and a
// stamped static would make its app's moves and places refuse. A record
// with a runtime is never stamped either (Plan 4 row 3.3): a rootfs instance
// runs on one box (spec C7), even on a single-tenant deployment whose region
// is in CONSOLE_HA_REGIONS.
func (s *Server) shouldStampHA(rec provision.Record) bool {
	return rec.KindOrDefault() == "instance" && rec.Role == "" && rec.Runtime == "" && s.haCreate(rec.Region, rec.Pool)
}

// haMoveSentence is RHA-P1a-C1 (approved): name is the host's region.
func haMoveSentence(name string) string {
	return fmt.Sprintf("%s has high availability turned on. offline moves into or out of it are not available yet", name)
}

// haImportSentence is RHA-P1a-C2 (approved): name is the target region.
func haImportSentence(name string) string {
	return fmt.Sprintf("%s has high availability turned on. imports into it are not available yet", name)
}

// haTransferRegion names the first blocked boundary. The immutable flag
// survives switch-off; static records are exempt only from regional checks.
func (s *Server) haTransferRegion(rec *provision.Record, to string) string {
	from := s.homeRegionIn(rec.Region)
	to = s.homeRegionIn(to)
	if rec.HA {
		return s.offlineName(from)
	}
	if from == to || rec.KindOrDefault() == "static" {
		return ""
	}
	if s.haRegion(from) {
		return s.offlineName(from)
	}
	if s.haRegion(to) {
		return s.offlineName(to)
	}
	return ""
}

// refuseHAImport also honours an immutable flag after region switch-off.
func (s *Server) refuseHAImport(w http.ResponseWriter, rec *provision.Record) bool {
	if rec.HA || s.haRegion(rec.Region) {
		jsonError(w, http.StatusConflict, haImportSentence(s.offlineName(rec.Region)))
		return true
	}
	return false
}

// placeSeedReadFailed is carlos apps place's answer when the strict read of
// the app's records fails, before anything has moved. The listing after the
// placement is written keeps main's sentence (placeInstancesFailed).
const placeSeedReadFailed = "could not update this app's instances. Try again."

// placeRecords is carlos apps place's read of the app's records, before
// any write (preflight M8(a)): a place re-homes every record of the app,
// so it is a move of each, and the move rules (placeRootfsBlock,
// placeSeedBlock) judge what it reads. It reads the app's records
// strictly, under judge (a record its slot no longer vouches for is not one
// of them; nil reads as today). A record it cannot read could be anything,
// so it is an error and the place is refused. A record deleted between the
// listing and its read (the race the place's own walk skips) is read again
// once.
//
// No cap: the place walks every record of the app, and a cap would refuse
// a large app's place for good.
func placeRecords(ctx context.Context, st release.Store, judge *provision.LifetimeJudge, acct, app string) ([]provision.Record, error) {
	ctx, cancel := context.WithTimeout(ctx, instanceStoreTimeout)
	defer cancel()
	recs, unreadable, err := provision.ListRecordsStrictJudged(ctx, st, judge, acct, app, math.MaxInt)
	if errors.Is(err, os.ErrNotExist) {
		recs, unreadable, err = provision.ListRecordsStrictJudged(ctx, st, judge, acct, app, math.MaxInt)
	}
	if err != nil {
		return nil, err
	}
	if len(unreadable) > 0 {
		hosts := make([]string, 0, len(unreadable))
		for h := range unreadable {
			hosts = append(hosts, h)
		}
		slices.Sort(hosts)
		return nil, fmt.Errorf("records that do not read: %v", hosts)
	}
	return recs, nil
}

// placeSeedBlock is the place's seed rule: the first record's MoveBlock,
// "" when none blocks.
func placeSeedBlock(recs []provision.Record) string {
	for _, rec := range recs {
		if b := rec.Seed.MoveBlock(); b != "" {
			return b
		}
	}
	return ""
}

// placeHABlock checks only records whose normalized region will change.
func (s *Server) placeHABlock(recs []provision.Record, to string) string {
	for i := range recs {
		if region := s.haTransferRegion(&recs[i], to); region != "" {
			return region
		}
	}
	return ""
}

// placeRootfsBlock is the place's runtime rule: true when any record of the
// app has a runtime (rootfs-v1, or one this build does not know), which
// never moves. The place then writes nothing, so no placement is left
// half-applied.
func placeRootfsBlock(recs []provision.Record) bool {
	for _, rec := range recs {
		if rec.Runtime != "" {
			return true
		}
	}
	return false
}

// placeRootfsRoutes is the same rule over the registry: true when any route
// of the app has a runtime, so a route whose record is gone or not yet
// listed refuses the place too, before any write.
func placeRootfsRoutes(routes []registry.Route, acct, app string) bool {
	for _, rt := range routes {
		if rt.Account == acct && rt.App == app && rt.Runtime != "" {
			return true
		}
	}
	return false
}

// rootfsMoveWords is RFS-3-C23, the move doors' sentence for an instance
// with a runtime, filled with its host.
const rootfsMoveWords = "%s is a rootfs instance, and a rootfs instance does not move. create a new instance where you want it"

// rootfsPlaceWords is RFS-3-C24, carlos apps place's sentence for an app
// with any instance with a runtime.
const rootfsPlaceWords = "this app's instances are rootfs instances, which do not move. create new instances where you want them"

// refuseRootfsMove answers a move of an instance with a runtime with C23.
// Every move door calls it beside refuseSeedMove, after its gate and before
// its transition, which refuses the record again under its CAS
// (provision.RootfsMoveError).
func (s *Server) refuseRootfsMove(w http.ResponseWriter, rec *provision.Record) bool {
	if rec.Runtime != "" {
		jsonError(w, http.StatusConflict, fmt.Sprintf(rootfsMoveWords, rec.Host))
		return true
	}
	return false
}

// rootfsMoveRefused is a move door's sentence (C23) for a transition the
// record's runtime refused under its CAS, "" for any other error.
func rootfsMoveRefused(err error) string {
	var refusal *provision.RootfsMoveError
	if errors.As(err, &refusal) {
		return fmt.Sprintf(rootfsMoveWords, refusal.Host)
	}
	return ""
}

// rootfsMoveConflict is carlos apps place's sentence (C24) for a write the
// record's runtime refused under its CAS, "" for any other error.
func rootfsMoveConflict(err error) string {
	var refusal *provision.RootfsMoveError
	if errors.As(err, &refusal) {
		return rootfsPlaceWords
	}
	return ""
}

// haMoveConflict is RHA-P1a-C1 for a write SetRecordRegion refused under
// its CAS because the record is HA (provision.HAMoveError), naming the
// record's region as the place's preflight does; "" for any other error.
func (s *Server) haMoveConflict(err error) string {
	var refusal *provision.HAMoveError
	if errors.As(err, &refusal) {
		return haMoveSentence(s.offlineName(refusal.Region))
	}
	return ""
}

// seedMoveConflict is the sentence of a write the record's seed refused
// under its CAS (provision.SeedMoveError), "" for any other error.
func seedMoveConflict(err error) string {
	var refusal *provision.SeedMoveError
	if errors.As(err, &refusal) {
		return provision.SeedMoveSentence(refusal.Block)
	}
	return ""
}
