package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/release"
)

const managedConfigKey = release.ManagedFleetsConfigKey

type managedConfig = release.ManagedFleetsConfig
type managedRegion = release.ManagedFleetRegion

type managedResolved struct {
	Generation   uint64
	Region, Size string
	Launch       compute.LaunchSpec
}
type managedConfigSnapshot struct {
	Config     managedConfig
	Generation uint64
}

// Reads and local writes share this lock. An old read cannot complete after
// a newer write, and concurrent readers perform one GET per generation.
type managedConfigState struct {
	mu       sync.Mutex
	watch    scopeGens // installed before serving requests or starting workers
	snapshot managedConfigSnapshot
	read     bool
	err      error
}

var managedARMType = regexp.MustCompile(`^([a-z]+[0-9]+(?:g|gd|gn|gen))\.(nano|micro|small|medium|large|xlarge|(?:2|4|8|12|16|24|32|48|64|96|112)xlarge|metal)$`)
var managedARMFamilies = map[string]bool{
	"t4g": true,
	"m6g": true, "m6gd": true, "m7g": true, "m7gd": true, "m8g": true,
	"c6g": true, "c6gd": true, "c6gn": true, "c7g": true, "c7gd": true, "c7gn": true, "c8g": true,
	"r6g": true, "r6gd": true, "r7g": true, "r7gd": true, "r8g": true,
	"x2gd": true, "im4gn": true, "is4gen": true, "i4g": true,
}

const managedAccountDenied = "this account cannot create managed fleets or add boxes. existing boxes keep running. ask a system operator for access"

func (snap managedConfigSnapshot) allowsAccount(sqid string) bool {
	ids := snap.Config.AllowAccounts
	return ids == nil || slices.Contains(ids, sqid)
}

// COPY: validation errors in this file await controller copy review.
func validateManagedConfig(c managedConfig) error {
	seen := make(map[string]bool, len(c.AllowAccounts))
	for _, id := range c.AllowAccounts {
		if !release.ValidAccount(id) || seen[id] {
			return errors.New("list each account ID once in allow_accounts")
		}
		seen[id] = true
	}
	if c.Ceiling < 0 || c.AccountLimit < 0 {
		return errors.New("managed fleet limits cannot be negative")
	}
	if c.Enabled && len(c.Regions) == 0 {
		return errors.New("configure at least one region before enabling managed fleets")
	}
	for name, r := range c.Regions {
		if strings.TrimSpace(name) == "" || strings.TrimSpace(r.Image) == "" || r.RootGB <= 0 || len(r.Subnets) == 0 || len(r.SecurityGroups) == 0 || len(r.Sizes) == 0 {
			return fmt.Errorf("managed region %q needs an image, subnets, security groups, sizes and root_gb greater than zero", name)
		}
		for _, v := range append(append([]string(nil), r.Subnets...), r.SecurityGroups...) {
			if strings.TrimSpace(v) == "" {
				return fmt.Errorf("managed region %q has an empty subnet or security group", name)
			}
		}
		for size, typ := range r.Sizes {
			m := managedARMType.FindStringSubmatch(typ)
			if strings.TrimSpace(size) == "" || m == nil || !managedARMFamilies[m[1]] {
				return fmt.Errorf("managed size %q must map to an approved ARM instance type", size)
			}
		}
	}
	return nil
}
func decodeManagedConfig(b []byte) (managedConfig, error) {
	return decodeManagedSettings(b, false)
}

// Only the operator's input may contain the display names returned by show.
// They never enter storage or influence account selection.
func decodeManagedSettings(b []byte, fromOperator bool) (managedConfig, error) {
	var c managedConfig
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	var target any = &c
	if fromOperator {
		target = &managedSettingsView{managedConfig: &c}
	}
	if err := d.Decode(target); err != nil {
		return c, err
	}
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		return c, errors.New("managed fleet settings must be a JSON object")
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return c, errors.New("managed fleet settings must contain exactly one JSON object")
	}
	return c, validateManagedConfig(c)
}
func cloneManagedConfig(c managedConfig) managedConfig {
	out := c
	out.AllowAccounts = slices.Clone(c.AllowAccounts)
	out.Regions = make(map[string]managedRegion, len(c.Regions))
	for k, r := range c.Regions {
		r.Subnets = append([]string(nil), r.Subnets...)
		r.SecurityGroups = append([]string(nil), r.SecurityGroups...)
		sizes := make(map[string]string, len(r.Sizes))
		for k, v := range r.Sizes {
			sizes[k] = v
		}
		r.Sizes = sizes
		out.Regions[k] = r
	}
	return out
}

