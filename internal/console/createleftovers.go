// The leftover-replica rail on the instance and sidecar create doors
// (discussion #199). This is a stopgap, not the fix.
//
// A hibernating record's replica lives at instances/<host> and a residence
// move stages one at moves/<host>/, or for an offline move at
// moves/@offline/<host>/<move>/replica/. All are keyed by HOST, and
// deleting the record leaves them behind (deliberately: retiring a record is
// not destroying its data). So whoever next creates a record on the same host
// inherits the old database, on its first wake or through `carlos db pull`.
// The full fix is being designed separately. Until it lands, the create
// doors refuse a new record on a host whose replica or staging prefix in this
// console's data bucket still holds an LTX file, and refuse on uncertainty
// when the bucket cannot be read.
//
// The console can only check replicas in its own region's bucket. Data a
// deleted record left on a box's disk is beyond it: a pooled record's
// database on its pool box, every record on a console with no data bucket,
// and a local database in this region whose bucket prefix is clean. None of
// those is proved safe here; they are the box owner binding's to close
// (docs/superpowers/notes/2026-11-30-h3-m6-box-owner-binding.md).
//
// For legacy creates the check only sees THIS console's region. The create
// doors, the move doors and the place door all go through one admission
// rule (dataTransferRefusal, datatransfer.go): in sight, this bucket check;
// out of sight (another region's bucket, a fleet), an active hostname
// history that examined the destination and still covers it, else 409
// (hunt H3-M6). A pooled record keeps no replica of its own and is created
// unchecked here: its leftovers are local, on the pool box, and not this
// rail's to see. A console with no data bucket configured checks nothing,
// which does not make its boxes' local leftovers safe. Plain HA data
// creates instead require home, unpooled data with a bounded whole-prefix
// proof and retain the staging check. Uninspectable home data fails
// closed; remote and pooled data is refused.

package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// leftoverCheckApplies reports whether a record homed in region, in pool,
// can be checked from here: the data bucket is configured, and the record's
// data would live in it. The residency rules are resolveReplica's: a pooled
// record's data is on the pool's own box; a fleet placement is never this
// console's to read, whatever its own region string says; and otherwise the
// record's region must equal the console's ("" == "" on the home region and
// on a single-region deployment). Applies means the bucket replica can be
// checked, nothing more: a local database on the box is not seen.
func (s *Server) leftoverCheckApplies(region, pool string) bool {
	if s.cfg.HibernateBucket == "" || pool != "" {
		return false
	}
	if _, fleet := registry.FleetPlacement(region); fleet {
		return false
	}
	return region == s.cfg.Region
}

// leftoverOutOfSight reports whether a record homed in region, in pool,
// keeps a host-keyed replica this console cannot read: a data bucket is
// configured here (a console with none checks nothing), the record is
// unpooled (a pooled record keeps no replica of its own), and its data
// lives in another region's bucket or on a fleet. Such a create cannot be
// proved free of a deleted record's data from here (H3-M6). Pooled records
// and consoles with no data bucket are not out of sight here, and not
// proved safe either: their leftovers are local, on a box, and only the
// box owner binding can refuse them.
func (s *Server) leftoverOutOfSight(region, pool string) bool {
	if s.cfg.HibernateBucket == "" || pool != "" {
		return false
	}
	if _, fleet := registry.FleetPlacement(region); fleet {
		return true
	}
	return region != s.cfg.Region
}

// hostHoldsReplicaData reports whether host's replica prefix or its move
// staging prefix holds any LTX file, at any level from 0 to the snapshot
// level, or an offline move left a staged replica (holdsOfflineReplica). It
// stops at the first file. Every error is returned, never treated
// as "empty": the caller refuses on uncertainty.
//
// The listing goes through s.dbReplica, the db door's cached
// lease.ResolveReplica seam, so the reader here and the writer on the box
// cannot disagree about the bucket's endpoint, region or layout.
//
// Neither prefix may end in "/". litestream's S3 client lists
// <path>/<level>/, so MovesPrefix's own trailing slash would ask for
// moves/<host>//0000/, which matches nothing in S3 and would read every
// staged replica as absent. (The file client joins paths and forgives it,
// which is why TestLeftoverCheckListsTheExactS3Prefixes goes through the
// S3 client.) The slash litestream adds is also what keeps app.example.co
// from seeing app.example.com's files.
func (s *Server) hostHoldsReplicaData(ctx context.Context, host string) (bool, error) {
	return s.hostHoldsReplicaDataBeside(ctx, host, "")
}

