// Package plans is the per-account plan catalog and the limits it implies
// (spec docs/superpowers/specs/2026-10-20-plans-caps-packs-design.md §4).
//
// A deployment opts in by configuring a catalog. With none, there are no
// caps and no billing: nothing in this package is consulted. The console is
// the only writer of an account's effective limits; boxes read them from
// the record in record.go.
package plans

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/ratelimit"
)

// Limits is one set of caps. In a plan it is the plan's caps; in a pack it
// is what one unit of the pack adds; in a catalog's Ceilings it is the most
// any packed plan may reach. Zero means "not set" for sponsored overrides
// and ceilings.
type Limits struct {
	RunningThings    int    `json:"running_things,omitempty"`
	SidecarsPerApp   int    `json:"sidecars_per_app,omitempty"`
	IdleSeconds      int    `json:"idle_seconds,omitempty"`
	MemoryTier       string `json:"memory_tier,omitempty"` // MemorySmall | MemoryDefault
	AwakeHoursMonth  int    `json:"awake_hours_month,omitempty"`
	DiskBytes        int64  `json:"disk_bytes,omitempty"`    // per running thing
	StorageBytes     int64  `json:"storage_bytes,omitempty"` // per account
	StorageSelfServe bool   `json:"storage_self_serve,omitempty"`
	// StorageScanRequired is set on a plan whose self-serve stores are
	// always virus-scanned (#1076): the console turns scanning and its
	// enforcement on when it provisions one, and refuses a store it cannot
	// scan. A requirement, not an allowance, so a sponsored override never
	// lifts it (generous).
	StorageScanRequired bool `json:"storage_scan_required,omitempty"`
	EmailPerDay         int  `json:"email_per_day,omitempty"`
	// EmailPerHour caps the account's sends in one UTC hour (#1076). Zero
	// is no hourly limit. The console holds the account's mail back once
	// the hour's sends reach it, until the hour rolls (planmail.go).
	EmailPerHour        int   `json:"email_per_hour,omitempty"`
	BandwidthBytesMonth int64 `json:"bandwidth_bytes_month,omitempty"`
	PDFRendersMonth     int   `json:"pdf_renders_month,omitempty"`
	MediaMinutesMonth   int   `json:"media_minutes_month,omitempty"` // per UTC month: a video minute is 1, above 1080p 2, an audio minute 0.1 (internal/mediajobs); 0 is no limit
	CustomDomains       bool  `json:"custom_domains,omitempty"`
	Fleets              bool  `json:"fleets,omitempty"`
	MinScheduleSeconds  int   `json:"min_schedule_seconds,omitempty"`
	HistoryDays         int   `json:"history_days,omitempty"`

	// What an instance owner may set for the edge rate limit (spec
	// 2026-10-24-edge-rate-limit-design.md §5.3). Zero is no ceiling. The
	// per-second rate and the burst may not sit below the platform default:
	// a plan that went lower would throttle an instance that never asked for
	// a limit. The client share has no such floor.
	RateClientShare int `json:"rate_client_share,omitempty"`
	RatePerSecond   int `json:"rate_per_second,omitempty"`
	RateBurst       int `json:"rate_burst,omitempty"`
}

// RateCeiling is these limits' rate fields as the edge's ceiling.
func (l Limits) RateCeiling() ratelimit.Ceiling {
	return ratelimit.Ceiling{ClientShare: l.RateClientShare, Rate: l.RatePerSecond, Burst: l.RateBurst}
}

// The memory tiers a plan may name. The numbers behind them belong to the
// host (internal/cgroup), not to the catalog.
const (
	MemorySmall   = "small"
	MemoryDefault = "default"
)

