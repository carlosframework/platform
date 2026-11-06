package console

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/status"
)

const (
	haCapacityInterval       = 60 * time.Second
	haCapacityDeadline       = 45 * time.Second
	haCapacityLifetime       = 120 * time.Second
	haCapacityBodyLimit      = 1 << 20
	haCapacityJSONDepthLimit = 10000
	haCapacityIdentityLimit  = 64 << 10
	haCapacityKeyLimit       = 200
	haCapacityRawStatusLimit = 1000
)

var (
	haAWSRegion   = regexp.MustCompile(`^[a-z]{2}(?:-[a-z]+)+-[0-9]+$`)
	haInstanceID  = regexp.MustCompile(`^i-(?:[0-9a-f]{8}|[0-9a-f]{17})$`)
	haFingerprint = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	errHACapacity = errors.New("ha_capacity_invalid_evidence")
)

type haCoordinates struct {
	HAPools          []string `json:"ha_pools,omitempty"`
	AWSRegion        string   `json:"aws_region"`
	DataBucket       string   `json:"data_bucket"`
	DataBucketRegion string   `json:"data_bucket_region"`
}
type haFixedBox struct {
	RegionCode string `json:"region_code"`
	InstanceID string `json:"instance_id"`
}
type haCapacityConfig struct {
	V          int                      `json:"v"`
	Regions    map[string]haCoordinates `json:"regions"`
	FixedBoxes map[string]haFixedBox    `json:"fixed_boxes"`
	home       string
	universe   []string
}

// haJSON checks duplicate members before decoding; encoding/json otherwise keeps
// the last value. Configuration also refuses null at every depth.
func haJSON(raw []byte, noNull bool) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	var value func(int) error
	value = func(depth int) error {
		tok, err := d.Token()
		if err != nil {
			return err
		}
		if tok == nil && noNull {
			return errHACapacity
		}
		delim, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		if depth >= haCapacityJSONDepthLimit {
			return errHACapacity
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for d.More() {
				k, err := d.Token()
				if err != nil {
					return err
				}
				s, ok := k.(string)
				if !ok || seen[s] {
					return errHACapacity
				}
				seen[s] = true
				if err := value(depth + 1); err != nil {
					return err
				}
			}
		case '[':
			for d.More() {
				if err := value(depth + 1); err != nil {
					return err
				}
			}
		default:
			return errHACapacity
		}
		_, err = d.Token()
		return err
	}
	if err := value(0); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errHACapacity
	}
	return nil
}
func parseHACapacityConfig(raw string, regions []string, home string) (*haCapacityConfig, error) {
	if len(raw) > haCapacityIdentityLimit || home == "" || !provision.ValidRegion(home) || haJSON([]byte(raw), true) != nil {
		return nil, errHACapacity
	}
	// Struct decoding is case-insensitive, so check the exact schema keys first.
	var root haFields
	if json.Unmarshal([]byte(raw), &root) != nil || !haOnlyFields(root, "v", "regions", "fixed_boxes") {
		return nil, errHACapacity
	}
	regionFields, regionsOK := haField[map[string]haFields](root, "regions")
	fixedFields, fixedOK := haField[map[string]haFields](root, "fixed_boxes")
	if !regionsOK || !fixedOK {
		return nil, errHACapacity
	}
	for _, fields := range regionFields {
		if _, present := fields["ha_pools"]; present {
			pools, ok := haField[[]string](fields, "ha_pools")
			if !ok || len(pools) == 0 {
				return nil, errHACapacity
			}
			seen := map[string]bool{}
			for _, pool := range pools {
				if pool == "" || !provision.ValidPool(pool) || seen[pool] {
					return nil, errHACapacity
				}
				seen[pool] = true
			}
		}
		if !haOnlyFields(fields, "aws_region", "data_bucket", "data_bucket_region", "ha_pools") {
			return nil, errHACapacity
		}
	}
	for _, fields := range fixedFields {
		if !haOnlyFields(fields, "region_code", "instance_id") {
			return nil, errHACapacity
		}
	}
	var c haCapacityConfig
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&c) != nil || c.V != 1 || c.Regions == nil || c.FixedBoxes == nil || len(c.FixedBoxes) > haCapacityKeyLimit {
		return nil, errHACapacity
	}
	for code, coords := range c.Regions {
		if code == "" || !provision.ValidRegion(code) || !haAWSRegion.MatchString(coords.AWSRegion) || !objstore.ValidBucketName(coords.DataBucket) || !haAWSRegion.MatchString(coords.DataBucketRegion) {
			return nil, errHACapacity
		}
	}
	seen := map[string]bool{}
	for ref, pin := range c.FixedBoxes {
		if !boxid.ValidBox(ref) || !haInstanceID.MatchString(pin.InstanceID) || seen[pin.InstanceID] {
			return nil, errHACapacity
		}
		if _, ok := c.Regions[pin.RegionCode]; !ok {
			return nil, errHACapacity
		}
		seen[pin.InstanceID] = true
	}
	for _, r := range regions {
		if _, ok := c.Regions[r]; !ok {
			return nil, errHACapacity
		}
	}
	c.home = home
	c.universe = slices.Clone(regions)
	for region := range c.Regions {
		c.universe = append(c.universe, region)
	}
	slices.Sort(c.universe)
	c.universe = slices.Compact(c.universe)
	return &c, nil
}