// hostHoldsReplicaDataBeside is hostHoldsReplicaData for a host whose own
// offline move, own, is staged here (dataTransfer.ownStaging): that move's
// replica does not count. Everything else does, another move's replica and
// moves/<host>/ included. own "" exempts nothing.
func (s *Server) hostHoldsReplicaDataBeside(ctx context.Context, host, own string) (bool, error) {
	held, rd, err := s.replicaDataBesideOffline(ctx, host)
	if held || err != nil {
		return held, err
	}
	if p, ok := rd.(bucketProber); ok {
		return p.holdsOfflineReplica(ctx, host, own)
	}
	pages, err := s.dataBucketPages(ctx)
	if err != nil {
		return false, err
	}
	return holdsOfflineReplica(ctx, pages, host, own)
}

// replicaDataBesideOffline is the checks both share, and the reader of the
// replica prefix, which a test's file replica answers further probes from.
func (s *Server) replicaDataBesideOffline(ctx context.Context, host string) (bool, replicaReader, error) {
	loc := activator.HibernatePrefix(s.cfg.HibernatePrefix, host)
	held, res, err := s.prefixHoldsData(ctx, loc)
	if held || err != nil {
		return held, res.Client, err
	}
	if held, err := s.replicaPrefixesHoldData(ctx, strings.TrimSuffix(activator.MovesPrefix(host), "/")); held || err != nil {
		return held, res.Client, err
	}
	// Only the instance prefix can hold generations: a move of a
	// generations host is refused (spec §6.3), so its staging has none.
	held, err = s.prefixHoldsGenerations(ctx, loc, res.Client)
	return held, res.Client, err
}

// hostHoldsFiles reports whether anything is stored under host's files
// prefix: the sealed env file and keys a box publishes there for every
// instance it runs (internal/activator/escrow.go). They can be all that is
// left of an undone copy (seedLeavesData keeps them, #2113), and
// hostHoldsReplicaData cannot see them, so without this a create would be
// admitted over them. For creates only: a live instance's files are its own.
//
// With seeded, a high availability lock counts too. A box takes a host with
// one as high availability from then on and never places a seed there
// (restoreRow), so the copy could not wake. An ordinary lock is taken once it
// has expired, and doesn't count.
//
// Two creates don't ask: an import while the hostname history is on, whose
// box checks the whole prefix itself (SeedSource.CheckStorage), and an
// instance at fixed addresses, which never loads the files. A console with no
// data bucket has nowhere to look. One with a bucket and no client for it
// cannot say, except that a seeded create is about to be refused for that by
// its own door.
func (s *Server) hostHoldsFiles(ctx context.Context, host string, seeded bool) (bool, error) {
	if s.cfg.SeedData == nil {
		if s.cfg.HibernateBucket == "" || seeded {
			return false, nil
		}
		return false, errors.New("no client for the data bucket")
	}
	prefix := activator.HibernatePrefix(s.cfg.HibernatePrefix, host)
	if class, err := firstHALeftover(ctx, s.cfg.SeedData, prefix+"/files/"); class != "" || err != nil {
		return class != "", err
	}
	if !seeded {
		return false, nil
	}
	v, err := s.hostLock(ctx, prefix)
	if err != nil {
		return false, err
	}
	return v.HAOn() || len(v.Unknown) > 0, nil
}

// readHostLock reads the lock as a box does (lease.ReadLock): only the
// store's own word that there is no such key is an absent lock. The data
// store's Get takes any 404 for one, an endpoint that is not the store
// included, and a create let through on that would never wake.
func (s *Server) readHostLock(ctx context.Context, prefix string) (hafresh.View, error) {
	return lease.ReadLock(ctx, s.cfg.HibernateBucket, prefix, s.cfg.HibernateRegion)
}

// offlineReplicaMark is in the key of every object of a staged replica
// (moves.OfflineReplicaPrefix), and of nothing else a move keeps there: an
// abort may keep the archive of an instance's files, which no wake reads.
const offlineReplicaMark = "/replica/"

// offlineStagingPage is how many keys one listing of an offline move's
// objects asks for. A move keeps a handful beside its replica, so one page
// nearly always answers.
const offlineStagingPage = 100

// storeHoldsOfflineReplica is holdsOfflineReplica over a store, which must
// have a bounded listing.
func storeHoldsOfflineReplica(ctx context.Context, st release.Store, host string) (bool, error) {
	pages, ok := st.(release.PageLister)
	if !ok {
		return false, errors.New("the data bucket has no bounded listing")
	}
	return holdsOfflineReplica(ctx, pages, host, "")
}

