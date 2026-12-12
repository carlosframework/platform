// Package apppolicy is the operator's policy for one app (spec §3): the
// private addresses its instances may reach (#328) and the sizes they run
// at (#329). There is one object per app, at Key(sqid, app), separate from
// instances.json and the instance records so that a member's door or an
// older console's read-modify-write can never erase it.
//
// Only the console writes it, through its policy door and its re-sign loop,
// under the policy writer lease, compare-and-swap on the object's ETag. The
// agent verifies it (signed.go) before it converges anything from it. Root
// reads none of it in this build (ruling 9).
package apppolicy

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/egressaddr"
	"github.com/carlosframework/platform/internal/release"
)

// Prefix is where every app's policy lives in the deployment bucket.
const Prefix = release.AppPolicyPrefix

// sizeNames is cgroup.Sizes' names, in table order: the size names a policy
// may carry. The list is this package's own so that apppolicy does not
// import internal/cgroup, whose tests reach apppolicy through hostbox and
// provision (an import cycle in test). TestSizeNamesAreCgroupSizes holds the
// two equal.
var sizeNames = []string{"small", "standard", "large", "xlarge", "4g", "6g", "8g", "12g", "16g", "24g", "32g", "48g", "96g", "192g"}

// validSize is whether name is one of sizeNames, matched exactly.
func validSize(name string) bool {
	for _, n := range sizeNames {
		if n == name {
			return true
		}
	}
	return false
}

// fleetSizeNames is the sizes a process may run at (process_sizes, #1743):
// sizeNames after the four shared sizes, cgroup's fleet sizes.
// TestFleetSizeNamesAreCgroupFleetSizes holds them to cgroup.FleetSize.
func fleetSizeNames() []string { return sizeNames[4:] }

// validFleetSize is whether name is one of fleetSizeNames, matched exactly.
func validFleetSize(name string) bool {
	return slices.Contains(fleetSizeNames(), name)
}

// Key is one app's policy object.
func Key(sqid, app string) string { return release.AppPolicyKey(sqid, app) }

// Policy is one app's signed operator policy. Account and App bind the
// record to its key; Revision only increases; SignedAt starts its Lifetime.
type Policy struct {
	EgressMode  string           `json:"egress_mode,omitempty"`
	Demo        *demo.Descriptor `json:"demo,omitempty"`
	V           int              `json:"v"`
	Account     string           `json:"account"`
	App         string           `json:"app"`
	Revision    uint64           `json:"revision"`
	SignedAt    time.Time        `json:"signed_at"`
	AppID       string           `json:"app_id,omitempty"`
	EgressAllow []string         `json:"egress_allow,omitempty"`
	// EgressNames is the DNS names the app may reach (#1732), in
	// egressaddr.ParseName's form, sorted. The agent resolves them on the
	// box. Additive: an older box decodes the field away and keeps its
	// address entries, where a name inside EgressAllow would fail its
	// Validate and close the whole policy.
	EgressNames []string                `json:"egress_names,omitempty"`
	DefaultSize string                  `json:"default_size,omitempty"`
	Sizes       map[string]SizeOverride `json:"sizes,omitempty"`
	// ProcessSizes is each capped worker's fleet size, keyed by worker
	// name (spec §6.2, #1743). Additive: nil is today's bytes, and an
	// older box decodes the field away.
	ProcessSizes map[string]string `json:"process_sizes,omitempty"`
}

// SizeOverride is one host's size, bound to the instance it was set on by
// that instance record's CreatedAt, so a host name reused after a delete
// does not inherit it.
type SizeOverride struct {
	Size      string    `json:"size"`
	CreatedAt time.Time `json:"created_at"`
}