// Plan is one plan in a catalog. Every plan is flat: its price and its
// limits are the same however many people the account has (#1033; the
// per-member team plans of catalog 2026-10-20-v1 are gone).
type Plan struct {
	// Name is what people see the plan called, when that is not its key
	// with a capital letter ("Teams" for the key community). Empty means
	// the key, capitalised (DisplayName). Renaming a key would orphan
	// every account row, record and price key that names it, so a new
	// name goes here instead.
	Name   string   `json:"name,omitempty"`
	Paid   bool     `json:"paid"`
	Limits Limits   `json:"limits"`
	Packs  []string `json:"packs,omitempty"` // pack names this plan may buy
	// MaxMembers caps an account's people (owners and members). Zero is
	// no cap.
	MaxMembers int `json:"max_members,omitempty"`
	// Ceilings, when set, replaces the catalog's ceilings for this plan
	// alone (CeilingsFor). A plan whose own limits sit near the catalog's
	// ceilings needs room above them for its packs.
	Ceilings *Limits `json:"ceilings,omitempty"`
	// KeptStorage, when set, is the object storage an account on this plan
	// keeps from the plan's earlier offer (#1076): an account an operator
	// approved for object storage before ApprovedBefore keeps StorageBytes
	// when the plan's own is lower. The console records it on the account
	// once (internal/console/plankept.go); Limits.WithKept applies it.
	KeptStorage *KeptStorage `json:"kept_storage,omitempty"`
}

// KeptStorage is a plan's grandfathered object storage (Plan.KeptStorage).
type KeptStorage struct {
	// ApprovedBefore is an RFC 3339 time in whole seconds: only an
	// approval decided before it is kept.
	ApprovedBefore string `json:"approved_before"`
	StorageBytes   int64  `json:"storage_bytes"`

	approvedBefore time.Time
}

// Cutoff is ApprovedBefore as a time.
func (k *KeptStorage) Cutoff() time.Time { return k.approvedBefore }

// Pack is one pack type: what a unit adds, and how many units one account
// may hold.
type Pack struct {
	Adds        Limits `json:"adds"`
	MaxQuantity int    `json:"max_quantity"`
}

// Catalog is a deployment's plan catalog.
type Catalog struct {
	Version               string          `json:"version"`
	DefaultPlan           string          `json:"default_plan"`
	FreeAccountsPerPerson int             `json:"free_accounts_per_person"`
	Plans                 map[string]Plan `json:"plans"`
	Packs                 map[string]Pack `json:"packs"`
	Ceilings              Limits          `json:"ceilings"`
	// SponsorAccountsBefore, when set, is an RFC 3339 time in whole
	// seconds: every account created before it that has no plan of its own
	// is sponsored with no limits when plans go on (Paul, 2026-10-31). The
	// console does it at start, before it serves
	// (internal/console/plansponsor.go). Empty is unset, and is left out of
	// the ID's canonical form, so a catalog without it keeps the ID it had.
	SponsorAccountsBefore string `json:"sponsor_accounts_before,omitempty"`

	id            string
	sponsorCutoff time.Time
}

var (
	ErrUnknownPlan    = errors.New("no such plan")
	ErrUnknownPack    = errors.New("no such pack")
	ErrPackNotOffered = errors.New("this plan does not offer that pack")
	ErrPackQuantity   = errors.New("pack quantity out of range")
)

