package edgesfile

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/carlosframework/platform/internal/release"
)

// The fleet's box addresses (#328, spec §4.2): each box publishes every
// non-loopback address it holds as its file's addrs, and the console checks
// an egress grant against them (ReadAddrs) and reports allows that a box
// has since taken (ReadAddrsCached, which reads only changed files).

// AddrInventory is one read of every box's published addresses.
type AddrInventory struct {
	Boxes      map[string][]netip.Prefix // box -> published addrs (bare address = full-length prefix)
	Unreadable []string                  // keys that could not be read or parsed
	Missing    []string                  // boxes whose file has no addrs (absent or null: an older box, or a failed read)
}

// Holder names a box whose published addresses contain a, if any. An
// IPv4-mapped address is matched as IPv4 and a zone is ignored. With two
// holders the first by box name is answered.
func (inv AddrInventory) Holder(a netip.Addr) (box string, ok bool) {
	a = a.Unmap().WithZone("")
	boxes := make([]string, 0, len(inv.Boxes))
	for b := range inv.Boxes {
		boxes = append(boxes, b)
	}
	slices.Sort(boxes)
	for _, b := range boxes {
		for _, p := range inv.Boxes[b] {
			if p.Contains(a) {
				return b, true
			}
		}
	}
	return "", false
}

// addrEntry is what one file says: its box and addresses, its box lacking
// them, or nothing usable.
type addrEntry struct {
	box        string
	addrs      []netip.Prefix // nil when missing
	missing    bool
	unreadable bool
}

// parseAddrEntry reads one file's body. A file this package cannot parse,
// with no box, or with an entry that is not an address or a prefix is
// unreadable: its box's addresses are not known.
func parseAddrEntry(body []byte) addrEntry {
	f, err := Parse(body)
	if err != nil || f.Box == "" {
		return addrEntry{unreadable: true}
	}
	if f.Addrs == nil {
		return addrEntry{box: f.Box, missing: true}
	}
	out := make([]netip.Prefix, 0, len(f.Addrs))
	for _, s := range f.Addrs {
		p, err := parseAddr(s)
		if err != nil {
			return addrEntry{unreadable: true}
		}
		out = append(out, p)
	}
	return addrEntry{box: f.Box, addrs: out}
}

// parseAddr reads a bare address as its full-length prefix, or a prefix.
// An IPv4-mapped entry is held as IPv4, as Holder holds a query.
func parseAddr(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, err
		}
		if p.Addr().Is4In6() && p.Bits() >= 96 {
			p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
		}
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return netip.Prefix{}, fmt.Errorf("edgesfile: %q is not an address", s)
	}
	a = a.Unmap()
	return netip.PrefixFrom(a, a.BitLen()), nil
}

// edgesKey reports whether key is a box's file: directly under Prefix,
// ending .json (ReadSnapshot's rule).
func edgesKey(key string) bool {
	name, ok := strings.CutPrefix(key, Prefix)
	return ok && strings.HasSuffix(name, ".json") && !strings.Contains(name, "/")
}

// addrsBuilder folds entries, keyed by bucket key, into an inventory.
type addrsBuilder struct{ inv AddrInventory }

func newAddrsBuilder() *addrsBuilder {
	return &addrsBuilder{inv: AddrInventory{Boxes: map[string][]netip.Prefix{}}}
}

func (b *addrsBuilder) add(key string, e addrEntry) {
	switch {
	case e.unreadable:
		b.inv.Unreadable = append(b.inv.Unreadable, key)
	case e.missing:
		b.inv.Missing = append(b.inv.Missing, e.box)
	default:
		// A copy, never the cache's slice; empty stays non-nil.
		cur, ok := b.inv.Boxes[e.box]
		if !ok {
			cur = []netip.Prefix{}
		}
		b.inv.Boxes[e.box] = append(cur, e.addrs...)
	}
}

func (b *addrsBuilder) done() AddrInventory {
	slices.Sort(b.inv.Unreadable)
	slices.Sort(b.inv.Missing)
	b.inv.Missing = slices.Compact(b.inv.Missing)
	return b.inv
}

// ReadAddrs lists control/edges/ and reads every box's file: the grant
// check's read (one List and a Get per file, on a grant only). The error
// is the listing's; a file that cannot be read is in Unreadable.
func ReadAddrs(ctx context.Context, s release.Store) (AddrInventory, error) {
	keys, err := s.List(ctx, Prefix)
	if err != nil {
		return AddrInventory{}, err
	}
	b := newAddrsBuilder()
	for _, key := range keys {
		if !edgesKey(key) {
			continue
		}
		body, _, err := s.Get(ctx, key)
		if err != nil {
			b.add(key, addrEntry{unreadable: true})
			continue
		}
		b.add(key, parseAddrEntry(body))
	}
	return b.done(), nil
}

// AddrCache keeps each edges file's ETag and parsed addrs between reads.
// The zero value is empty and ready; one cache serves one store.
type AddrCache struct {
	mu      sync.Mutex
	entries map[string]cachedAddrs // by key
}

type cachedAddrs struct {
	etag  string
	entry addrEntry
}

// ReadAddrsCached is ReadAddrs for the report (Task 10, spec §3a): one
// ListETags of control/edges/, a Get only for a key that is new or whose ETag
// changed, cached entries dropped for keys no longer listed. A store that is
// not a release.ETagLister falls back to ReadAddrs, reading every file.
//
// A file whose Get fails is unreadable this time and is not cached, so the
// next read asks again; a file that was read but does not parse is cached
// under its ETag, since the same body parses the same way.
func ReadAddrsCached(ctx context.Context, s release.Store, c *AddrCache) (AddrInventory, error) {
	l, ok := s.(release.ETagLister)
	if !ok {
		return ReadAddrs(ctx, s)
	}
	listed, err := l.ListETags(ctx, Prefix)
	if errors.Is(err, errors.ErrUnsupported) {
		// A prefix wrapper over a store with no ETag listing.
		return ReadAddrs(ctx, s)
	}
	if err != nil {
		return AddrInventory{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	next := make(map[string]cachedAddrs, len(listed))
	b := newAddrsBuilder()
	for _, ke := range listed {
		if !edgesKey(ke.Key) {
			continue
		}
		if prev, ok := c.entries[ke.Key]; ok && ke.ETag != "" && prev.etag == ke.ETag {
			next[ke.Key] = prev
			b.add(ke.Key, prev.entry)
			continue
		}
		body, etag, err := s.Get(ctx, ke.Key)
		if err != nil {
			b.add(ke.Key, addrEntry{unreadable: true})
			continue
		}
		e := parseAddrEntry(body)
		// The body's own ETag, not the listing's: a write between the two
		// would otherwise file the newer body under the older version, and
		// the object returning to that version would never be read again.
		next[ke.Key] = cachedAddrs{etag: etag, entry: e}
		b.add(ke.Key, e)
	}
	c.entries = next
	return b.done(), nil
}