// Validate checks the policy's shape: the version, known size names, host
// keys, and an egress allow already in its stored form (each entry a single
// address or a prefix in egressaddr.EntryString's text, one
// egressaddr.AllowedPrefix accepts, strictly ascending in
// egressaddr.ComparePrefix's order, at most egressaddr.MaxAllow). It does
// not look at the signing fields. A box whose Validate predates prefixes
// refuses a policy holding one (#1357), and its reader then fails closed.
// Each process size (#1743) names a valid worker (release.ValidWorkerName,
// so never web, release or console) and a fleet size, at most
// release.MaxWorkers of them; a demo policy carries none.
func (p Policy) Validate() error {
	if p.Demo != nil || p.EgressMode != "" {
		if p.Demo == nil || p.EgressMode != "deny-all" || p.DefaultSize != "small" || len(p.EgressAllow) != 0 || len(p.EgressNames) != 0 || len(p.Sizes) != 0 || len(p.ProcessSizes) != 0 {
			return demo.ErrPolicy
		}
		if err := demo.ValidateBinding(*p.Demo, p.Account, p.App, p.Demo.Host, p.Demo.Lifetime, "demo"); err != nil {
			return err
		}
	}

	if p.V != 1 {
		return fmt.Errorf("%w: version %d", ErrInvalid, p.V)
	}
	if p.DefaultSize != "" {
		if !validSize(p.DefaultSize) {
			return fmt.Errorf("%w: default size %q", ErrInvalid, p.DefaultSize)
		}
	}
	for host, o := range p.Sizes {
		if !controlname.ValidHostShape(host) || strings.ToLower(host) != host {
			return fmt.Errorf("%w: size host %q", ErrInvalid, host)
		}
		if !validSize(o.Size) {
			return fmt.Errorf("%w: size %q for %s", ErrInvalid, o.Size, host)
		}
		if o.CreatedAt.IsZero() {
			return fmt.Errorf("%w: size for %s has no created_at", ErrInvalid, host)
		}
	}
	if len(p.ProcessSizes) > release.MaxWorkers {
		return fmt.Errorf("%w: %d process sizes, at most %d", ErrInvalid, len(p.ProcessSizes), release.MaxWorkers) // PZ-R42
	}
	for worker, size := range p.ProcessSizes {
		if !release.ValidWorkerName(worker) {
			return fmt.Errorf("%w: process size for %q", ErrInvalid, worker) // PZ-R43
		}
		if !validFleetSize(size) {
			return fmt.Errorf("%w: process size %q for %s", ErrInvalid, size, worker) // PZ-R44
		}
	}
	if len(p.EgressAllow) > egressaddr.MaxAllow {
		return fmt.Errorf("%w: %d egress allows, at most %d", ErrInvalid, len(p.EgressAllow), egressaddr.MaxAllow)
	}
	var prev netip.Prefix
	for i, e := range p.EgressAllow {
		a, err := egressaddr.ParseEntry(e)
		if err != nil || egressaddr.EntryString(a) != e {
			return fmt.Errorf("%w: egress allow %q", ErrInvalid, e)
		}
		if err := egressaddr.AllowedPrefix(a); err != nil {
			return fmt.Errorf("%w: egress allow %v", ErrInvalid, err)
		}
		if i > 0 && egressaddr.ComparePrefix(prev, a) >= 0 {
			return fmt.Errorf("%w: egress allow %q out of order", ErrInvalid, e)
		}
		prev = a
	}
	if total := len(p.EgressAllow) + len(p.EgressNames); total > egressaddr.MaxAllow {
		return fmt.Errorf("%w: %d egress entries, at most %d", ErrInvalid, total, egressaddr.MaxAllow)
	}
	for i, n := range p.EgressNames {
		if !egressaddr.ValidStoredName(n) {
			return fmt.Errorf("%w: egress name %q", ErrInvalid, n)
		}
		if i > 0 && p.EgressNames[i-1] >= n {
			return fmt.Errorf("%w: egress name %q out of order", ErrInvalid, n)
		}
	}
	return nil
}

// SizeFor is the size host runs at: its override if that was set on the
// instance created at createdAt, else the app's default, else "" (the
// build's tier). Nil-safe: no policy is no size.
func (p *Policy) SizeFor(host string, createdAt time.Time) string {
	if p == nil {
		return ""
	}
	if o, ok := p.Sizes[host]; ok && o.CreatedAt.Equal(createdAt) {
		return o.Size
	}
	return p.DefaultSize
}

// EgressColumn is the allow as the registry stores it, space-separated:
// the addresses and prefixes, then one token per name (#1732) holding no
// addresses yet (egressaddr.NameToken). The agent's reconcile keeps the
// addresses a row's tokens already hold (egressaddr.MergeNameAddrs), and
// its names loop fills them in. Nil-safe: no policy is no allow.
func (p *Policy) EgressColumn() string {
	if p == nil {
		return ""
	}
	out := slices.Clone(p.EgressAllow)
	for _, n := range p.EgressNames {
		out = append(out, egressaddr.NameToken(n, nil))
	}
	return strings.Join(out, " ")
}

// ProcessSizesColumn is ProcessSizes as the registry stores it
// (registry.Route.ProcessSizes): name=size pairs sorted by name and joined
// by ",", or "" for none. Nil-safe: no policy is no process sizes.
func (p *Policy) ProcessSizesColumn() string {
	if p == nil || len(p.ProcessSizes) == 0 {
		return ""
	}
	pairs := make([]string, 0, len(p.ProcessSizes))
	for _, worker := range slices.Sorted(maps.Keys(p.ProcessSizes)) {
		pairs = append(pairs, worker+"="+p.ProcessSizes[worker])
	}
	return strings.Join(pairs, ",")
}

