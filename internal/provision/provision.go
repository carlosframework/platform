// Package provision owns instance provisioning as a control-plane data
// write: the bucket record and app manifest shapes, their validation, the
// store operations the console's instance verbs use, and the route
// conventions shared with `carlos add`. The reconcile pass that turns
// records into routes lives in reconcile.go (Task 3). Spec:
// docs/superpowers/specs/2026-08-04-instance-provisioning-design.md.
package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// Record is the wire shape at apps/<sqid>/<app>/instances/<host>.json — one
// per provisioned instance, create-only so a lost race is a 409 and never a
// silent overwrite. The body must agree with its own key path (Host/App/
// Account vs the key's segments); GetRecord and ListRecords enforce that, a
// record that lies about identity is never guessed at (design §3.2).
type Record struct {
	Schema    int       `json:"schema"` // 1
	Host      string    `json:"host"`
	Slug      string    `json:"slug"`
	App       string    `json:"app"`
	Account   string    `json:"account"`
	Pool      string    `json:"pool,omitempty"`
	Region    string    `json:"region,omitempty"`
	Channel   string    `json:"channel"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by,omitempty"`
}

// Manifest is the wire shape at apps/<sqid>/<app>/instances.json — the app's
// opt-in to instance provisioning and the policy every record is checked
// against (host suffix, region allow-list, seed argv). Absence means the
// feature does not exist for that app, the same convention litestream's own
// manifest uses (design §3.1).
type Manifest struct {
	Schema  int      `json:"schema"` // 1
	App     string   `json:"app"`
	Domain  string   `json:"domain"`
	Pool    string   `json:"pool,omitempty"`
	Channel string   `json:"channel,omitempty"`
	Regions []string `json:"regions,omitempty"`
	Seed    []string `json:"seed,omitempty"`
}

// ManifestKey, RecordsPrefix and RecordKey are the bucket key conventions
// for a provisioned app — beside release.AppPrefix's channels/ and
// releases/, matching the ledgers.json precedent of a per-app manifest
// sitting beside the collection it governs.
func ManifestKey(acct, app string) string   { return release.AppPrefix(acct, app) + "instances.json" }
func RecordsPrefix(acct, app string) string { return release.AppPrefix(acct, app) + "instances/" }
func RecordKey(acct, app, host string) string {
	return RecordsPrefix(acct, app) + host + ".json"
}

// ParseRecordKey reports whether key is an account-qualified instance
// record (apps/<sqid>/<app>/instances/<host>.json) known to belong to a
// materialized account, and if so its account, app and host. Mirrors
// domains.appKeyOwner in miniature: known guards against a key whose
// account has not materialized yet, and app is refused when it collides
// with the release plane's own words ("channels", "releases") — the same
// two-namespace collision appKeyOwner documents. A key with anything but
// exactly one non-empty segment after "instances/" is not a record: the
// manifest (instances.json, no trailing segment) and any nested path both
// refuse.
func ParseRecordKey(key string, known map[string]bool) (acct, app, host string, ok bool) {
	rest, ok := strings.CutPrefix(key, "apps/")
	if !ok {
		return "", "", "", false
	}
	acct, rest, ok = strings.Cut(rest, "/")
	if !ok || !known[acct] {
		return "", "", "", false
	}
	app, rest, ok = strings.Cut(rest, "/")
	if !ok || app == "" || app == "channels" || app == "releases" {
		return "", "", "", false
	}
	seg, rest, ok := strings.Cut(rest, "/")
	if !ok || seg != "instances" {
		return "", "", "", false
	}
	if rest == "" || strings.Contains(rest, "/") {
		return "", "", "", false
	}
	host, ok = strings.CutSuffix(rest, ".json")
	if !ok || host == "" {
		return "", "", "", false
	}
	return acct, app, host, true
}

// labelRe pins one DNS label the same way domains.accountNameRe pins an
// account name: lowercase a-z, 0-9, hyphen, no leading or trailing hyphen,
// 1-63 characters (the DNS label ceiling).
var labelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ValidHost reports whether host is exactly one label followed by
// "."+domain. This is path-traversal defense stated as such: the host
// becomes a bucket key segment (RecordKey) and, on the box, the
// <host>.sock / <host>.db filesystem path segments — the label regex is
// what keeps a hostile host from ever reaching either as anything but an
// opaque, safe path component.
func ValidHost(host, domain string) bool {
	if domain == "" || len(host) > 253 {
		return false
	}
	label, ok := strings.CutSuffix(host, "."+domain)
	if !ok || label == "" {
		return false
	}
	return labelRe.MatchString(label)
}

// ValidHostShape checks host's shape alone, with no domain to validate a
// suffix against — for doors that must still refuse a hostile host after
// its app's manifest (and so its domain) is gone: a delete, for instance,
// which must work even if the app disabled instances since the record was
// created.
func ValidHostShape(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !labelRe.MatchString(label) {
			return false
		}
	}
	return true
}

