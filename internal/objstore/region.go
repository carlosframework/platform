package objstore

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
)

// Regional stores (one platform plan, U5): a store's bucket may live in a
// region other than the deployment's own. The deployment's region
// (Deployment.Region, CARLOS_STORE_REGION) stays the default, and every
// store granted before regions existed is in it. A deployment names the other
// regions it may make buckets in (CARLOS_STORE_REGIONS), and a region it does
// not name is refused before anything is claimed, created or recorded.
//
// The invariant, enforced in one place (storeProvisioner): every backend call
// a walk makes for a store goes through the provisioner for the region that
// store's bucket is in. IAM is global, so for most calls this changes
// nothing; for every bucket call it is the difference between acting on the
// bucket and an S3 redirect error.

// ErrRegionNotConfigured is a store asked for, or recorded, in a region this
// deployment does not make buckets in. Refused before any claim, block or
// backend call.
var ErrRegionNotConfigured = errors.New("objstore: this deployment does not make stores in that region")

// ErrRegionUnlistedBucket is a grant whose repair would have to create a
// bucket (the walk's bucket step, a CreateBucket) in a region this
// deployment no longer lists: finishing an interrupted grant, or delivering
// a store's credentials again. The bucket may well exist and hold the
// store's data; the walk cannot tell without a bucket call, and makes none.
// Only placement creates buckets. Refused at the bucket step, before any
// bucket call.
var ErrRegionUnlistedBucket = errors.New("objstore: this repair would have to create a bucket in a region this deployment no longer makes stores in")

// ErrStoreRegionFixed is a grant naming a region other than the one the
// store was already granted in. The bucket an app's data is in is whatever
// the first grant chose, as for the bucket name itself.
var ErrStoreRegionFixed = errors.New("objstore: store already granted; its region is fixed")

// ErrStoreRegionConflict is a grant naming a region other than the one the
// member declared. The member's declared region is a residency choice; an
// operator's grant may not quietly overrule it.
var ErrStoreRegionConflict = errors.New("objstore: the grant's region is not the region the store was declared in")

// RegionalProvisioner is a Provisioner that can act on buckets in more than
// one region. The console's AWS provisioner is one; a provisioner that is
// not (a test fake, the host-claim console's guarded wrapper) acts in its
// deployment's region only, and a grant in any other region is refused.
type RegionalProvisioner interface {
	Provisioner
	// In answers the provisioner for placing a new store's bucket in
	// region: itself for its own region, ErrRegionNotConfigured for a
	// region that is not listed (CARLOS_STORE_REGIONS).
	In(region string) (Provisioner, error)
	// Regions lists every region In answers, its own first.
	Regions() []string
	// Serving answers the provisioner for an existing store whose bucket
	// is in region, whether or not region is still listed: the list
	// governs only where new stores are placed, and an existing store is
	// always served where it was recorded (storeProvisioner). Clients are
	// per region and shared; IAM is global.
	Serving(region string) (Provisioner, error)
}

// ErrStoreRegionUnnamed is a door's grant that names no region for a store
// whose region is not the deployment's own. A region is chosen once, at
// create, and every later call names it again: none is ever inherited.
var ErrStoreRegionUnnamed = errors.New("objstore: the store is in another region, and the grant did not name it")

// ErrRegionalAdoption is a grant adopting a bucket for a store in another
// region. A regional store's bucket is always minted, under the
// deployment's bucket prefix; adoption is for the deployment's own region.
var ErrRegionalAdoption = errors.New("objstore: a store in another region cannot adopt a bucket")

// ErrStoreBucketFixed is a grant naming a bucket to adopt for a store
// already granted another one. The bucket is whatever the first grant
// chose; an operator who named another must be told, not ignored.
var ErrStoreBucketFixed = errors.New("objstore: store already granted another bucket; its bucket is fixed")

// ErrRegionScanRequired, ErrRegionScanning and ErrRegionUnscanned are a
// grant refused because its store would be outside the scanner's region
// (scanning runs in the deployment's own region only): the account's plan
// requires its stores scanned, the record asks for scanning, or the caller
// did not acknowledge that the store's uploads go unscanned.
var (
	ErrRegionScanRequired = errors.New("objstore: the account's plan requires scanning, and a store in another region cannot be scanned")
	ErrRegionScanning     = errors.New("objstore: the store asks for scanning, and a store in another region cannot be scanned")
	ErrRegionUnscanned    = errors.New("objstore: a store in another region is not scanned, and the grant did not acknowledge it")
)