// HADataStore is a scoped region's configured data bucket.
type HADataStore struct{ Bucket, Region string }

func HADataStoreRegions(cfg Config) (map[string]HADataStore, error) {
	c, err := parseHACapacityConfig(cfg.HACapacityConfig, cfg.HARegions, cfg.HomeRegion)
	if err != nil {
		return nil, err
	}
	regions := make(map[string]HADataStore)
	for region, coords := range c.Regions {
		if len(coords.HAPools) > 0 {
			regions[region] = HADataStore{Bucket: coords.DataBucket, Region: coords.DataBucketRegion}
		}
	}
	return regions, nil
}

// provenGroupMember reports whether this generation proved ref a box its
// region's group launched, in region (the record-vocabulary placement code,
// "" for the home): ref's edges file was read within region's scope, its
// signed identity verified, ref is haGroupReference of that identity's
// account and instance, and no other file conflicts with it. The hostname
// history's coverage check excuses only such a box's box: target (Paul's
// ruling on #421, 2026-11-06); the caller checks the observation is
// available.
func (o *HACapacityObservation) provenGroupMember(region, ref string) bool {
	if o == nil || o.config == nil {
		return false
	}
	if region == "" {
		region = o.config.home
	}
	if _, pinned := o.config.FixedBoxes[ref]; pinned {
		return false // the operator declared it fixed
	}
	for _, f := range o.files {
		if f.ref == ref {
			return f.group && f.region == region && !f.malformed && f.identityCode == "" && f.instance != ""
		}
	}
	return false
}

func haGroupReference(account, instance string) string {
	sum := sha256.Sum256([]byte("carlos-box-ref-v1|" + account + "|" + instance))
	return "g-" + hex.EncodeToString(sum[:])[:20]
}

type haFields map[string]json.RawMessage

func haOnlyFields(fields haFields, names ...string) bool {
	if fields == nil {
		return false
	}
	for key := range fields {
		if !slices.Contains(names, key) {
			return false
		}
	}
	return true
}

func haField[T any](f haFields, key string) (v T, ok bool) {
	raw, ok := f[key]
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return v, false
	}
	err := json.Unmarshal(raw, &v)
	return v, err == nil
}
func haTime(f haFields, key string) (time.Time, bool) {
	s, ok := haField[string](f, key)
	if !ok {
		return time.Time{}, false
	}
	t, e := time.Parse(time.RFC3339, s)
	return t, e == nil && !t.IsZero()
}

type haCapacityFile struct {
	key, ref     string
	fields       haFields
	malformed    bool
	identityCode string
	instance     string
	report       *status.Box
	statusCode   string
	// region is the configured region whose scope admitted the file, and
	// group that its signed identity derives its reference
	// (haGroupReference): set by observe, read by provenGroupMember.
	region string
	group  bool
}

// HACapacityObservation retains producer evidence. Its fields and collections
// are private: readers can share a generation without copying or changing it.
// All projections recheck producer ages and the 120-second pass lifetime.
type HACapacityObservation struct {
	id                 string
	started, completed time.Time
	config             *haCapacityConfig
	fingerprint        string
	unavailable        string
	files              []haCapacityFile
}

func (o *HACapacityObservation) ID() string {
	if o == nil {
		return ""
	}
	return o.id
}
func (o *HACapacityObservation) Times() (started, completed time.Time) {
	if o == nil {
		return
	}
	return o.started, o.completed
}
func (o *HACapacityObservation) available(now time.Time) bool {
	return o != nil && o.config != nil && o.unavailable == "" && !now.Before(o.started) && now.Sub(o.started) < haCapacityLifetime
}