// regionPoolRe is the shared charset for a region or pool code: lowercase
// a-z, 0-9, hyphen, up to 16 characters. Empty is deliberately valid — the
// unconstrained region and the shared (default) pool are both "".
var regionPoolRe = regexp.MustCompile(`^[a-z0-9-]{0,16}$`)

func ValidRegion(region string) bool { return regionPoolRe.MatchString(region) }
func ValidPool(pool string) bool     { return regionPoolRe.MatchString(pool) }

// GetManifest reads app's instances manifest. Not-found stays
// os.ErrNotExist-wrapped (absence IS the "instances disabled" answer, not
// an error condition the caller must special-case beyond errors.Is). A
// schema this binary doesn't understand is refused rather than silently
// truncated by json.Unmarshal (appconfig/store.go's precedent) — acting on
// a newer manifest would silently discard whatever the unknown fields meant.
func GetManifest(ctx context.Context, s release.Store, acct, app string) (*Manifest, error) {
	m, _, err := GetManifestETag(ctx, s, acct, app)
	return m, err
}

// GetManifestETag is GetManifest carrying the etag its bytes were read
// under — for a caller that must write back GUARDED against what it read
// (PutManifestIfMatch), not against whatever is there at write time.
func GetManifestETag(ctx context.Context, s release.Store, acct, app string) (*Manifest, string, error) {
	raw, etag, err := s.Get(ctx, ManifestKey(acct, app))
	if err != nil {
		return nil, "", err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, "", fmt.Errorf("provision: manifest %s/%s: %w", acct, app, err)
	}
	if m.Schema > 1 {
		return nil, "", fmt.Errorf("provision: manifest %s/%s: schema %d is newer than this binary understands — upgrade carlos", acct, app, m.Schema)
	}
	return &m, etag, nil
}

// PutManifest publishes app's instances manifest — a CAS upsert (read
// etag, put, one retry on a lost race), the WriteAccountManifest shape,
// because unlike a record this object is meant to be overwritten as an
// operator adjusts policy, not created once.
func PutManifest(ctx context.Context, s release.Store, acct, app string, m Manifest) error {
	key := ManifestKey(acct, app)
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	put := func() error {
		etag := ""
		if _, cur, err := s.Get(ctx, key); err == nil {
			etag = cur
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		_, err := s.Put(ctx, key, body, etag)
		return err
	}
	if err := put(); errors.Is(err, release.ErrCASConflict) {
		return put() // one retry on a lost race; a second loss surfaces
	} else if err != nil {
		return err
	}
	return nil
}

// PutManifestIfMatch writes app's instances manifest guarded by the etag
// the caller READ it under — "" meaning it read nothing, which makes the
// write create-only. Unlike PutManifest's upsert (which re-reads inside and
// retries, so the last writer always wins) a lost race here surfaces as
// release.ErrCASConflict for the caller to answer: the console's
// member-facing enable door uses this because its domain-conflict check is
// only honest if nothing can slip in between the check and the write
// (review 2026-08-06 — an operator's store-mode manifest landing in that
// window must never be silently re-homed).
func PutManifestIfMatch(ctx context.Context, s release.Store, acct, app string, m Manifest, etag string) error {
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = s.Put(ctx, ManifestKey(acct, app), body, etag)
	return err
}

// CreateRecord writes a new instance record, create-only: a lost race
// against a second signup for the same host comes back wrapping
// release.ErrCASConflict, never a silent overwrite of the winner's record.
func CreateRecord(ctx context.Context, s release.Store, rec Record) error {
	body, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = s.Put(ctx, RecordKey(rec.Account, rec.App, rec.Host), body, "")
	return err
}

// SetRecordRegion repoints an existing instance record's Region field — the
// one field a record is expected to change AFTER creation. Unlike
// CreateRecord (create-only: a lost race is a permanent 409) this is a
// narrow read-modify-write CAS — etag from Get, Put, one retry on a lost
// race — mirroring PutManifest's own retry shape, because unlike a record's
// identity (Host/App/Account, checked at CREATE and never touched again)
// Region is meant to be repointed in place.
//
// This is placement's (console/fleets.go, customer-fleets plan) write onto
// instances that already exist: "place" walks an app's already-provisioned
// records and calls this for each, so a fleet or platform placement change
// governs the NEXT reconcile pass for every resident instance, not only the
// next one created. Without it, `carlos apps place` would only ever change
// where FUTURE instances land — the app's existing, already-parked ones
// would keep the region they were created under forever, silently exempt
// from the placement a caller was just told had taken effect.
//
// Not-found is returned verbatim (os.ErrNotExist-wrapped): a caller walking
// a key list that has gone stale between listing and this call should see
// the record is gone, not a manufactured success for a write that touched
// nothing.
func SetRecordRegion(ctx context.Context, s release.Store, acct, app, host, region string) error {
	key := RecordKey(acct, app, host)
	update := func() error {
		raw, etag, err := s.Get(ctx, key)
		if err != nil {
			return err
		}
		var rec Record
		if err := json.Unmarshal(raw, &rec); err != nil {
			return fmt.Errorf("provision: record %s/%s/%s: %w", acct, app, host, err)
		}
		rec.Region = region
		body, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		_, err = s.Put(ctx, key, body, etag)
		return err
	}
	if err := update(); errors.Is(err, release.ErrCASConflict) {
		return update() // one retry on a lost race; a second loss surfaces
	} else if err != nil {
		return err
	}
	return nil
}

// DeleteRecord retires an instance's route authorization. Object deletion
// only — the parked database and blobs under the regional bucket's prefix
// are deliberately untouched (design §3.2); Store's Delete is idempotent,
// so retiring an already-gone record is not an error.
func DeleteRecord(ctx context.Context, s release.Store, acct, app, host string) error {
	return s.Delete(ctx, RecordKey(acct, app, host))
}

// GetRecord reads and validates one instance record. A body whose own
// Host/App/Account disagree with the key path it was read from is refused
// rather than trusted — the same "never guessed at" discipline
// AccountManifest's sqid-in-path-and-body carries.
func GetRecord(ctx context.Context, s release.Store, acct, app, host string) (*Record, error) {
	raw, _, err := s.Get(ctx, RecordKey(acct, app, host))
	if err != nil {
		return nil, err
	}
	var rec Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("provision: record %s/%s/%s: %w", acct, app, host, err)
	}
	if rec.Account != acct || rec.App != app || rec.Host != host {
		return nil, fmt.Errorf("provision: record %s/%s/%s: record disagrees with its own path", acct, app, host)
	}
	return &rec, nil
}

