// Package ratelimit holds the per-instance rate-limit settings the edge
// enforces: the owner-facing shape, the defaults, and the resolution of
// owner settings against a plan ceiling into the values the edge acts on.
//
// It is a leaf package. It imports nothing from this repository so the plan
// catalog, the provisioner and the edge can all depend on it.
package ratelimit

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Rule is one set of limits. A zero field means "not set": in Settings it
// inherits the default (or, for a path rule, the base rule); in a Ceiling it
// means no ceiling.
type Rule struct {
	ClientShare int `json:"client_share,omitempty"` // in-flight per client while busy
	Rate        int `json:"rate,omitempty"`         // backstop, requests per second
	Burst       int `json:"burst,omitempty"`        // backstop bucket size
}

// PathRule overrides the base rule for requests whose path starts with Prefix.
type PathRule struct {
	Prefix string `json:"prefix"`
	Rule
}

// Settings is what an instance owner sets. The zero Settings means "use the
// defaults", and is stored as an empty string.
type Settings struct {
	BusyAt int `json:"busy_at,omitempty"` // in-flight count at which per-client shares start to apply
	Rule
	Paths []PathRule `json:"paths,omitempty"`
}

const (
	// MaxPaths bounds the per-path rules so the edge's lookup stays a short scan.
	MaxPaths = 8
	// MaxValue bounds every numeric field. It is far above anything a real
	// instance needs and keeps products and sums well inside int range.
	MaxValue = 1_000_000
)

// Defaults is what an instance gets for every field its owner leaves unset.
var Defaults = Settings{BusyAt: 64, Rule: Rule{ClientShare: 16, Rate: 300, Burst: 1000}}

// Validate reports the first problem in s. Messages name the offending field
// as it appears in the settings JSON, under a "rate_limit." prefix.
func (s Settings) Validate() error {
	if err := checkValue("rate_limit.busy_at", s.BusyAt); err != nil {
		return err
	}
	if err := s.Rule.validate("rate_limit"); err != nil {
		return err
	}
	if len(s.Paths) > MaxPaths {
		return fmt.Errorf("rate_limit.paths: %d rules, at most %d", len(s.Paths), MaxPaths)
	}
	seen := make(map[string]int, len(s.Paths))
	for i, p := range s.Paths {
		at := fmt.Sprintf("rate_limit.paths[%d]", i)
		switch {
		case p.Prefix == "":
			return fmt.Errorf("%s.prefix: empty", at)
		case !strings.HasPrefix(p.Prefix, "/"):
			return fmt.Errorf("%s.prefix: must start with /", at)
		}
		if j, dup := seen[p.Prefix]; dup {
			return fmt.Errorf("%s.prefix: same as paths[%d]", at, j)
		}
		seen[p.Prefix] = i
		if err := p.Rule.validate(at); err != nil {
			return err
		}
	}
	return nil
}

func (r Rule) validate(at string) error {
	if err := checkValue(at+".client_share", r.ClientShare); err != nil {
		return err
	}
	if err := checkValue(at+".rate", r.Rate); err != nil {
		return err
	}
	return checkValue(at+".burst", r.Burst)
}

func checkValue(field string, v int) error {
	if v < 0 || v > MaxValue {
		return fmt.Errorf("%s: %d is outside 0 to %d", field, v, MaxValue)
	}
	return nil
}

// Canonical is the stored form of s: "" for the zero Settings, otherwise its
// JSON with Paths sorted by Prefix, so equal settings compare equal as
// strings whatever order the owner wrote the paths in. It does not change s.
func (s Settings) Canonical() string {
	if s.BusyAt == 0 && s.Rule == (Rule{}) && len(s.Paths) == 0 {
		return ""
	}
	c := s
	if len(s.Paths) > 0 {
		c.Paths = append([]PathRule(nil), s.Paths...)
		sort.Slice(c.Paths, func(i, j int) bool { return c.Paths[i].Prefix < c.Paths[j].Prefix })
	}
	b, err := json.Marshal(c)
	if err != nil {
		// Settings is plain ints and strings; Marshal cannot fail on it.
		panic("ratelimit: marshal settings: " + err.Error())
	}
	return string(b)
}