// HACapacityRegional is suitable for a metric only when Complete is true.
type HACapacityRegional struct {
	Count    int
	Complete bool
}
type HACapacityDecisionKind string

const (
	HACapacityAllow        HACapacityDecisionKind = "allow"
	HACapacityCompleteZero HACapacityDecisionKind = "complete_zero"
	HACapacityUnknown      HACapacityDecisionKind = "unknown"
)

// MissingNamedPoolsOnly distinguishes missing publication from every other
// uncertainty. A malformed publication never receives this flag.
type HACapacityDecision struct {
	Kind                  HACapacityDecisionKind
	MissingNamedPoolsOnly bool
}

// HACapacityBlocker identifies a file and its current machine-readable reason.
// These storage keys belong only on operator diagnostics, never member pages.
type HACapacityBlocker struct{ Key, Code string }

func (o *HACapacityObservation) MixedStorage(region string) (box string, mixed bool) {
	if o == nil || o.config == nil {
		return "", false
	}
	coords, ok := o.config.Regions[region]
	if !ok {
		return "", false
	}
	wantPlacement := region
	if region == o.config.home {
		wantPlacement = ""
	}
	for _, f := range o.files {
		if f.malformed {
			continue
		}
		placement, valid := haField[string](f.fields, "placement")
		if _, present := f.fields["placement"]; !present {
			valid = true
		}
		if !valid || !provision.ValidRegion(placement) || placement != wantPlacement {
			// StorageUnproven refuses files whose placement cannot be read.
			continue
		}
		bucket, valid := haField[string](f.fields, "data_bucket")
		if valid && objstore.ValidBucketName(bucket) && bucket != coords.DataBucket {
			return f.ref, true
		}
		bucketRegion, valid := haField[string](f.fields, "data_bucket_region")
		if valid && haAWSRegion.MatchString(bucketRegion) && bucketRegion != coords.DataBucketRegion {
			return f.ref, true
		}
	}
	return "", false
}

// StorageUnproven names a box whose edges file could not be read or parsed,
// or whose placement is not a valid region: such a box could be placed in
// any region on any bucket, so I-B10 cannot be proven for a scoped create.
func (o *HACapacityObservation) StorageUnproven() (box string, unproven bool) {
	if o == nil {
		return "", false
	}
	for _, f := range o.files {
		if f.malformed {
			return f.ref, true
		}
		placement, valid := haField[string](f.fields, "placement")
		if _, present := f.fields["placement"]; !present {
			continue
		}
		if !valid || !provision.ValidRegion(placement) {
			return f.ref, true
		}
	}
	return "", false
}

func (o *HACapacityObservation) Regional(region string, now time.Time) HACapacityRegional {
	n, complete, _ := o.project(region, "", false, now)
	return HACapacityRegional{n, complete}
}

// Decide takes a normalized placement code (the named home, not wire "") and
// the pool ("" means shared). It performs no I/O and grants no box authority.
func (o *HACapacityObservation) Decide(region, pool string, now time.Time, sidecarPlacement ...string) HACapacityDecision {
	n, complete, onlyPools := o.project(region, pool, true, now, sidecarPlacement...)
	if n > 0 {
		return HACapacityDecision{Kind: HACapacityAllow}
	}
	if complete {
		return HACapacityDecision{Kind: HACapacityCompleteZero}
	}
	return HACapacityDecision{Kind: HACapacityUnknown, MissingNamedPoolsOnly: onlyPools}
}
func (o *HACapacityObservation) project(region, pool string, narrow bool, now time.Time, sidecarPlacement ...string) (count int, complete, onlyPools bool) {
	if !o.available(now) || !slices.Contains(o.config.universe, region) {
		return 0, false, false
	}
	complete = true
	onlyPools = true
	for _, f := range o.files {
		eligible, known, code := o.classify(f, region, now)
		if eligible && narrow {
			if len(sidecarPlacement) > 0 {
				eligible, known, code = haSidecarPool(f.fields, pool, sidecarPlacement[0])
			} else {
				eligible, known, code = haPool(f.fields, pool)
			}
		}
		if eligible {
			count++
		}
		if !known {
			complete = false
			if code != "named_pools_missing" {
				onlyPools = false
			}
		}
	}
	return count, complete, !complete && onlyPools
}
func (o *HACapacityObservation) Blockers(region string, now time.Time) []HACapacityBlocker {
	return o.blockers(region, "", false, now)
}

