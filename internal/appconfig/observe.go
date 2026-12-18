// Versions and digests: how a config layer and a single var are named for
// the console's receipts (#522). Both are computed from bytes this binary
// read, never from the store's etag, so two reads of unchanged bytes agree
// on every backend (a store is free to hand back a different etag for the
// same content, or none).
package appconfig

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/carlosframework/platform/internal/release"
)

// VersionNone is the version of a layer that has no object at all. It is
// distinct from every real version, including that of an existing empty
// manifest: "never configured" and "configured, then fully unset" are
// different states (see getIfExists).
const VersionNone = "none"

// Version names a layer by the bytes of its stored object. found==false is an
// absent object and gives VersionNone; found with zero bytes still hashes, so
// an existing-but-empty object never reads as absent. The "cv1:" prefix
// versions the scheme so a later change of hash cannot be mistaken for a
// content change.
func Version(raw []byte, found bool) string {
	if !found {
		return VersionNone
	}
	sum := sha256.Sum256(raw)
	return "cv1:" + hex.EncodeToString(sum[:])
}

// digestDomain separates var digests from every other SHA-256 this package
// computes, and is the "v1" in the scheme.
const digestDomain = "carlos.config.var.v1"

// Digest names one var's stored state: a hash over its four stored fields,
// NUL-separated so no field can bleed into its neighbour. For a secret the
// input is the envelope, which sealing randomises, so the digest says
// nothing about the plaintext and re-sealing the same plaintext reads as a
// change (accurately: somebody wrote it). For a plain var it includes the
// value, which whoever holds the digest can already read.
func Digest(v Var) string {
	h := sha256.New()
	fields := []string{digestDomain, v.Kind, v.Value, v.Envelope, v.SealedTo}
	// A var's further envelopes (SealedAlso) are part of what is stored,
	// and a region's box renders from one of them, so they are part of
	// the digest: each key's fingerprint and its envelope, in fingerprint
	// order. A var with none hashes exactly the five fields it always
	// did, so no digest computed before the field existed changes.
	for _, fp := range sortedKeys(v.SealedAlso) {
		fields = append(fields, fp, v.SealedAlso[fp])
	}
	for i, f := range fields {
		if i > 0 {
			h.Write([]byte{0})
		}
		h.Write([]byte(f))
	}
	return "vd1:" + hex.EncodeToString(h.Sum(nil))
}

// Digests is Digest over every var in m, keyed by var name. A nil manifest
// gives an empty, non-nil map so callers can range and encode it without a
// check.
func Digests(m *Manifest) map[string]string {
	out := map[string]string{}
	if m == nil {
		return out
	}
	for name, v := range m.Vars {
		out[name] = Digest(v)
	}
	return out
}

// Layer is one config bundle as read from the bucket: the manifest, whether
// an object existed, and the Version of the exact bytes the manifest was
// parsed from. Version and Manifest come from a single read so they cannot
// disagree.
type Layer struct {
	Version  string
	Found    bool
	Manifest *Manifest // empty but non-nil when the layer is absent
}

// LoadLayer reads key once and returns it with the version of those raw
// bytes. An absent object is a valid layer (VersionNone, an empty manifest),
// not an error. It refuses a newer-schema manifest exactly as
// getIfExistsAtETag does: unmarshalling has already dropped fields this
// binary does not know, so a version taken over them would describe a layer
// the caller cannot see.
func LoadLayer(ctx context.Context, s release.Store, key, app string) (Layer, error) {
	raw, _, err := s.Get(ctx, key)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Layer{
				Version:  VersionNone,
				Manifest: &Manifest{Schema: 1, App: app, Vars: map[string]Var{}},
			}, nil
		}
		return Layer{}, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Layer{}, fmt.Errorf("config %s: %w", key, err)
	}
	if m.Schema > MaxSchema {
		return Layer{}, fmt.Errorf("config %s: schema %d is newer than this binary understands — upgrade carlos", key, m.Schema)
	}
	return Layer{Version: Version(raw, true), Found: true, Manifest: &m}, nil
}