// Parse reads the stored form back. The empty string is the zero Settings.
// It decodes only; call Validate to check the values.
func Parse(col string) (Settings, error) {
	var s Settings
	if col == "" {
		return s, nil
	}
	if err := json.Unmarshal([]byte(col), &s); err != nil {
		return Settings{}, fmt.Errorf("rate_limit: %w", err)
	}
	return s, nil
}

// Ceiling is the most a plan allows an instance. A zero field is no ceiling.
// BusyAt has none: it only moves the point where fair-sharing starts, and
// raising it never lets one client take more than the backstop allows.
type Ceiling struct{ ClientShare, Rate, Burst int }

// Effective is Settings resolved against defaults and a Ceiling: every field
// is filled and nothing exceeds the ceiling. This is what the edge enforces.
type Effective struct {
	BusyAt int        `json:"busy_at"`
	Base   Rule       `json:"base"`
	Paths  []PathRule `json:"paths,omitempty"` // longest prefix first
}

// Resolve starts from Defaults, overlays the owner's non-zero fields, lets
// each path rule inherit any field it left zero from the resolved base, and
// then clamps ClientShare, Rate and Burst to the ceiling's non-zero values.
//
// A plan can never push the backstop below the platform default (spec §9,
// ruling 1). The catalog refuses such a ceiling when it loads; a non-zero
// Rate or Burst ceiling under the default that arrives here anyway, by
// another route, is raised to the default rather than trusted. ClientShare
// has no such floor.
func Resolve(s Settings, c Ceiling) Effective {
	if c.Rate != 0 {
		c.Rate = max(c.Rate, Defaults.Rate)
	}
	if c.Burst != 0 {
		c.Burst = max(c.Burst, Defaults.Burst)
	}
	e := Effective{BusyAt: Defaults.BusyAt, Base: Defaults.Rule}
	if s.BusyAt != 0 {
		e.BusyAt = s.BusyAt
	}
	e.Base = overlay(e.Base, s.Rule)
	for _, p := range s.Paths {
		e.Paths = append(e.Paths, PathRule{Prefix: p.Prefix, Rule: clamp(overlay(e.Base, p.Rule), c)})
	}
	e.Base = clamp(e.Base, c)
	// Longest first so RuleFor can take the first match. Equal lengths are
	// ordered by prefix to keep the result deterministic.
	sort.SliceStable(e.Paths, func(i, j int) bool {
		a, b := e.Paths[i].Prefix, e.Paths[j].Prefix
		if len(a) != len(b) {
			return len(a) > len(b)
		}
		return a < b
	})
	return e
}

// overlay returns base with each non-zero field of over written on top.
func overlay(base, over Rule) Rule {
	if over.ClientShare != 0 {
		base.ClientShare = over.ClientShare
	}
	if over.Rate != 0 {
		base.Rate = over.Rate
	}
	if over.Burst != 0 {
		base.Burst = over.Burst
	}
	return base
}

func clamp(r Rule, c Ceiling) Rule {
	r.ClientShare = capAt(r.ClientShare, c.ClientShare)
	r.Rate = capAt(r.Rate, c.Rate)
	r.Burst = capAt(r.Burst, c.Burst)
	return r
}

func capAt(v, ceiling int) int {
	if ceiling != 0 && v > ceiling {
		return ceiling
	}
	return v
}

// RuleFor returns the rule for a request path: the path rule with the longest
// matching prefix, and that prefix, or the base rule and "". Validate refuses
// an empty prefix, so "" names only the base rule. Matching is a
// case-sensitive prefix test on the path as given.
func (e Effective) RuleFor(path string) (prefix string, r Rule) {
	for _, p := range e.Paths {
		if strings.HasPrefix(path, p.Prefix) {
			return p.Prefix, p.Rule
		}
	}
	return "", e.Base
}