// ListRecords lists an app's instance records, sorted by host, capped at
// max with truncated reporting whether more existed. The cap is decided on
// the KEY count — how many instances/<host>.json objects exist under the
// prefix — not on how many bodies successfully parse: a handful of
// malformed bodies among the first max keys must not silently pull in
// extra keys past the cap to compensate, and truncated must not depend on
// which records happen to be malformed today. A malformed or
// path-disagreeing body (GetRecord's own checks) is skipped, not fatal.
//
// A negative max is clamped to 0 rather than treated as "no cap" (a caller
// passing an unvalidated int — a console handler's query param, most
// likely — must degrade safely, not panic on the slice below or list
// everything by accident). max=0 lists nothing but still reports
// truncated when any keys exist, the same "cap decided on key count" rule
// applied at its floor.
func ListRecords(ctx context.Context, s release.Store, acct, app string, max int) (recs []Record, truncated bool, err error) {
	if max < 0 {
		max = 0
	}
	prefix := RecordsPrefix(acct, app)
	keys, err := s.List(ctx, prefix)
	if err != nil {
		return nil, false, err
	}
	var hosts []string
	for _, key := range keys {
		rest, ok := strings.CutPrefix(key, prefix)
		if !ok || rest == "" || strings.Contains(rest, "/") {
			continue // not a record at this level (e.g. a nested key never written here)
		}
		host, ok := strings.CutSuffix(rest, ".json")
		if !ok || host == "" {
			continue
		}
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	if len(hosts) > max {
		truncated = true
		hosts = hosts[:max]
	}
	for _, host := range hosts {
		rec, err := GetRecord(ctx, s, acct, app, host)
		if err != nil {
			continue
		}
		recs = append(recs, *rec)
	}
	return recs, truncated, nil
}

// SocketDir is where a hibernating instance's control socket lives — the
// same tmpfs every other exec-managed route already uses
// (host/bootstrap.go's tmpfiles.d entry).
const SocketDir = "/run/carlos"

// DefaultSocket and DefaultDBPath are the route conventions `carlos add`
// and the reconciler's mint (Task 3) both build on — the "honest shared
// core" design §9 names, so a hand-added route and a provisioned one land
// on identical path shapes.
//
// filepath.Join, not concatenation: dataDir is CARLOS_DATA_DIR, an operator-
// typed env var, and "/data/" is an ordinary way to write a directory.
// Concatenating gave "/data//h.db" — the same file under a second name, and
// two names for one database is how a route and litestream's box-wide config
// come to disagree about what they are replicating. (The literals runAdd
// used before this helper existed were Join'd; this keeps that.)
func DefaultSocket(host string) string          { return filepath.Join(SocketDir, host+".sock") }
func DefaultDBPath(dataDir, host string) string { return filepath.Join(dataDir, host+".db") }