// BundleKey is the bucket key of a config bundle: the default bundle for
// envName "", the named environment otherwise.
func BundleKey(acct, app, envName string) string {
	if envName == "" {
		return Key(acct, app)
	}
	return EnvironmentKey(acct, app, envName)
}

// ErrVersionMismatch is a conditional write refused because the layer is not
// at the version the caller expected: either it already differed when read,
// or another writer moved it between that read and this write. Nothing was
// written either way. Unconditional writes never return it; they keep
// release.ErrCASConflict for a lost race, which is what their callers
// already answer.
var ErrVersionMismatch = errors.New("config: version mismatch")

// ErrConditionalCreateOwned refuses a conditional write that would create an
// owned environment. Creating one also mints the environment's platform
// credentials in further writes, which cannot share the one precondition;
// a team creates it unconditionally and writes conditionally afterwards.
var ErrConditionalCreateOwned = errors.New("config: a conditional write cannot create an owned environment")

// Receipt is what one apply did to one layer, told from the single read
// whose etag guarded the write: the versions either side of it, and the
// exact names it touched. Set is every name written; Unset is the names
// asked for that were present (and are gone, unless also set); UnsetAbsent
// is the names asked for that were not there. Digests covers Set only, so a
// caller can check what it sent. Lists are sorted and never nil, so they
// encode as [] rather than null.
//
// Changed compares versions, not intent: rewriting a var to the value it
// already holds still writes, but leaves the bytes and so the version as
// they were.
//
// Owned is whether the layer as written belongs to a team scope. An owned
// environment's merge never reads the default bundle, so a caller reporting
// the default's version alongside a write needs to know, and this is the
// one read that can say without a second one.
type Receipt struct {
	VersionBefore, VersionAfter string
	Changed                     bool
	Owned                       bool
	Set, Unset, UnsetAbsent     []string
	Digests                     map[string]string
}

// applyToManifest makes sets and unsets on m in memory and describes them,
// leaving the two versions for the caller, which alone holds the bytes. It
// is the one mutation both write paths share (applyAt and the owned
// environment's), so their receipts cannot drift apart. A manifest stored
// without a "vars" key arrives with a nil map; it is made here, before any
// write into it. A name repeated in unsets is reported once, as the old
// removed count only ever counted it once.
func applyToManifest(m *Manifest, sets map[string]Var, unsets []string) Receipt {
	if m.Vars == nil {
		m.Vars = map[string]Var{}
	}
	r := Receipt{Owned: m.OwnerScope != "", Set: []string{}, Unset: []string{}, UnsetAbsent: []string{}, Digests: map[string]string{}}
	seen := make(map[string]bool, len(unsets))
	for _, k := range unsets {
		if seen[k] {
			continue
		}
		seen[k] = true
		if _, ok := m.Vars[k]; ok {
			r.Unset = append(r.Unset, k)
			delete(m.Vars, k)
		} else {
			r.UnsetAbsent = append(r.UnsetAbsent, k)
		}
	}
	for k, v := range sets {
		m.Vars[k] = v
		r.Set = append(r.Set, k)
		r.Digests[k] = Digest(v)
	}
	sort.Strings(r.Set)
	sort.Strings(r.Unset)
	sort.Strings(r.UnsetAbsent)
	return r
}

// The layers an effective var can come from, as the console names them.
const (
	FromDefault     = "default"
	FromEnvironment = "environment"
	FromOverlay     = "overlay"
)

// EffectiveVar is one key of a route's merged config and where it came
// from: From is the layer whose value the route gets, Shadows the lower
// layers that also set the key, nearest first. Value is set only for a
// plain var from the default or environment layer; an overlay is written by
// the platform, and no owner read shows its plain values today, so the
// effective view does not start (spec §4.4). Shadows is never nil.
type EffectiveVar struct {
	Key, Kind, Digest, From, Value string
	Shadows                        []string
}

