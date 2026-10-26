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

// shouldStampHA is the one place a create decides a record is born HA: an
// instance-kind record with no role, in an HA region. Static records and
// replicas are never stamped: boxes ignore non-instance kinds, and a
// stamped static would make its app's moves and places refuse.
func (s *Server) shouldStampHA(rec provision.Record) bool {
	return rec.KindOrDefault() == "instance" && rec.Role == "" && s.haRegion(rec.Region)
}

// haMoveSentence is RHA-P1a-C1 (approved): name is the host's region.
func haMoveSentence(name string) string {
	return fmt.Sprintf("%s has high availability turned on. offline moves into or out of it are not available yet", name)
}

// haImportSentence is RHA-P1a-C2 (approved): name is the target region.
func haImportSentence(name string) string {
	return fmt.Sprintf("%s has high availability turned on. imports into it are not available yet", name)
}

// refuseHAMove answers a move of a host whose record is HA with C1, on the
// record's flag alone (not a box switch). Every move door calls it straight
// after refuseSeedMove, before any write.
func (s *Server) refuseHAMove(w http.ResponseWriter, rec *provision.Record) bool {
	if rec.HA {
		jsonError(w, http.StatusConflict, haMoveSentence(s.offlineName(rec.Region)))
		return true
	}
	return false
}

// refuseHAImport answers an import into an HA region with C2, before any
// write. region is the record's (the target) region.
func (s *Server) refuseHAImport(w http.ResponseWriter, region string) bool {
	if s.haRegion(region) {
		jsonError(w, http.StatusConflict, haImportSentence(s.offlineName(region)))
		return true
	}
	return false
}

// placeSeedReadFailed is carlos apps place's answer when the strict read of
// the app's records fails, before anything has moved. The listing after the
// placement is written keeps main's sentence (placeInstancesFailed).
const placeSeedReadFailed = "could not update this app's instances. Try again."

// placeMoveBlock is carlos apps place's seed rule (preflight M8(a)): a
// place re-homes every record of the app, so it is a move of each. It reads
// the app's records strictly, under judge (a record its slot no longer
// vouches for is not one of them; nil reads as today), and returns the first record's MoveBlock, ""
// when none blocks, and the first record that is HA (nil when none is):
// a place re-homes it, and an HA host does not move. A record it cannot read could be anything, so it is an
// error and the place is refused. A record deleted between the listing and
// its read (the race the place's own walk skips) is read again once.
//
// No cap: the place walks every record of the app, and a cap would refuse
// a large app's place for good.
func placeMoveBlock(ctx context.Context, st release.Store, judge *provision.LifetimeJudge, acct, app string) (seed string, ha *provision.Record, err error) {
	ctx, cancel := context.WithTimeout(ctx, instanceStoreTimeout)
	defer cancel()
	recs, unreadable, err := provision.ListRecordsStrictJudged(ctx, st, judge, acct, app, math.MaxInt)
	if errors.Is(err, os.ErrNotExist) {
		recs, unreadable, err = provision.ListRecordsStrictJudged(ctx, st, judge, acct, app, math.MaxInt)
	}
	if err != nil {
		return "", nil, err
	}
	if len(unreadable) > 0 {
		hosts := make([]string, 0, len(unreadable))
		for h := range unreadable {
			hosts = append(hosts, h)
		}
		slices.Sort(hosts)
		return "", nil, fmt.Errorf("records that do not read: %v", hosts)
	}
	for i := range recs {
		if b := recs[i].Seed.MoveBlock(); b != "" {
			return b, nil, nil
		}
		if recs[i].HA && ha == nil {
			ha = &recs[i]
		}
	}
	return "", ha, nil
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
