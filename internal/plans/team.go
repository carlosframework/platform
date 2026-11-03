package plans

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"strconv"
	"strings"
)

// Team makes a plan a team plan: its pooled limits are a paid base plan's,
// multiplied per member and shared across the account. Disk is not pooled
// (it stays per running thing, from the team plan's own limits), and packs
// stay flat per account.
type Team struct {
	Base           string `json:"base"`             // a paid, non-team plan whose pooled limits multiply
	PerMemberMilli int    `json:"per_member_milli"` // 200 = 0.2, 2000 = 2
	MinMembers     int    `json:"min_members"`      // billed and limited at no fewer
}

// MaxTeamMembers bounds the member count Effective accepts and a team's
// min_members.
const MaxTeamMembers = 10000

// maxPerMemberMilli bounds per_member_milli: a multiple of 100 per member.
const maxPerMemberMilli = 100000

// ErrTeamMembers refuses a member count outside 0 to MaxTeamMembers, or one
// whose limits would overflow.
var ErrTeamMembers = errors.New("team member count out of range")

// PooledLimits are the limits a team plan takes from its base, multiplied
// per member, by JSON name. Disk is not one of them (Call 7).
var PooledLimits = []string{"running_things", "awake_hours_month", "storage_bytes", "email_per_day", "bandwidth_bytes_month", "pdf_renders_month"}

// pooledFields is PooledLimits as accessors, in the same order (a test
// keeps the two equal).
var pooledFields = []struct {
	name string
	get  func(Limits) int64
	set  func(*Limits, int64)
}{
	{"running_things", func(l Limits) int64 { return int64(l.RunningThings) }, func(l *Limits, v int64) { l.RunningThings = int(v) }},
	{"awake_hours_month", func(l Limits) int64 { return int64(l.AwakeHoursMonth) }, func(l *Limits, v int64) { l.AwakeHoursMonth = int(v) }},
	{"storage_bytes", func(l Limits) int64 { return l.StorageBytes }, func(l *Limits, v int64) { l.StorageBytes = v }},
	{"email_per_day", func(l Limits) int64 { return int64(l.EmailPerDay) }, func(l *Limits, v int64) { l.EmailPerDay = int(v) }},
	{"bandwidth_bytes_month", func(l Limits) int64 { return l.BandwidthBytesMonth }, func(l *Limits, v int64) { l.BandwidthBytesMonth = v }},
	{"pdf_renders_month", func(l Limits) int64 { return int64(l.PDFRendersMonth) }, func(l *Limits, v int64) { l.PDFRendersMonth = int(v) }},
}

// Billed is the member count the account is billed and limited at: never
// fewer than MinMembers.
func (t *Team) Billed(members int) int { return max(members, t.MinMembers) }

// PerMember is the per-member multiple as a decimal: 200 is "0.2", 2000
// is "2", 1250 is "1.25".
func (t *Team) PerMember() string {
	whole, frac := t.PerMemberMilli/1000, t.PerMemberMilli%1000
	if frac == 0 {
		return strconv.Itoa(whole)
	}
	return strings.TrimRight(fmt.Sprintf("%d.%03d", whole, frac), "0")
}

// validateTeams checks every plan's team block and max_members. It runs
// after each plan's own limits are checked.
func (c *Catalog) validateTeams() error {
	for name, p := range c.Plans {
		if p.MaxMembers < 0 {
			return fmt.Errorf("plan %q: max_members may not be negative", name)
		}
		t := p.Team
		if t == nil {
			continue
		}
		if p.MaxMembers != 0 {
			return fmt.Errorf("plan %q: a team plan may not set max_members", name)
		}
		base, ok := c.Plans[t.Base]
		switch {
		case !ok:
			return fmt.Errorf("plan %q: team base %q is not a plan", name, t.Base)
		case !base.Paid:
			return fmt.Errorf("plan %q: team base %q is not a paid plan", name, t.Base)
		case base.Team != nil:
			return fmt.Errorf("plan %q: team base %q is itself a team plan", name, t.Base)
		}
		if t.PerMemberMilli < 1 || t.PerMemberMilli > maxPerMemberMilli {
			return fmt.Errorf("plan %q: per_member_milli must be 1 to %d", name, maxPerMemberMilli)
		}
		if t.MinMembers < 1 || t.MinMembers > MaxTeamMembers {
			return fmt.Errorf("plan %q: min_members must be 1 to %d", name, MaxTeamMembers)
		}
		for _, f := range pooledFields {
			if f.get(p.Limits) != 0 {
				return fmt.Errorf("plan %q: a team plan takes %s from its base and may not set it", name, f.name)
			}
		}
	}
	return nil
}

// scalePooled sets each pooled field of dst to src's times scale / 1000,
// rounded down. ok is false if any result would overflow int64. Values are
// non-negative (validate).
func scalePooled(dst *Limits, src Limits, scale uint64) (ok bool) {
	for _, f := range pooledFields {
		hi, lo := bits.Mul64(uint64(f.get(src)), scale)
		if hi >= 1000 { // the quotient would not fit 64 bits
			return false
		}
		q, _ := bits.Div64(hi, lo, 1000)
		if q > math.MaxInt64 {
			return false
		}
		f.set(dst, int64(q))
	}
	return true
}