// holdsOfflineReplica reports whether any offline move of host but own ("" for
// no exception) left a staged replica in the bucket pages lists. It stops at
// the first key of one, and steps over own's replica whole, however many
// pages it would fill. A short page is not the end (release.ListEvidence says
// why): only a page with no keys is.
func holdsOfflineReplica(ctx context.Context, pages release.PageLister, host, own string) (bool, error) {
	prefix, after := moves.OfflineHostPrefix(host), ""
	if prefix == "" {
		return false, fmt.Errorf("%q is not a hostname", host)
	}
	exempt := ""
	if own != "" {
		if exempt = moves.OfflineReplicaPrefix(host, own); exempt == "" {
			return false, fmt.Errorf("%q is not a move's id", own)
		}
	}
	for {
		keys, err := pages.ListPage(ctx, prefix, after, offlineStagingPage)
		if err != nil {
			return false, fmt.Errorf("list %s: %w", prefix, err)
		}
		if len(keys) == 0 {
			return false, nil
		}
		for _, k := range keys {
			if !strings.HasPrefix(k, prefix) {
				return false, fmt.Errorf("list %s: a key outside the prefix", prefix)
			}
			if k <= after {
				return false, fmt.Errorf("list %s: a page that does not move past %s", prefix, after)
			}
			after = k
			if exempt != "" && strings.HasPrefix(k, exempt) {
				// "0" is the byte after "/": every key of the replica sorts
				// before this, and every later key after it.
				after = strings.TrimSuffix(exempt, "/") + "0"
				break
			}
			if strings.Contains(k[len(prefix):], offlineReplicaMark) {
				return true, nil
			}
		}
	}
}

// replicaPrefixesHoldData keeps one level walker for HA and legacy callers.
func (s *Server) replicaPrefixesHoldData(ctx context.Context, prefixes ...string) (bool, error) {
	for _, prefix := range prefixes {
		if held, _, err := s.prefixHoldsData(ctx, prefix); held || err != nil {
			return held, err
		}
	}
	return false, nil
}

// prefixHoldsData resolves prefix and walks its levels. A prefix whose
// resolution found head.json (spec 2026-11-12 §3) holds data whatever
// its root levels say: that read is the resolution's own, so the answer
// costs no request.
func (s *Server) prefixHoldsData(ctx context.Context, prefix string) (bool, lease.Resolved, error) {
	res, err := s.dbReplica(ctx, prefix, "", time.Time{})
	if err != nil {
		return false, res, fmt.Errorf("replica client for %s: %w", prefix, err)
	}
	if res.HeadFound {
		return true, res, nil
	}
	for level := 0; level <= dbdoor.MaxLevel; level++ {
		found, err := anyLTXFile(ctx, res.Client, level)
		if err != nil {
			return false, res, fmt.Errorf("list %s level %d: %w", prefix, level, err)
		}
		if found {
			return true, res, nil
		}
	}
	return false, res, nil
}

// bucketProber is a replica reader that answers the bucket probes itself: a
// test's file replica. The resolver's S3 clients do not, and are probed
// through their bucket (dataBucketPages).
type bucketProber interface {
	holdsGenerations(ctx context.Context) (bool, error)
	holdsOfflineReplica(ctx context.Context, host, own string) (bool, error)
}

// dataBucketPages is the bounded listing of this console's data bucket,
// through the store the resolver reads head.json with (lease.NewFilesStore).
func (s *Server) dataBucketPages(ctx context.Context) (release.PageLister, error) {
	if s.cfg.HibernateBucket == "" {
		return nil, errors.New("no data bucket to list")
	}
	st, err := lease.NewFilesStore(ctx, s.cfg.HibernateBucket, s.cfg.HibernateRegion)
	if err != nil {
		return nil, fmt.Errorf("data bucket store: %w", err)
	}
	pages, ok := st.(release.PageLister)
	if !ok {
		return nil, errors.New("the data bucket has no bounded listing")
	}
	return pages, nil
}

// prefixHoldsGenerations reports whether prefix holds any object under a
// g-* name: a generation no head.json names (a take whose head write
// lost, or a whole-prefix delete that stopped part way) is still a
// deleted instance's database. One bounded LIST (max-keys 1) of
// <prefix>/g- on the replica's own bucket (dataBucketPages). It fails
// closed: a probe that cannot run is an error, and the rail refuses.
func (s *Server) prefixHoldsGenerations(ctx context.Context, prefix string, rd replicaReader) (bool, error) {
	if p, ok := rd.(bucketProber); ok {
		return p.holdsGenerations(ctx)
	}
	pages, err := s.dataBucketPages(ctx)
	if err != nil {
		return false, fmt.Errorf("%s generations: %w", prefix, err)
	}
	keys, err := pages.ListPage(ctx, prefix+"/g-", "", 1)
	if err != nil {
		return false, fmt.Errorf("list %s generations: %w", prefix, err)
	}
	return len(keys) > 0, nil
}

