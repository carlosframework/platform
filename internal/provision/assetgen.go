package provision

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/release"
)

// ValidAssetGen reports whether gen has the asset generation's shape: 16
// lowercase hex, what NewAssetGen draws.
func ValidAssetGen(gen string) bool {
	if len(gen) != 16 {
		return false
	}
	for i := 0; i < len(gen); i++ {
		c := gen[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// EnsureAssetGen draws an asset generation for a record about to be created
// that carries none (edge asset cache design §6: a new instance record draws
// its own token at create). A record that already carries one keeps it, so a
// creator that minted earlier on its own path is not overruled.
func EnsureAssetGen(rec *Record) error {
	if rec.AssetGen != "" {
		return nil
	}
	gen, err := NewAssetGen()
	if err != nil {
		return err
	}
	rec.AssetGen = gen
	return nil
}

// MintRecordAssetGen gives an existing instance record an asset generation
// only if it has none (the ship door's backfill for records created before
// the field existed). The emptiness check is inside updateRecord's mutation,
// so a lost CAS race re-reads and re-checks: a generation another writer (a
// purge, a second ship) landed between the read and this write is kept, never
// replaced. gen is the record's generation afterwards, whoever drew it;
// minted reports whether this call wrote it. Not-found is returned verbatim
// (os.ErrNotExist-wrapped), as SetRecordAssetGen does; a record that does not
// decode is an error.
func MintRecordAssetGen(ctx context.Context, s release.Store, acct, app, host string) (gen string, minted bool, err error) {
	fresh, err := NewAssetGen()
	if err != nil {
		return "", false, err
	}
	rec, err := updateRecord(ctx, s, acct, app, host, func(rec *Record) error {
		minted = false
		if rec.AssetGen != "" {
			return errRecordUnchanged
		}
		rec.AssetGen = fresh
		minted = true
		return nil
	})
	if err != nil {
		return "", false, err
	}
	return rec.AssetGen, minted, nil
}

// SetRecordAssetGen replaces an existing instance record's asset generation
// (the purge, and the ship door's backfill for records created before the
// field existed). The narrow read-CAS-put-one-retry of SetRecordRegion,
// through updateRecord: every other field, the seed and the maintenance
// projection included, is carried as read. The same generation again writes
// nothing (errRecordUnchanged). Not-found is returned verbatim
// (os.ErrNotExist-wrapped) so a walk over a stale listing can tell a retired
// record from a failed write.
func SetRecordAssetGen(ctx context.Context, s release.Store, acct, app, host, gen string) error {
	if !ValidAssetGen(gen) {
		return fmt.Errorf("provision: asset generation %q is not 16 lowercase hex", gen)
	}
	_, err := updateRecord(ctx, s, acct, app, host, func(rec *Record) error {
		if rec.AssetGen == gen {
			return errRecordUnchanged
		}
		rec.AssetGen = gen
		return nil
	})
	return err
}

// RecordHosts lists the hosts of an app's instance records, sorted: the
// record keys under RecordsPrefix, picked out by recordHosts, the same rule
// ListRecords and ListRecordsStrict read through. It lists keys only and
// reads no record.
func RecordHosts(ctx context.Context, s release.Store, acct, app string) ([]string, error) {
	prefix := RecordsPrefix(acct, app)
	keys, err := s.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	hosts := recordHosts(keys, prefix)
	sort.Strings(hosts)
	return hosts, nil
}

// AssetGensNotMinted is MintMissingAssetGens' error when some records could
// not be given a generation: the hosts, sorted.
type AssetGensNotMinted struct{ Hosts []string }

func (e *AssetGensNotMinted) Error() string {
	return "could not draw asset generations for " + strings.Join(e.Hosts, ", ")
}

// MintMissingAssetGens gives every instance record of the app that has no
// asset generation one of its own (edge asset cache design §6: a token is
// drawn at create; this covers records created before the field existed,
// which publish nothing until they have one). It is the backfill both ship
// doors run once a release declaring asset folders is stored: the console's
// (mintShippedAssets) and direct-mode `carlos ship --assets`. It walks
// RecordHosts and continues past a record it could not mint; the error names
// every record left without a generation (*AssetGensNotMinted), a record that
// does not decode included, or is the listing's failure. minted counts the
// writes that landed.
//
// MintRecordAssetGen checks for an empty generation inside the record's CAS
// write, so a generation a purge or another ship landed meanwhile is kept,
// never replaced. A record retired mid-walk is skipped.
func MintMissingAssetGens(ctx context.Context, s release.Store, acct, app string) (minted int, err error) {
	hosts, err := RecordHosts(ctx, s, acct, app)
	if err != nil {
		return 0, fmt.Errorf("list the instances of %s/%s: %w", acct, app, err)
	}
	var failed []string
	for _, host := range hosts {
		_, wrote, err := MintRecordAssetGen(ctx, s, acct, app, host)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			log.Printf("provision: asset generations %s/%s: instance %s: %v", acct, app, host, err)
			failed = append(failed, host)
			continue
		}
		if wrote {
			minted++
		}
	}
	if len(failed) > 0 {
		return minted, &AssetGensNotMinted{Hosts: failed}
	}
	return minted, nil
}
