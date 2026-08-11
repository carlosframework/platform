package console

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// economicsPassInterval is how often the pass wakes. Each day's objects are
// create-only, so waking hourly costs one conditional GET per family once
// the day is written — and catches up promptly after a console restart.
const economicsPassInterval = time.Hour

// StartEconomicsPass runs economicsPass immediately and then hourly until
// ctx is done. Started from cmd/console's serve(), deliberately NOT from
// NewServer — the StartAlertWatcher rule: test servers never grow
// goroutines (alertwatch.go:44).
func (s *Server) StartEconomicsPass(ctx context.Context) {
	t := time.NewTicker(economicsPassInterval)
	defer t.Stop()
	for {
		if err := s.economicsPass(ctx, time.Now()); err != nil {
			log.Printf("console: economics pass: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// economicsPass runs the daily economics writes for now's UTC day: census,
// storage sweep, statements, bill pull. Each stage degrades independently —
// a failed stage logs and the next still runs, because a missing census day
// must not cost the month's statements (spec: error handling).
func (s *Server) economicsPass(ctx context.Context, now time.Time) error {
	date := usage.DayOf(now)
	if err := s.censusPass(ctx, date); err != nil {
		log.Printf("console: census pass %s: %v", date, err)
	}
	if err := s.storagePass(ctx, date); err != nil {
		log.Printf("console: storage pass %s: %v", date, err)
	}
	// Task 10 adds: s.statementsPass(ctx, now)
	// Task 12 adds: s.billPass(ctx, now)
	return nil
}

// censusPass snapshots per-account app/route counts, create-only. Counted by
// account NAME: release.RouteAccount normalizes a route with no account
// (Route.Account == "") to release.OpsAccount, the deployment operator's
// built-in account — so pre-accounts routes land in one place instead of
// scattering under "".
func (s *Server) censusPass(ctx context.Context, date string) error {
	key := usage.CensusDayKey(date)
	if _, _, err := s.cfg.Releases.Get(ctx, key); err == nil {
		return nil // today already written (by us or a sibling console)
	}
	// Guard both the unconfigured and the unmounted-volume case before
	// opening: registry.Open goes through sql.Open, which creates and
	// migrates an EMPTY sqlite file at whatever path it's given, missing
	// file or not. Left unguarded, a console booted with no registry path
	// or an unmounted registry volume would read that empty DB as zero
	// routes and CreateDayObject an all-zero census day — create-only, so
	// that day could never be corrected, plus a stray sqlite file left at
	// the registry path. Mirrors instanceHealth's same-shaped guard for the
	// empty-string case (apiinstances.go:207).
	if s.cfg.Registry == "" {
		return fmt.Errorf("console: census pass: no registry configured")
	}
	if _, err := os.Stat(s.cfg.Registry); err != nil {
		return fmt.Errorf("console: census pass: registry %s: %w", s.cfg.Registry, err)
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return err
	}
	routes, err := reg.List()
	if err != nil {
		return err
	}
	accounts := map[string]usage.CensusAccount{}
	apps := map[string]map[string]bool{}
	for _, rt := range routes {
		acct := release.RouteAccount(rt)
		c := accounts[acct]
		c.Routes++
		if apps[acct] == nil {
			apps[acct] = map[string]bool{}
		}
		if rt.App != "" && !apps[acct][rt.App] {
			apps[acct][rt.App] = true
			c.Apps++
		}
		accounts[acct] = c
	}
	day := usage.CensusDay{V: 1, Date: date, Accounts: accounts}
	_, err = usage.CreateDayObject(ctx, s.cfg.Releases, key, day)
	return err
}

// storagePass sizes every app's deployment-bucket prefix, plus its tenant
// object store when one is provisioned, create-only per day. Requires the
// bucket to support sized listings (release.SizeLister); a store that
// cannot answer marks the day's sweep absent rather than lying with zeros.
func (s *Server) storagePass(ctx context.Context, date string) error {
	key := usage.StorageDayKey(date)
	if _, _, err := s.cfg.Releases.Get(ctx, key); err == nil {
		return nil // today already written (by us or a sibling console)
	}
	sizer, ok := s.cfg.Releases.(release.SizeLister)
	if !ok {
		log.Printf("console: storage pass: bucket store does not support sized listings; skipping")
		return nil
	}
	// ListDirs (both DirStore and S3Store) returns each child as a FULL,
	// slash-terminated prefix — "apps/bab/", not "bab" — so the next level's
	// call takes that string straight back as its own prefix, and the bare
	// name for map keys/AppPrefix is recovered by trimming both ends.
	acctPrefixes, err := s.cfg.Releases.ListDirs(ctx, "apps/")
	if err != nil {
		return err
	}
	day := usage.StorageDay{V: 1, Date: date, Apps: map[string]usage.AppStorage{}}
	for _, acctPrefix := range acctPrefixes {
		acct := strings.TrimSuffix(strings.TrimPrefix(acctPrefix, "apps/"), "/")
		appPrefixes, err := s.cfg.Releases.ListDirs(ctx, acctPrefix)
		if err != nil {
			return err
		}
		for _, appPrefix := range appPrefixes {
			app := strings.TrimSuffix(strings.TrimPrefix(appPrefix, acctPrefix), "/")
			sizes, err := sizer.ListSizes(ctx, release.AppPrefix(acct, app))
			if err != nil {
				return err
			}
			var st usage.AppStorage
			for _, ks := range sizes {
				st.BucketBytes += ks.Size
			}
			rec, _, gerr := objstore.Get(ctx, s.cfg.Releases, acct, app)
			if gerr != nil {
				// Absent is (nil, "", nil) — objstore.Get's own idiom — so a
				// non-nil error here is a REAL failure (transient bucket
				// read, malformed store.json), not "no store". Treating it
				// as "no store" would write StoreBytes:0/StoreUnswept:false
				// into a create-only object, indistinguishable from an app
				// that never had a store and never correctable afterward.
				log.Printf("console: storage pass: store record %s/%s: %v", acct, app, gerr)
				st.StoreUnswept = true
			} else if rec != nil && rec.Provisioned != nil {
				n, serr := s.sizeStore(ctx, rec.Provisioned)
				if serr != nil {
					log.Printf("console: storage pass: store %s/%s: %v", acct, app, serr)
					st.StoreUnswept = true
				} else {
					st.StoreBytes = n
				}
			}
			day.Apps[acct+"/"+app] = st
		}
	}
	_, err = usage.CreateDayObject(ctx, s.cfg.Releases, key, day)
	return err
}

// sizeStore routes through the test seam or the real S3 sizer.
func (s *Server) sizeStore(ctx context.Context, p *objstore.Provisioned) (int64, error) {
	if s.storeSizer != nil {
		return s.storeSizer(ctx, p)
	}
	return sizeProvisionedStore(ctx, p)
}

// sizeProvisionedStore sums a tenant object store's live bytes with a
// paginated ListObjectsV2, using an S3 client built exactly the way
// objstore.NewAWSProvisioner builds its own (objstore.S3ClientFor: region +
// optional endpoint override for S3-compatible backends).
func sizeProvisionedStore(ctx context.Context, p *objstore.Provisioned) (int64, error) {
	client, err := objstore.S3ClientFor(ctx, p.Region, p.Endpoint)
	if err != nil {
		return 0, err
	}
	var total int64
	var token *string
	for {
		out, err := client.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{
			Bucket:            aws.String(p.Bucket),
			ContinuationToken: token,
		})
		if err != nil {
			return 0, err
		}
		for _, obj := range out.Contents {
			total += aws.ToInt64(obj.Size)
		}
		if !aws.ToBool(out.IsTruncated) {
			break
		}
		if out.NextContinuationToken == nil {
			// A misbehaving S3-compatible endpoint that claims IsTruncated
			// but omits the continuation token would otherwise refetch page
			// one forever: this pass runs synchronously inside
			// StartEconomicsPass, so that hang takes census/statements/
			// bill-pull down with it, permanently.
			break
		}
		token = out.NextContinuationToken
	}
	return total, nil
}