// anyLTXFile reports whether one level lists at least one file.
func anyLTXFile(ctx context.Context, rd replicaReader, level int) (bool, error) {
	itr, err := rd.LTXFiles(ctx, level, 0, false)
	if err != nil {
		return false, err
	}
	defer itr.Close()
	if itr.Next() {
		return true, nil
	}
	return false, itr.Err()
}

// leftoverCreate is one create as the rail needs it.
type leftoverCreate struct {
	sidecar            bool
	HAData             bool   // prospective plain HA socket, before stamping
	files              bool   // leftover published files refuse it too (hostHoldsFiles)
	seeded             bool   // and so does a high availability lock
	logTag             string // "api instances create <sqid>/<app>"
	host, region, pool string
	// exists reads the record this create would write.
	exists func(ctx context.Context) (bool, error)
	// duplicate and readFailed are the door's OWN answers to a record that
	// already exists and to a store read that failed, byte for byte.
	duplicate, readFailed doorRefusal
	// taken and unsure are the rail's 409 and 503 sentences.
	taken, unsure string
	// subject names what is created in the shared rule's refusals
	// (dataTransferRefusal): "the sidecar <name>", or the host when "".
	subject string
	// proofExempt is a create that needs no proof out of sight. A --from
	// copy or a region import: its own door refuses every region but this
	// console's ("a copy stays in its source's region", "an import runs in
	// this console's region"), so it is never out of sight and the rail
	// checks it as usual. A file seed on a fleet IS admitted out of sight
	// (seedfile.go beginFileSeed), and is safe only because its box refuses
	// it over anything it cannot attribute to this seed: a replica without
	// this seed's placement marker (fleetSeedNotOwn), anything staged for
	// the host (fleetSeedStagingRefusal), and a local database this seed did
	// not place (seedOverUnattributedData, H3-M6 round 2). A static or
	// service record: it never wakes a database, and its kind cannot
	// change (provision.ErrKindChange).
	proofExempt bool
}

// instanceDoorAnswers fills in what the instance create door
// (handleAPIInstanceCreate) says for c: duplicate and readFailed are the
// same two answers its own CreateRecord call gives.
func instanceDoorAnswers(c leftoverCreate) leftoverCreate {
	c.duplicate = doorRefusal{Status: http.StatusConflict, Msg: "instance " + c.host + " already exists"}
	c.readFailed = doorRefusal{Status: http.StatusBadGateway, Msg: "could not create the instance — try again"}
	c.taken = c.host + " still holds data from a deleted instance. Choose another address, or ask an operator to purge it."
	c.unsure = "could not check whether " + c.host + " is free. Try again."
	return c
}