// Get is every box-side reader's read of an app's policy. An absent object
// is an error matching os.ErrNotExist with no ETag; any other store error
// passes through wrapped (release.ErrRefused stays matchable). An object
// that does not verify for this key, or has expired, is refused with its
// ETag, so the caller can tell when it changes.
func Get(ctx context.Context, s release.Store, pub ed25519.PublicKey, sqid, app string, now time.Time) (*Policy, string, error) {
	body, etag, err := s.Get(ctx, Key(sqid, app))
	if err != nil {
		return nil, "", fmt.Errorf("apppolicy: get %s/%s: %w", sqid, app, err)
	}
	p, err := VerifyKey(pub, body, now, sqid, app)
	if err != nil {
		return nil, etag, err
	}
	return &p, etag, nil
}

// GetForUpdate is the console's read for its policy door and re-sign loop:
// Get without the expiry, so an operator's policy outlives a console that
// was down past Lifetime and is re-signed when it returns. The stored bytes
// and ETag come back beside the policy, and also with ErrUnverifiable.
func GetForUpdate(ctx context.Context, s release.Store, pub ed25519.PublicKey, sqid, app string) (*Policy, []byte, string, error) {
	body, etag, err := s.Get(ctx, Key(sqid, app))
	if err != nil {
		return nil, nil, "", fmt.Errorf("apppolicy: get %s/%s: %w", sqid, app, err)
	}
	p, err := OpenKey(pub, body, sqid, app)
	if err != nil {
		return nil, body, etag, err
	}
	return &p, body, etag, nil
}

// PutIfMatch signs p and writes it at its key, compare-and-swap on etag.
func PutIfMatch(ctx context.Context, s release.Store, priv ed25519.PrivateKey, p Policy, etag string) error {
	_, err := PutIfMatchETag(ctx, s, priv, p, etag)
	return err
}

// PutIfMatchETag signs p and writes it at Key(p.Account, p.App), returning
// the new ETag. etag "" is create-only; a lost race is
// release.ErrCASConflict. The caller chooses Revision and SignedAt. A
// policy Sign refuses is ErrInvalid and nothing is written.
func PutIfMatchETag(ctx context.Context, s release.Store, priv ed25519.PrivateKey, p Policy, etag string) (string, error) {
	wire, err := Sign(priv, p)
	if err != nil {
		return "", err
	}
	return PutWire(ctx, s, p.Account, p.App, wire, etag)
}

// PutWire writes bytes the console has already signed and recorded,
// compare-and-swap on etag.
func PutWire(ctx context.Context, s release.Store, sqid, app string, wire []byte, etag string) (string, error) {
	newETag, err := s.Put(ctx, Key(sqid, app), wire, etag)
	if err != nil {
		return "", fmt.Errorf("apppolicy: put %s/%s: %w", sqid, app, err)
	}
	return newETag, nil
}

// Delete removes an app's policy. Deleting an absent policy is not an error.
func Delete(ctx context.Context, s release.Store, sqid, app string) error {
	if err := s.Delete(ctx, Key(sqid, app)); err != nil {
		return fmt.Errorf("apppolicy: delete %s/%s: %w", sqid, app, err)
	}
	return nil
}

// Present is every key listed under Prefix, as listed: one LIST. Callers
// check each key's shape.
func Present(ctx context.Context, s release.Store) (map[string]bool, error) {
	keys, err := s.List(ctx, Prefix)
	if err != nil {
		return nil, fmt.Errorf("apppolicy: list: %w", err)
	}
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		out[k] = true
	}
	return out, nil
}

// ListETags is every policy's ETag in one listing, keyed "<sqid>/<app>".
// A key under Prefix that is not exactly Key(sqid, app) for a valid account
// and app is skipped. A store that cannot list ETags returns an error
// wrapping errors.ErrUnsupported.
func ListETags(ctx context.Context, s release.Store) (map[string]string, error) {
	l, ok := s.(release.ETagLister)
	if !ok {
		return nil, fmt.Errorf("apppolicy: list etags: %w", errors.ErrUnsupported)
	}
	got, err := l.ListETags(ctx, Prefix)
	if err != nil {
		return nil, fmt.Errorf("apppolicy: list etags: %w", err)
	}
	out := make(map[string]string, len(got))
	for _, ke := range got {
		if sqid, app, ok := parseKey(ke.Key); ok {
			out[sqid+"/"+app] = ke.ETag
		}
	}
	return out, nil
}

// parseKey is the inverse of Key for a valid account and app.
func parseKey(key string) (sqid, app string, ok bool) {
	rest, ok := strings.CutPrefix(key, Prefix)
	if !ok {
		return "", "", false
	}
	sqid, file, ok := strings.Cut(rest, "/")
	if !ok {
		return "", "", false
	}
	app, ok = strings.CutSuffix(file, ".json")
	if !ok || !release.ValidAccount(sqid) || !release.ValidApp(app) {
		return "", "", false
	}
	return sqid, app, true
}