// CreateBlockers adds the requested pool's evidence to regional diagnostics.
func (o *HACapacityObservation) CreateBlockers(region, pool string, now time.Time) []HACapacityBlocker {
	return o.blockers(region, pool, true, now)
}
func (o *HACapacityObservation) blockers(region, pool string, narrow bool, now time.Time) []HACapacityBlocker {
	if !o.available(now) {
		code := "observation_unavailable"
		if o != nil && o.unavailable != "" {
			code = o.unavailable
		}
		return []HACapacityBlocker{{Code: code}}
	}
	var out []HACapacityBlocker
	for _, f := range o.files {
		eligible, _, code := o.classify(f, region, now)
		if eligible && narrow {
			_, _, code = haPool(f.fields, pool)
		}
		if code != "" {
			out = append(out, HACapacityBlocker{f.key, code})
		}
	}
	return out
}

// scope applies independently valid exclusions before demanding identity or
// status. A broken field cannot exclude a box, but a valid non-HA neighbor can.
func (o *HACapacityObservation) scope(f haCapacityFile, region string, now time.Time) (excluded bool, code string) {
	if f.malformed {
		return false, "edges_malformed"
	}
	fields := f.fields
	coords := o.config.Regions[region]
	wantPlacement := region
	if region == o.config.home {
		wantPlacement = ""
	}
	placement, placementOK := haField[string](fields, "placement")
	if _, present := fields["placement"]; !present {
		placementOK = true
	}
	placementOK = placementOK && provision.ValidRegion(placement)
	if placementOK && placement != wantPlacement {
		return true, "outside_region"
	}
	bucket, bucketOK := haField[string](fields, "data_bucket")
	bucketOK = bucketOK && objstore.ValidBucketName(bucket)
	if bucketOK && bucket != coords.DataBucket {
		return true, "outside_data_bucket"
	}
	bucketRegion, bucketRegionOK := haField[string](fields, "data_bucket_region")
	bucketRegionOK = bucketRegionOK && haAWSRegion.MatchString(bucketRegion)
	if bucketRegionOK && bucketRegion != coords.DataBucketRegion {
		return true, "outside_data_region"
	}
	fp, fpOK := haField[string](fields, "secrets_key_fp")
	fpOK = fpOK && haFingerprint.MatchString(fp)
	if fpOK && o.fingerprint != "" && fp != o.fingerprint {
		return true, "outside_fingerprint"
	}
	caps, capsOK := haField[[]string](fields, "capabilities")
	capsOK = capsOK && haJSON(fields["capabilities"], true) == nil
	for _, capability := range caps {
		if capability == "" {
			capsOK = false
		}
	}
	if capsOK && !slices.Contains(caps, "region-ha-1") {
		return true, "no_ha_capability"
	}
	hibernation, hibernationOK := haField[bool](fields, "hibernation_configured")
	if hibernationOK && !hibernation {
		return true, "no_hibernation"
	}
	at, atOK := haTime(fields, "generation")
	if atOK && now.Sub(at) > boxchoice.MaxEdgesAge {
		return true, "edges_stale"
	}
	v, vOK := haField[int](fields, "v")
	if !placementOK || !bucketOK || !bucketRegionOK || !fpOK || o.fingerprint == "" || !capsOK || !hibernationOK {
		return false, "scope_unknown"
	}
	if !vOK || v != 1 {
		return false, "edges_version"
	}
	if !atOK || at.After(now.Add(time.Minute)) {
		return false, "edges_time"
	}
	aws, awsOK := haField[string](fields, "region")
	if !awsOK || !haAWSRegion.MatchString(aws) {
		return false, "scope_unknown"
	}
	if aws != coords.AWSRegion {
		return false, "aws_region_conflict"
	}
	return false, ""
}
func (o *HACapacityObservation) classify(f haCapacityFile, region string, now time.Time) (eligible, known bool, code string) {
	excluded, code := o.scope(f, region, now)
	if excluded {
		return false, true, code
	}
	if code != "" {
		return false, false, code
	}
	box, bok := haField[string](f.fields, "box")
	id, iok := haField[string](f.fields, "box_id")
	if !bok || !iok || box != f.ref || id != f.ref {
		return false, false, "reference_conflict"
	}
	if f.identityCode != "" {
		return false, f.identityCode == "identity_invalid" || f.identityCode == "identity_unbound", f.identityCode
	}
	if f.instance == "" {
		return false, false, "identity_missing"
	}
	if f.statusCode != "" {
		return false, false, f.statusCode
	}
	if f.report == nil {
		return false, false, "status_missing"
	}
	b := f.report
	if b.Metrics == nil || b.Metrics.InstanceID == "" {
		return false, false, "status_instance_missing"
	}
	if b.Metrics.InstanceID != f.instance {
		return false, false, "instance_conflict"
	}
	if b.GeneratedAt.IsZero() || b.GeneratedAt.After(now.Add(time.Minute)) {
		return false, false, "status_time"
	}
	if status.BoxStale(*b, now, status.SnapshotPeriod) {
		return false, true, "status_stale"
	}
	role, rok := haField[string](f.fields, "box_role")
	admitted, aok := haField[bool](f.fields, "admitted")
	drained, dok := haField[bool](f.fields, "drained")
	draining, lok := haField[bool](f.fields, "draining")
	if _, present := f.fields["draining"]; !present {
		lok = true
	}
	if !rok || !aok || !dok || !lok || !slices.Contains([]string{"serve", "booting", "drain", "platform"}, role) {
		return false, false, "admission_unknown"
	}
	if role != "serve" || !admitted || drained || draining {
		return false, true, "admission_excluded"
	}
	head, ok := haField[haFields](f.fields, "headroom")
	if _, present := f.fields["headroom"]; !present {
		ok = true
	}
	if !ok {
		return false, false, "headroom_unknown"
	}
	numbers := make([]int64, 4)
	for i, key := range []string{"mem_free_mib", "mem_total_mib", "disk_free_mib", "disk_total_mib"} {
		n, ok := haField[int64](head, key)
		if _, present := head[key]; !present {
			ok = true
		}
		if !ok || n < 0 || n > math.MaxInt64/100 {
			return false, false, "headroom_unknown"
		}
		numbers[i] = n
	}
	_, memTotalPresent := head["mem_total_mib"]
	_, diskTotalPresent := head["disk_total_mib"]
	if (memTotalPresent && numbers[0] > numbers[1]) || (diskTotalPresent && numbers[2] > numbers[3]) {
		return false, false, "headroom_unknown"
	}
	generation, _ := haField[string](f.fields, "generation")
	cand := boxchoice.Candidate{BoxID: f.ref, Generation: generation, MemFreeMiB: numbers[0], MemTotalMiB: numbers[1], DiskFreeMiB: numbers[2], DiskTotalMiB: numbers[3]}
	if len(boxchoice.Placeable([]boxchoice.Candidate{cand}, nil, now)) == 0 {
		return false, true, "headroom_excluded"
	}
	return true, true, ""
}
func haPool(fields haFields, pool string) (eligible, known bool, code string) {
	inbound, ok := haField[bool](fields, "accepts_inbound")
	if !ok {
		return false, false, "inbound_unknown"
	}
	if !inbound {
		return false, true, "inbound_excluded"
	}
	if pool == "" {
		shared, ok := haField[bool](fields, "serves_shared_pool")
		if !ok {
			return false, false, "shared_pool_unknown"
		}
		return shared, true, ""
	}
	pools, ok := haField[[]string](fields, "named_pools")
	if !ok {
		if raw, present := fields["named_pools"]; !present || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return false, false, "named_pools_missing"
		}
		return false, false, "named_pools_malformed"
	}
	for _, p := range pools {
		if p == "" || !provision.ValidPool(p) {
			return false, false, "named_pools_malformed"
		}
	}
	return slices.Contains(pools, pool), true, ""
}

func haSidecarPool(fields haFields, pool, placement string) (bool, bool, string) {
	pools, known := edgesfile.PoolEvidence(fields["served_pools"]).Pools()
	if !known {
		return false, false, "served_pools_unknown"
	}
	if !slices.Contains(pools, pool) {
		return false, true, "pool_excluded"
	}
	switch placement {
	case provision.PlacementAny:
		return true, true, ""
	case provision.PlacementNoInbound:
		inbound, known := haField[bool](fields, "accepts_inbound")
		if !known {
			return false, false, "inbound_unknown"
		}
		if inbound {
			return false, true, "inbound_excluded"
		}
		return true, true, ""
	default:
		return false, false, "sidecar_placement_unknown"
	}
}