// leftoverReplicaRefusal is the rail as the doors call it. It answers nil
// when the create may go ahead: the record is unchecked here (pooled, or no
// data bucket; exempt out of sight), or the shared admission rule
// (dataTransferRefusal) admits it. A prospective HA data create keeps its
// own whole-prefix proof. Otherwise it answers 409 or 503: taken and
// unsure in sight, the rule's own sentences out of sight. The store's own
// error is logged and never returned: it carries the bucket name.
//
// It reads the record first. A create retried after a lost response finds
// its own record there, and that record's live replica fills the prefix,
// so without the read the retry would be told the address holds a deleted
// instance's data (or, in an S3 outage, to try again). It gets the door's
// ordinary duplicate answer instead. A failed read is not "absent": it gets
// the door's own failure. The create stays create-only, so a record that
// appears after this read still loses the CAS in the write.
//
// The rail gets its own instanceStoreTimeout and runs off the request's
// context rather than the door's, whose budget earlier reads have spent
// some of. The door must likewise take a fresh budget for its write after
// this returns.
func (s *Server) leftoverReplicaRefusal(parent context.Context, c leftoverCreate) *doorRefusal {
	if !c.HAData && !s.leftoverCheckApplies(c.region, c.pool) &&
		(c.proofExempt || !s.leftoverOutOfSight(c.region, c.pool)) {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, instanceStoreTimeout)
	defer cancel()
	exists, err := c.exists(ctx)
	if err != nil {
		log.Printf("console: %s: read existing record for %s: %v", c.logTag, c.host, err)
		return &c.readFailed
	}
	if exists {
		return &c.duplicate
	}
	if !c.HAData {
		// The shared admission rule (datatransfer.go): the bucket check in
		// sight, with this door's own sentences; an active, examined and
		// covering history out of sight.
		subject := c.subject
		if subject == "" {
			subject = c.host
		}
		return s.dataTransferRefusal(ctx, dataTransfer{
			creating: true,
			files:    c.files,
			seeded:   c.seeded,
			logTag:   c.logTag,
			recs:     []transferRec{{c.host, c.pool}},
			to:       c.region,
			what:     func(place string) string { return subject + " can't be created in " + place },
			taken:    func(string) string { return c.taken },
			unsure:   c.unsure,
		})
	}
	kind := "instance"
	if c.sidecar {
		kind = "sidecar"
	}
	name := s.offlinePlace(c.region)
	if s.haScopeInvalid {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: fmt.Sprintf(haCapacityUnknownRefusal, name), haCapacityRetryAfter: 60}
	}
	if len(s.haPools[s.homeRegionOut(c.region)]) > 0 {
		return s.scopedHALeftoverRefusal(ctx, c, kind, name)
	}
	if s.homeRegionIn(c.region) != "" || c.pool != "" {
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf("high availability data creation is not available yet in %s. use the console's home region without a pool.", name)}
	}
	unsure := fmt.Sprintf("could not check this %s's data in %s. nothing was created. try again. persistent failures may require an operator to check data access for this region.", kind, name)
	if s.cfg.SeedData == nil || !s.leftoverCheckApplies(c.region, c.pool) {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: unsure}
	}
	prefix := activator.HibernatePrefix(s.cfg.HibernatePrefix, c.host) + "/"
	class, proofErr := firstHALeftover(ctx, s.cfg.SeedData, prefix)
	if proofErr != nil {
		log.Printf("console: %s: HA prefix check for %s: %v", c.logTag, c.host, proofErr)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: unsure}
	}
	if class != "" {
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf("%s still holds %s from a deleted %s. choose another address, or ask an operator to purge it.", c.host, class, kind)}
	}
	// The whole-prefix proof covered every instance level. Move staging
	// remains a separate prefix and must still be checked at all levels, and
	// so must what offline moves staged under their own ids.
	held, err := s.replicaPrefixesHoldData(ctx, strings.TrimSuffix(activator.MovesPrefix(c.host), "/"))
	if err == nil && !held {
		held, err = storeHoldsOfflineReplica(ctx, s.cfg.SeedData, c.host)
	}
	taken := fmt.Sprintf("%s still holds replica from a deleted %s. choose another address, or ask an operator to purge it.", c.host, kind)
	if err != nil {
		log.Printf("console: %s: leftover replica check for %s: %v", c.logTag, c.host, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: unsure}
	}
	if held {
		log.Printf("console: %s: refused: %s still holds replica data from a deleted record (#199); purge it to free the host", c.logTag, c.host)
		return &doorRefusal{Status: http.StatusConflict, Msg: taken}
	}
	return nil
}

func (s *Server) scopedHALeftoverRefusal(ctx context.Context, c leftoverCreate, kind, name string) *doorRefusal {
	unsure := &doorRefusal{Status: http.StatusServiceUnavailable,
		Msg: fmt.Sprintf("could not check this %s's data in %s. nothing was created. try again. persistent failures may require an operator to check data access for this region.", kind, name), haCapacityRetryAfter: 60}
	store := s.cfg.HADataStores[s.homeRegionOut(c.region)]
	if s.cfg.HibernateBucket == "" || store == nil {
		return unsure
	}
	taken := func(class string) *doorRefusal {
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf("%s still holds %s from a deleted %s. choose another address, or ask an operator to purge it.", c.host, class, kind)}
	}
	for i, prefix := range []string{activator.HibernatePrefix(s.cfg.HibernatePrefix, c.host) + "/", activator.MovesPrefix(c.host)} {
		class, err := firstHALeftover(ctx, store, prefix)
		if err != nil {
			log.Printf("console: %s: HA prefix check for %s: %v", c.logTag, c.host, err)
			return unsure
		}
		if class != "" {
			if i == 1 {
				class = "replica"
			}
			return taken(class)
		}
	}
	held, err := storeHoldsOfflineReplica(ctx, store, c.host)
	if err != nil {
		log.Printf("console: %s: HA prefix check for %s: %v", c.logTag, c.host, err)
		return unsure
	}
	if held {
		return taken("replica")
	}
	return nil
}