// GrantPlace is what a grant's caller says about where the store goes and
// what it has established about scanning there. The zero value is every
// grant before regions: no region asked for, nothing acknowledged.
type GrantPlace struct {
	// Region is the region the grant asks for, "" for none: the declared
	// one, else the deployment's own.
	Region string
	// Unscanned is the caller's acknowledgement that a store outside the
	// deployment's region is not virus scanned. A first grant there needs it.
	Unscanned bool
	// ScanRequired is the account's plan requiring its stores scanned. A
	// store outside the deployment's region is then refused outright.
	ScanRequired bool
	// Named marks a grant from a door, whose caller must name the store's
	// region exactly (checkRegionNamed). The zero value is a grant the
	// console makes itself, which follows the record.
	Named bool
}

// checkRegionNamed is the one place a door's grant is held to the
// invariant that a store's region is chosen once, at create, and every
// later call repeats it exactly: Region must be the region the record
// names (its grant's, else its declaration's), "" or the deployment's own
// only for a store in the deployment's own region. Checked against the
// record the walk read, before anything is claimed or written.
func checkRegionNamed(rec *Record, d Deployment, place GrantPlace) error {
	if !place.Named {
		return nil
	}
	want := place.Region
	if want == d.Region {
		want = ""
	}
	have, _ := ForeignRegion(rec, d)
	if have == d.Region {
		have = ""
	}
	switch {
	case want == have:
		return nil
	case place.Region == "":
		return &RegionRefusal{Err: ErrStoreRegionUnnamed, Region: StoreRegion(rec, d)}
	case rec.Grant != nil:
		return &RegionRefusal{Err: ErrStoreRegionFixed, Region: StoreRegion(rec, d)}
	default:
		return &RegionRefusal{Err: ErrStoreRegionConflict, Region: StoreRegion(rec, d)}
	}
}

// RegionRefusal is a walk's region refusal (checkRegionNamed's, and the
// bucket step's ErrRegionUnlistedBucket), carrying the region the record
// names so a door can say which region it means.
type RegionRefusal struct {
	Err    error
	Region string
}

func (e *RegionRefusal) Error() string { return e.Err.Error() + ": it is in " + e.Region }
func (e *RegionRefusal) Unwrap() error { return e.Err }

// checkRegionScanning is the walk's guard for one invariant: a store that
// must be, or asked to be, scanned never becomes an unscanned store in
// another region. region is grantRegion's answer, "" for the deployment's
// own; it is checked against the record the walk itself read, before any
// claim or backend call, so no preflight a door made from an earlier read
// can be raced past.
func checkRegionScanning(rec *Record, region string, place GrantPlace) error {
	if region == "" {
		return nil
	}
	switch {
	case place.ScanRequired:
		return fmt.Errorf("%w (%s)", ErrRegionScanRequired, region)
	case rec.Scanning != nil:
		return fmt.Errorf("%w (%s)", ErrRegionScanning, region)
	case rec.Grant == nil && !place.Unscanned:
		return fmt.Errorf("%w (%s)", ErrRegionUnscanned, region)
	}
	return nil
}