// HostLayers is one route's three stored layers, each with the version of
// the bytes it was read from, and the merge a box renders from them. For an
// owned environment Default is the zero Layer: the merge never consults it,
// so neither does anything describing the merge. Environment is the zero
// Layer for a route bound to no environment. Vars is sorted by key.
type HostLayers struct {
	EnvName                       string
	Owned                         bool
	Default, Environment, Overlay Layer
	Vars                          []EffectiveVar
}

// LoadHostLayers reads the layers a route resolves through and merges them
// with the box's own rules (mergeEnvironment, applyInstanceOverlay), so the
// view cannot drift from what a box renders; TestLoadHostLayersMatchesBoxMerge
// holds the two together. It refuses what LoadMergedHostVersions refuses,
// a bound environment that was never created included: the box renders
// nothing for that route, and a view that showed a merge would be a merge
// no process runs with.
//
// Each layer is read with LoadLayer, one Get per layer, so a layer's
// version and the vars it contributes come from the same bytes. The reads
// are not a snapshot across layers; nor are the box's.
func LoadHostLayers(ctx context.Context, s release.Store, acct, app, envName, host string) (*HostLayers, error) {
	if !release.ValidAccount(acct) {
		return nil, fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return nil, fmt.Errorf("config: invalid app %q", app)
	}
	if !ValidInstanceHost(host) {
		return nil, fmt.Errorf("config: invalid instance host %q", host)
	}
	if envName != "" && !ValidEnvironmentName(envName) {
		return nil, fmt.Errorf("config: invalid environment name %q", envName)
	}
	def, err := LoadLayer(ctx, s, Key(acct, app), app)
	if err != nil {
		return nil, err
	}
	var env Layer
	if envName != "" {
		if env, err = LoadLayer(ctx, s, EnvironmentKey(acct, app, envName), app); err != nil {
			return nil, err
		}
	}
	overlay, err := LoadLayer(ctx, s, InstanceConfigKey(acct, app, host), app)
	if err != nil {
		return nil, err
	}
	base, err := mergeEnvironment(acct, app, envName, def.Manifest, def.Found, env.Manifest, env.Found)
	if err != nil {
		return nil, err
	}
	// The box lays an overlay on only when one exists (LoadMergedHostVersions'
	// !found path), and applyInstanceOverlay returns base untouched for nil.
	var inst *Manifest
	if overlay.Found {
		inst = overlay.Manifest
	}
	merged := applyInstanceOverlay(app, base, inst)

	hl := &HostLayers{EnvName: envName, Owned: env.Found && env.Manifest.Owned(), Environment: env, Overlay: overlay}
	if !hl.Owned {
		hl.Default = def
	}
	// Highest layer first; a layer that is absent, unbound or (for an owned
	// environment) not part of the merge is left out, so it can be neither
	// a source nor shadowed. Indexing a nil Vars map is safe and reads as
	// "not set", which covers a stored object with no "vars" key.
	type source struct {
		name string
		m    *Manifest
	}
	var order []source
	if overlay.Found {
		order = append(order, source{FromOverlay, overlay.Manifest})
	}
	if envName != "" {
		order = append(order, source{FromEnvironment, env.Manifest})
	}
	if !hl.Owned && def.Found {
		order = append(order, source{FromDefault, def.Manifest})
	}
	keys := make([]string, 0, len(merged.Vars))
	for k := range merged.Vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	hl.Vars = make([]EffectiveVar, 0, len(keys))
	for _, k := range keys {
		v := merged.Vars[k]
		ev := EffectiveVar{Key: k, Kind: v.Kind, Digest: Digest(v), Shadows: []string{}}
		for _, src := range order {
			if _, ok := src.m.Vars[k]; !ok {
				continue
			}
			if ev.From == "" {
				ev.From = src.name
			} else {
				ev.Shadows = append(ev.Shadows, src.name)
			}
		}
		if v.Kind == "env" && ev.From != FromOverlay {
			ev.Value = v.Value
		}
		hl.Vars = append(hl.Vars, ev)
	}
	return hl, nil
}