// SetManagedConfigWatch loads once at startup, without polling the shared
// watch. Admission still requires a usable observation from that watch.
func (s *Server) SetManagedConfigWatch(ctx context.Context, w *release.ChangeWatch) error {
	if w != nil {
		s.managed.watch = w
	}
	var gen uint64
	if w != nil {
		gen, _ = w.Gen(managedConfigKey)
	}
	return s.refreshManagedConfig(ctx, gen)
}
func (s *Server) refreshManagedConfig(ctx context.Context, generation uint64) error {
	st := &s.managed
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.read && generation <= st.snapshot.Generation {
		return st.err
	}
	return s.readManagedConfigLocked(ctx, generation)
}
func (s *Server) readManagedConfigLocked(ctx context.Context, generation uint64) error {
	st := &s.managed
	for {
		if st.watch != nil {
			if observed, ok := st.watch.Gen(managedConfigKey); ok && observed > generation {
				generation = observed
			}
		}
		st.read = true
		st.snapshot = managedConfigSnapshot{Generation: generation}
		if s.cfg.Releases == nil {
			st.err = errors.New("managed configuration store is unavailable")
			return st.err
		}
		b, _, err := s.cfg.Releases.Get(ctx, managedConfigKey)
		var c managedConfig
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		} else if err == nil {
			c, err = decodeManagedConfig(b)
		}
		// A generation observed during this GET supersedes its result. Do not
		// publish the old completion, even when it failed.
		if st.watch != nil && ctx.Err() == nil {
			if observed, ok := st.watch.Gen(managedConfigKey); ok && observed > generation {
				generation = observed
				continue
			}
		}
		st.err = err
		if err == nil {
			st.snapshot.Config = cloneManagedConfig(c)
		}
		return err
	}
}

// managedAccountRetired reports whether the account is deleted, here or in
// the bucket. The bucket's tombstone is written first and decides: this
// console's row can lag it, after a deletion whose SQL failed or a database
// restored from before the deletion. It is asked once for each reservation,
// preparation and launch, never on a timer, and an unreadable answer is an
// error. Nothing that looks for, removes or cleans up a box asks it.
func (s *Server) managedAccountRetired(ctx context.Context, account string) (bool, error) {
	deleted, err := s.store.managedAccountDeleted(ctx, account)
	if err != nil || deleted || s.cfg.Releases == nil {
		return deleted, err
	}
	b, _, err := s.cfg.Releases.Get(ctx, AccountManifestKey(account))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var m accountManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return false, fmt.Errorf("account manifest %s: %w", account, err)
	}
	if m.ID <= 0 || m.Sqid != account {
		return false, fmt.Errorf("account manifest %s does not name that account", account)
	}
	return m.Deleted(), nil
}

// Only account permission is live for a frozen launch. A worker recovering
// without a usable change watch can still check the settings object directly.
// Never grant a new reservation this way.
func (s *Server) managedLaunchAllowed(ctx context.Context, account string) (bool, error) {
	if retired, err := s.managedAccountRetired(ctx, account); err != nil || retired {
		return false, err
	}
	snap, err := s.managedSnapshot(ctx)
	if err != nil {
		if s.cfg.Releases == nil {
			return false, err
		}
		b, _, err := s.cfg.Releases.Get(ctx, managedConfigKey)
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		snap.Config, err = decodeManagedConfig(b)
		if err != nil {
			return false, err
		}
	}
	return snap.allowsAccount(account), nil
}

// managedSnapshot is the admission/active-pass seam.
func (s *Server) managedSnapshot(ctx context.Context) (managedConfigSnapshot, error) {
	st := &s.managed
	for {
		if err := ctx.Err(); err != nil {
			return managedConfigSnapshot{}, err
		}
		if st.watch == nil {
			return managedConfigSnapshot{}, errors.New("managed fleets need change-index support")
		}
		gen, ok := st.watch.Gen(managedConfigKey)
		if !ok {
			return managedConfigSnapshot{}, errors.New("managed fleet change index is unavailable")
		}
		if err := s.refreshManagedConfig(ctx, gen); err != nil {
			return managedConfigSnapshot{}, err
		}
		st.mu.Lock()
		latest, usable := st.watch.Gen(managedConfigKey)
		if !usable {
			st.mu.Unlock()
			return managedConfigSnapshot{}, errors.New("managed fleet change index is unavailable")
		}
		if latest < st.snapshot.Generation {
			st.mu.Unlock()
			return managedConfigSnapshot{}, errors.New("managed fleet change index moved backwards")
		}
		if latest != st.snapshot.Generation {
			st.mu.Unlock()
			continue
		}
		if st.err != nil {
			err := st.err
			st.mu.Unlock()
			return managedConfigSnapshot{}, err
		}
		snap := managedConfigSnapshot{Config: cloneManagedConfig(st.snapshot.Config), Generation: st.snapshot.Generation}
		st.mu.Unlock()
		if snap.Config.AccountLimit == 0 {
			snap.Config.AccountLimit = snap.Config.Ceiling
		}
		return snap, nil
	}
}
func resolveManagedConfig(snapshot managedConfigSnapshot, region, size string, boxNumber int) (managedResolved, error) {
	c := snapshot.Config
	if err := validateManagedConfig(c); err != nil {
		return managedResolved{}, err
	}
	if !c.Enabled {
		return managedResolved{}, errors.New("managed fleets are disabled")
	}
	r, ok := c.Regions[region]
	if !ok {
		return managedResolved{}, errors.New("managed fleet region is unavailable")
	}
	typ, ok := r.Sizes[size]
	if !ok || boxNumber < 0 {
		return managedResolved{}, errors.New("managed fleet size or box count is invalid")
	}
	return managedResolved{Generation: snapshot.Generation, Region: region, Size: size, Launch: compute.LaunchSpec{Region: region, InstanceType: typ, Image: r.Image, Subnet: r.Subnets[boxNumber%len(r.Subnets)], SecurityGroups: append([]string(nil), r.SecurityGroups...), RootGB: r.RootGB}}, nil
}