// LoadCatalog reads and parses the catalog file at path.
func LoadCatalog(path string) (*Catalog, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := ParseCatalog(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// ParseCatalog parses and validates a catalog. Unknown fields are refused:
// a misspelt limit would otherwise read as zero.
func ParseCatalog(b []byte) (*Catalog, error) {
	if err := refuseTeamPlans(b); err != nil {
		return nil, fmt.Errorf("plan catalog: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var c Catalog
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("plan catalog: %w", err)
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("plan catalog: %w", err)
	}
	canon, err := json.Marshal(c) // map keys marshal sorted: canonical
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(canon)
	c.id = c.Version + "@" + hex.EncodeToString(sum[:])[:12]
	return &c, nil
}

// refuseTeamPlans names the problem when a catalog still has a per-member
// team plan, which the unknown-field refusal would only call "unknown field
// team". Such a catalog (2026-10-20-v1 and earlier) needs replacing, with
// the price book that prices it, not loading.
func refuseTeamPlans(b []byte) error {
	var raw struct {
		Plans map[string]map[string]json.RawMessage `json:"plans"`
	}
	if json.Unmarshal(b, &raw) != nil {
		return nil // the strict decode reports it
	}
	names := make([]string, 0, len(raw.Plans))
	for name := range raw.Plans {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if _, ok := raw.Plans[name]["team"]; ok {
			return fmt.Errorf("plan %q is a per-member team plan, which this console no longer sells: install a catalog of flat plans (2026-11-14-v1 or later) with the price book that prices it", name)
		}
	}
	return nil
}

// ID names this catalog's exact content: its version and a digest. A
// catalog edited without a version bump gets a different ID, so a record
// can never claim a version whose content it does not carry.
func (c *Catalog) ID() string { return c.id }

// sponsorCutoffShape is the only shape sponsor_accounts_before may take:
// RFC 3339 in whole seconds, upper-case T, Z or a +hh:mm/-hh:mm offset.
var sponsorCutoffShape = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(Z|[+-]\d{2}:\d{2})$`)

var errSponsorCutoffShape = errors.New("not whole seconds")

// wholeSecondTime parses s, which must have sponsorCutoffShape.
func wholeSecondTime(s string) (time.Time, error) {
	if !sponsorCutoffShape.MatchString(s) {
		return time.Time{}, errSponsorCutoffShape
	}
	return time.Parse(time.RFC3339, s)
}

// SponsorCutoff is SponsorAccountsBefore as a time, or the zero time when
// it is unset.
func (c *Catalog) SponsorCutoff() time.Time { return c.sponsorCutoff }

func (c *Catalog) validate() error {
	if c.Version == "" {
		return errors.New("version is required")
	}
	if len(c.Plans) == 0 {
		return errors.New("at least one plan is required")
	}
	if _, ok := c.Plans[c.DefaultPlan]; !ok {
		return fmt.Errorf("default_plan %q is not a plan", c.DefaultPlan)
	}
	if c.FreeAccountsPerPerson < 0 {
		return errors.New("free_accounts_per_person is negative")
	}
	if c.SponsorAccountsBefore != "" {
		// Whole seconds only, checked on the raw string against one strict
		// shape before parsing: accounts record their creation to the
		// second, so any fraction would be compared truncated, and Go's
		// parser takes '.' and ',' fractions and drops digits past the
		// ninth. Anything the pattern lets through is a whole second.
		t, err := wholeSecondTime(c.SponsorAccountsBefore)
		if err != nil {
			return fmt.Errorf("sponsor_accounts_before %q is not an RFC 3339 time in whole seconds, like 2026-11-01T09:00:00Z", c.SponsorAccountsBefore)
		}
		c.sponsorCutoff = t
	}
	if err := c.Ceilings.nonNegative(); err != nil {
		return fmt.Errorf("ceilings: %w", err)
	}
	if err := c.Ceilings.rateAboveDefault(); err != nil {
		return fmt.Errorf("ceilings: %w", err)
	}
	for name, p := range c.Plans {
		if err := p.Limits.nonNegative(); err != nil {
			return fmt.Errorf("plan %q: %w", name, err)
		}
		if p.MaxMembers < 0 {
			return fmt.Errorf("plan %q: max_members may not be negative", name)
		}
		if !planNameShape.MatchString(p.Name) {
			return fmt.Errorf("plan %q: name %q is not 1 to 40 letters, digits, spaces or hyphens starting with a letter", name, p.Name)
		}
		if ce := p.Ceilings; ce != nil {
			if err := ce.nonNegative(); err != nil {
				return fmt.Errorf("plan %q: ceilings: %w", name, err)
			}
			if err := ce.rateAboveDefault(); err != nil {
				return fmt.Errorf("plan %q: ceilings: %w", name, err)
			}
		}
		if err := p.Limits.rateAboveDefault(); err != nil {
			return fmt.Errorf("plan %q: %w", name, err)
		}
		if k := p.KeptStorage; k != nil {
			t, err := wholeSecondTime(k.ApprovedBefore)
			if err != nil {
				return fmt.Errorf("plan %q: kept_storage approved_before %q is not an RFC 3339 time in whole seconds, like 2026-11-15T00:00:00Z", name, k.ApprovedBefore)
			}
			if k.StorageBytes <= 0 {
				return fmt.Errorf("plan %q: kept_storage storage_bytes must be positive", name)
			}
			k.approvedBefore = t
		}
		switch p.Limits.MemoryTier {
		case "", MemorySmall, MemoryDefault:
		default:
			return fmt.Errorf("plan %q: memory_tier %q is not %q or %q", name, p.Limits.MemoryTier, MemorySmall, MemoryDefault)
		}
		for _, pk := range p.Packs {
			if _, ok := c.Packs[pk]; !ok {
				return fmt.Errorf("plan %q offers pack %q, which is not defined", name, pk)
			}
		}
	}
	for name, pk := range c.Packs {
		if pk.MaxQuantity < 1 {
			return fmt.Errorf("pack %q: max_quantity must be at least 1", name)
		}
		if err := pk.Adds.nonNegative(); err != nil {
			return fmt.Errorf("pack %q: %w", name, err)
		}
		if pk.Adds != pk.Adds.additive() {
			return fmt.Errorf("pack %q may only add running_things, disk_bytes, storage_bytes, email_per_day, bandwidth_bytes_month or media_minutes_month", name)
		}
	}
	return nil
}

// planNameShape is what a plan's display name may be: empty, or a short
// run of letters, digits, spaces and hyphens that starts with a letter.
var planNameShape = regexp.MustCompile(`^(\p{L}[\p{L}\p{N} -]{0,39})?$`)

// DisplayName is what people see plan called: its Name when the catalog
// sets one, else its key with a capital letter ("personal" is "Personal").
// A plan the catalog does not have is capitalised too.
func (c *Catalog) DisplayName(plan string) string {
	if c != nil {
		if p, ok := c.Plans[plan]; ok && p.Name != "" {
			return p.Name
		}
	}
	return Capitalise(plan)
}

// Capitalise is s with its first letter in upper case.
func Capitalise(s string) string {
	if s == "" {
		return ""
	}
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}

// CeilingsFor is the ceilings that clamp plan: its own when it sets them,
// else the catalog's.
func (c *Catalog) CeilingsFor(plan string) Limits {
	if p, ok := c.Plans[plan]; ok && p.Ceilings != nil {
		return *p.Ceilings
	}
	return c.Ceilings
}

func (l Limits) nonNegative() error {
	if l.RunningThings < 0 || l.SidecarsPerApp < 0 || l.IdleSeconds < 0 || l.AwakeHoursMonth < 0 ||
		l.DiskBytes < 0 || l.StorageBytes < 0 || l.EmailPerDay < 0 || l.EmailPerHour < 0 || l.BandwidthBytesMonth < 0 ||
		l.MinScheduleSeconds < 0 || l.HistoryDays < 0 || l.PDFRendersMonth < 0 || l.MediaMinutesMonth < 0 ||
		l.RateClientShare < 0 || l.RatePerSecond < 0 || l.RateBurst < 0 {
		return errors.New("limits may not be negative")
	}
	return nil
}

// rateAboveDefault refuses a rate or burst set below the platform default.
// Zero is unset and passes.
func (l Limits) rateAboveDefault() error {
	if l.RatePerSecond != 0 && l.RatePerSecond < ratelimit.Defaults.Rule.Rate {
		return fmt.Errorf("rate_per_second %d is below the platform default %d", l.RatePerSecond, ratelimit.Defaults.Rule.Rate)
	}
	if l.RateBurst != 0 && l.RateBurst < ratelimit.Defaults.Rule.Burst {
		return fmt.Errorf("rate_burst %d is below the platform default %d", l.RateBurst, ratelimit.Defaults.Rule.Burst)
	}
	return nil
}

// additive is l with only the fields a pack may raise, and a ceiling clamps.
func (l Limits) additive() Limits {
	return Limits{
		RunningThings:       l.RunningThings,
		DiskBytes:           l.DiskBytes,
		StorageBytes:        l.StorageBytes,
		EmailPerDay:         l.EmailPerDay,
		BandwidthBytesMonth: l.BandwidthBytesMonth,
		MediaMinutesMonth:   l.MediaMinutesMonth,
	}
}

// Effective is an account's limits: the plan's, plus each pack's quantity
// times its adds, clamped to the plan's ceilings (CeilingsFor), then merged
// with a sponsored override taking the more generous value per field.
// Sponsored values are not clamped: a sponsored figure above a ceiling is
// an explicit operator decision (spec §8.7). How many people the account
// has never changes its limits.
func (c *Catalog) Effective(plan string, packs map[string]int, sponsored *Limits) (Limits, error) {
	p, ok := c.Plans[plan]
	if !ok {
		return Limits{}, fmt.Errorf("%w: %q", ErrUnknownPlan, plan)
	}
	l := p.Limits
	ce := c.CeilingsFor(plan)
	names := make([]string, 0, len(packs))
	for name := range packs {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		qty := packs[name]
		pk, ok := c.Packs[name]
		if !ok {
			return Limits{}, fmt.Errorf("%w: %q", ErrUnknownPack, name)
		}
		if !slices.Contains(p.Packs, name) {
			return Limits{}, fmt.Errorf("%w: %q on %q", ErrPackNotOffered, name, plan)
		}
		if qty < 1 || qty > pk.MaxQuantity {
			return Limits{}, fmt.Errorf("%w: %q has %d, allowed 1 to %d", ErrPackQuantity, name, qty, pk.MaxQuantity)
		}
		fits := true
		l.RunningThings = addPack(l.RunningThings, qty, pk.Adds.RunningThings, &fits)
		l.DiskBytes = addPack(l.DiskBytes, qty, pk.Adds.DiskBytes, &fits)
		l.StorageBytes = addPack(l.StorageBytes, qty, pk.Adds.StorageBytes, &fits)
		l.EmailPerDay = addPack(l.EmailPerDay, qty, pk.Adds.EmailPerDay, &fits)
		l.BandwidthBytesMonth = addPack(l.BandwidthBytesMonth, qty, pk.Adds.BandwidthBytesMonth, &fits)
		// Zero media minutes is no limit: a pack leaves that as it is,
		// rather than buying the account a smaller allowance.
		if l.MediaMinutesMonth > 0 {
			l.MediaMinutesMonth = addPack(l.MediaMinutesMonth, qty, pk.Adds.MediaMinutesMonth, &fits)
		}
		if !fits {
			return Limits{}, fmt.Errorf("%w: %q overflows", ErrPackQuantity, name)
		}
	}
	l.RunningThings = clamp(l.RunningThings, ce.RunningThings)
	l.DiskBytes = clamp(l.DiskBytes, ce.DiskBytes)
	l.StorageBytes = clamp(l.StorageBytes, ce.StorageBytes)
	l.EmailPerDay = clamp(l.EmailPerDay, ce.EmailPerDay)
	l.BandwidthBytesMonth = clamp(l.BandwidthBytesMonth, ce.BandwidthBytesMonth)
	l.PDFRendersMonth = clamp(l.PDFRendersMonth, ce.PDFRendersMonth)
	l.MediaMinutesMonth = clamp(l.MediaMinutesMonth, ce.MediaMinutesMonth)
	l.IdleSeconds = clamp(l.IdleSeconds, ce.IdleSeconds)
	l.RateClientShare = clampRate(l.RateClientShare, ce.RateClientShare)
	l.RatePerSecond = clampRate(l.RatePerSecond, ce.RatePerSecond)
	l.RateBurst = clampRate(l.RateBurst, ce.RateBurst)
	if sponsored != nil {
		l = l.generous(*sponsored)
	}
	return l, nil
}

func clamp[T int | int64](v, ceiling T) T {
	if ceiling > 0 && v > ceiling {
		return ceiling
	}
	return v
}

// clampRate is clamp for the rate fields, where zero on the plan side means
// no ceiling of its own, not a small value. Under a catalog ceiling that
// would leave the instance owner unbounded, so a zero becomes the ceiling.
func clampRate(v, ceiling int) int {
	if v == 0 {
		return ceiling
	}
	return clamp(v, ceiling)
}

// generous merges o into l field by field, keeping the more generous value.
// Zero in o means unset.
func (l Limits) generous(o Limits) Limits {
	l.RunningThings = max(l.RunningThings, o.RunningThings)
	l.SidecarsPerApp = max(l.SidecarsPerApp, o.SidecarsPerApp)
	l.IdleSeconds = max(l.IdleSeconds, o.IdleSeconds)
	l.AwakeHoursMonth = max(l.AwakeHoursMonth, o.AwakeHoursMonth)
	l.DiskBytes = max(l.DiskBytes, o.DiskBytes)
	l.StorageBytes = max(l.StorageBytes, o.StorageBytes)
	l.EmailPerDay = max(l.EmailPerDay, o.EmailPerDay)
	// Zero on the plan side is no hourly limit, the most generous value
	// (generousRate's rule).
	l.EmailPerHour = generousRate(l.EmailPerHour, o.EmailPerHour)
	l.BandwidthBytesMonth = max(l.BandwidthBytesMonth, o.BandwidthBytesMonth)
	l.PDFRendersMonth = max(l.PDFRendersMonth, o.PDFRendersMonth)
	// Zero media minutes on the plan side is no limit (generousRate's
	// rule), as Effective's pack path keeps it.
	l.MediaMinutesMonth = generousRate(l.MediaMinutesMonth, o.MediaMinutesMonth)
	l.HistoryDays = max(l.HistoryDays, o.HistoryDays)
	l.RateClientShare = generousRate(l.RateClientShare, o.RateClientShare)
	l.RatePerSecond = generousRate(l.RatePerSecond, o.RatePerSecond)
	l.RateBurst = generousRate(l.RateBurst, o.RateBurst)
	l.StorageSelfServe = l.StorageSelfServe || o.StorageSelfServe
	// StorageScanRequired stays the plan's: o cannot lift a requirement.
	l.CustomDomains = l.CustomDomains || o.CustomDomains
	l.Fleets = l.Fleets || o.Fleets
	if o.MemoryTier == MemoryDefault {
		l.MemoryTier = MemoryDefault
	}
	// A shorter minimum interval is the more generous one; zero is unset.
	if o.MinScheduleSeconds > 0 && (l.MinScheduleSeconds == 0 || o.MinScheduleSeconds < l.MinScheduleSeconds) {
		l.MinScheduleSeconds = o.MinScheduleSeconds
	}
	return l
}

// WithKept is l with an account's kept limits (Plan.KeptStorage, recorded
// on the account) merged in, keeping the more generous value per field. nil
// keeps l.
func (l Limits) WithKept(kept *Limits) Limits {
	if kept == nil {
		return l
	}
	return l.generous(*kept)
}

// generousRate is generous for a rate field. On the plan side zero is no
// ceiling, the most generous value there is, so it stays zero whatever is
// sponsored; plain max would turn an unlimited plan and a sponsored 1 into
// 1. A sponsored zero is unset, as for every other field.
func generousRate(plan, sponsored int) int {
	if plan == 0 || sponsored == 0 {
		return plan
	}
	return max(plan, sponsored)
}

// addPack is v + qty*add, refusing (ok = false) anything that would overflow
// int64. Values are non-negative (validate), so only the upper bound matters;
// int is 64-bit on every platform this builds for.
func addPack[T int | int64](v T, qty int, add T, fits *bool) T {
	if add != 0 && int64(qty) > (math.MaxInt64-int64(v))/int64(add) {
		*fits = false
		return v
	}
	return v + T(qty)*add
}
