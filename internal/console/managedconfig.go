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

// COPY: validation errors in this file await controller copy review.
func validateManagedConfig(c managedConfig) error {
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
	var c managedConfig
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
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

// managedSnapshot is the admission/active-pass seam. Workers keep using their
// frozen reservations even when this refuses a new admission.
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