// regionRe is the shape of a cloud region code (eu-west-2, us-east-1,
// ap-southeast-4, us-gov-west-1). Deliberately loose about the parts: the
// deployment's configured list is the real gate, and this only keeps a
// malformed word from reaching a log line, a config value or an SDK.
var regionRe = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]{1,2}$`)

// ValidRegion reports whether r is shaped like a cloud region code.
func ValidRegion(r string) bool { return regionRe.MatchString(r) }

// StoreRegions lists the regions this deployment makes stores in, its own
// first, as p answers them. Empty when there is no backend at all.
func StoreRegions(p Provisioner, d Deployment) []string {
	if p == nil || d.Region == "" {
		return nil
	}
	if r, ok := p.(RegionalProvisioner); ok {
		out := []string{d.Region}
		for _, reg := range r.Regions() {
			if !slices.Contains(out, reg) {
				out = append(out, reg)
			}
		}
		return out
	}
	return []string{d.Region}
}

// RegionAllowed reports whether a store may be made in region on this
// deployment. "" is the deployment's own region and always allowed where
// there is a backend.
func RegionAllowed(p Provisioner, d Deployment, region string) bool {
	if region == "" {
		return p != nil
	}
	return slices.Contains(StoreRegions(p, d), region)
}

// RecordedRegion is the region a record says its bucket is in: the grant's
// choice, else (a store granted before regions existed) the region the walk
// provisioned it in, else "" — nothing recorded, which is the deployment's
// own region.
func RecordedRegion(rec *Record) string {
	if rec == nil {
		return ""
	}
	if rec.Grant != nil && rec.Grant.Region != "" {
		return rec.Grant.Region
	}
	if rec.Provisioned != nil {
		return rec.Provisioned.Region
	}
	return ""
}

// StoreRegion is the region rec's bucket is in or, for a store not yet
// granted, will be made in when granted with no region named: the recorded
// one, else the member's declared one, else the deployment's own.
func StoreRegion(rec *Record, d Deployment) string {
	if r := RecordedRegion(rec); r != "" {
		return r
	}
	if rec != nil && rec.Declared != nil && rec.Declared.Region != "" {
		return rec.Declared.Region
	}
	return d.Region
}

// recordedLabelRe is the shape a home store's recorded region may take: a
// DNS label. A store in the deployment's own region records the backend's
// answer, which on an S3-compatible endpoint is whatever region the
// deployment configured ("auto", "garage"), not necessarily a cloud region
// code; a label is what any of them is, and what no hand-edited path,
// host or space is.
var recordedLabelRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// CheckRecordedRegion is the one validator of where a record says its
// bucket is, and every reader that builds a client for a store or
// delivers its region goes through it first: storeProvisioner (grant
// re-runs, rotate, finish, policy and plan enforcement, versioning,
// restore, write credentials, teardown), the storage sweep's sizers and
// the scan lister. Both recorded fields are checked together:
//
//   - a grant region (a store in another region) must be a region code,
//     and a provisioned block beside it must name the same one;
//   - with no grant region (a store in the deployment's own region, every
//     store from before regions, and every S3-compatible endpoint), a
//     provisioned block's region is the backend's own answer and must be a
//     label.
//
// A provisioned block that is present must name its region: empty is
// refused in both shapes. Only a grant interrupted before its bucket was
// made has no provisioned block at all, and that is not refused.
//
// The answer is the region the bucket is in, "" when nothing is recorded.
// A record that fails is refused, naming the record to repair.
func CheckRecordedRegion(rec *Record, acct, app, env string) (string, error) {
	if rec == nil {
		return "", nil
	}
	granted, provisioned := "", ""
	if rec.Grant != nil {
		granted = rec.Grant.Region
	}
	if rec.Provisioned != nil {
		provisioned = rec.Provisioned.Region
	}
	switch {
	case granted != "" && !ValidRegion(granted):
		return "", fmt.Errorf("objstore: store record %s names region %q, which is not a region code; repair the record",
			KeyIn(acct, app, env), granted)
	case granted != "" && rec.Provisioned != nil && provisioned != granted:
		return "", fmt.Errorf("objstore: store record %s: its grant says region %s and its provisioned block %q; repair the record",
			KeyIn(acct, app, env), granted, provisioned)
	case granted != "":
		return granted, nil
	case rec.Provisioned != nil && !recordedLabelRe.MatchString(provisioned):
		return "", fmt.Errorf("objstore: store record %s names region %q, which is not a region code; repair the record",
			KeyIn(acct, app, env), provisioned)
	}
	return provisioned, nil
}

// StoreProvisioner is the provisioner a console door that calls the
// backend outside a walk (the versioning, versions and restore doors) acts
// on rec's bucket through: storeProvisioner's, for the same reason.
func StoreProvisioner(p Provisioner, rec *Record, acct, app, env string) (Provisioner, error) {
	return storeProvisioner(p, rec, acct, app, env)
}

// placedProvisioner is the provisioner for placing a new store's bucket in
// region, a region this deployment lists. A provisioner that is not
// regional, or one that does not list region, is a refusal made before any
// backend call.
func placedProvisioner(p Provisioner, region string) (Provisioner, error) {
	r, ok := p.(RegionalProvisioner)
	if !ok {
		return nil, fmt.Errorf("objstore: store's bucket is in %s: %w", region, ErrRegionNotConfigured)
	}
	rp, err := r.In(region)
	if err != nil {
		return nil, fmt.Errorf("objstore: store's bucket is in %s: %w", region, err)
	}
	return rp, nil
}

// storeProvisioner is the one place a walk over an existing store (a grant
// re-run, rotate, finish, policy and plan enforcement, versioning, write
// credentials, teardown) picks the provisioner it acts through: the one for
// the region rec's grant recorded, listed or not. CARLOS_STORE_REGIONS
// governs only where new stores are placed; there is no withdrawn state.
//
// Only a store granted outside the deployment's own region records one
// (GrantBlock.Region), and only such a store is routed, through p.Serving.
// Every other store, which is every store granted before regions existed,
// is reached through p exactly as before. A recorded region that is not a
// region code is refused, naming the record to repair, before any client
// is built; so is any region through a provisioner that is not regional.
func storeProvisioner(p Provisioner, rec *Record, acct, app, env string) (Provisioner, error) {
	if _, err := CheckRecordedRegion(rec, acct, app, env); err != nil {
		return nil, err
	}
	if rec == nil || rec.Grant == nil || rec.Grant.Region == "" {
		return p, nil
	}
	region := rec.Grant.Region
	r, ok := p.(RegionalProvisioner)
	if !ok {
		return nil, fmt.Errorf("objstore: store's bucket is in %s: %w", region, ErrRegionNotConfigured)
	}
	rp, err := r.Serving(region)
	if err != nil {
		return nil, fmt.Errorf("objstore: store's bucket is in %s: %w", region, err)
	}
	return rp, nil
}

// grantRegion resolves the region a grant of rec acts in, and the
// provisioner for it, refusing before anything is claimed or written. The
// region is the record's own: its grant's, else its declaration's (a door
// has already been held to naming it, checkRegionNamed). The answer is ""
// for the deployment's own region: a store there is recorded exactly as
// before regions existed, and the backend's own answer (Provisioned.Region)
// is what says where its bucket is.
func grantRegion(p Provisioner, d Deployment, rec *Record, acct, app, env string) (string, Provisioner, error) {
	if rec.Grant != nil {
		// A re-run of a granted store's walk serves it where it is, listed
		// or not; only a first grant places. storeProvisioner checks the
		// recorded pair first (CheckRecordedRegion): a hand-edited record
		// naming two places for one bucket is refused, neither guessed at.
		// A grant with no region is the deployment's own, or one granted
		// before regions, and is answered "" with p.
		rp, err := storeProvisioner(p, rec, acct, app, env)
		if err != nil {
			return "", nil, err
		}
		return rec.Grant.Region, rp, nil
	}
	region := ""
	if rec.Declared != nil {
		region = rec.Declared.Region
	}
	if region == "" || region == d.Region {
		return "", p, nil
	}
	if !ValidRegion(region) || !RegionAllowed(p, d, region) {
		return "", nil, fmt.Errorf("%w: %s", ErrRegionNotConfigured, region)
	}
	rp, err := p.(RegionalProvisioner).In(region)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %s", ErrRegionNotConfigured, region)
	}
	return region, rp, nil
}

// ForeignRegion reports the region rec's store is in, or was declared for,
// when that is not the deployment's own, and false for a store in the
// deployment's own region. Only the region a grant or a declaration names
// counts (GrantBlock.Region, Declared.Region): a store granted in the
// deployment's own region records none.
//
// It is what keeps a regional store from being wired to anything this
// deployment runs in its own region only, the virus scanner first among
// them: that engine reads objects through a client in the deployment's
// region, and a bucket elsewhere would fail or, worse, look scanned.
func ForeignRegion(rec *Record, d Deployment) (string, bool) {
	if rec == nil {
		return "", false
	}
	r := ""
	switch {
	case rec.Grant != nil:
		r = rec.Grant.Region
	case rec.Declared != nil:
		r = rec.Declared.Region
	}
	return r, r != "" && r != d.Region
}
