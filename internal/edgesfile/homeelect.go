package edgesfile

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// The home election: which box's entry is THE home for a host when more
// than one box publishes it. The edge's home map (internal/edge homemap.go
// foldHomes) and the console's `carlos assets status` door both decide it
// here, so the status door names the box an edge dials (#396). The edge
// keeps its own decoder and its own fold, because the fold also merges
// classes; what it shares is name authority (ResolveNameAuthority) and who may take part
// for a given reader (Reader.Dial).
//
// The answer depends on the reader. An edge with region HA on, in a box's
// own region and network, can dial that box's private address; every other
// edge dials public addresses only. A box with only a private address is
// therefore a candidate for some edges and not for others, and the winner
// can differ between them. The console is no edge and has no reader of its
// own, so it elects for every kind of reader the files imply
// (ElectHomesForEveryReader) and treats a disagreement as unknown.

// DialPoint is the part of a box's file that says where it can be dialled:
// its public address, its private address and network (region HA spec 2
// §6), and the region and placement that decide which of the two a reader
// uses.
type DialPoint struct {
	EIP         string
	PrivateIP   string
	PrivateCIDR string
	Region      string
	Placement   string
}

// Reader is the edge an election is made for: its own box, whose entries
// it serves itself and never elects; its own file's dial point, which
// SelfKnown says was found; and its region HA switch, PrivateDial. The zero
// Reader is an edge with no own box, file or region HA: it dials public
// addresses only.
type Reader struct {
	Box         string
	Self        DialPoint
	SelfKnown   bool
	PrivateDial bool
}

// Dial is where r dials f's box (region HA spec 2 §6). With r's region HA
// on, a box that publishes the same AWS region and placement as r is
// dialled at its private address, so the dial stays inside the region's
// network, but only when that address passes PrivateAddress against the
// network r's own file publishes (census ruling region-ha-2a). The home's
// placement code is "", so two home boxes share a placement as two boxes
// of one named region do; a home box and a named one never do. Every other
// box, and every box with region HA off, is dialled at its public address.
// "" is nothing to dial, and a home entry of a box with nothing to dial
// takes no part in r's election.
func (r Reader) Dial(f DialPoint) string {
	if r.PrivateDial && r.SelfKnown && f.Region != "" &&
		f.Region == r.Self.Region && f.Placement == r.Self.Placement {
		if addr, _ := PrivateAddress(f.PrivateIP, []string{r.Self.PrivateCIDR}); addr != "" {
			return addr
		}
	}
	return f.EIP
}

// HomeClaim is one box's entry for a host as the election orders it.
type HomeClaim struct {
	// Dial: the entry is a dial target, a home-role entry of a box the
	// reader has an address for.
	Dial bool
	// Alias: an attached custom domain's entry (#287).
	Alias bool
	// Stamp is the claim's installation stamp, 0 when unstamped.
	Stamp int64
	// Incarnation and ServingSeq are the publishing row's lifetime pair
	// (self-serve moves plan 1, design §6.4), (0, 0) when the entry
	// publishes none; TargetHost is the host an alias is served by.
	// DialBeats orders two unstamped claims by them.
	Incarnation uint64
	ServingSeq  uint64
	TargetHost  string
}

// HomeBeats reports whether a later file's claim (in) takes the host from
// the one already held (prev). Claims are offered in sorted file-key order,
// so a duplicate claim resolves the same way on every reader. In order:
//
//   - only a dial target can take it, and any dial target beats none;
//   - the rest is DialBeats: a ROUTE beats an ALIAS whatever else is true
//     (#287); between two of the same kind, a stamped claim beats an
//     unstamped one and a higher stamp a lower one (region HA spec 1 HA4),
//     so a dead box's lingering file loses to its successor without any
//     liveness rule; between two unstamped claims, the higher lifetime pair
//     (two aliases only when they name the same target); otherwise the
//     earlier file keeps it.
func HomeBeats(in, prev HomeClaim) bool {
	if !in.Dial {
		return false
	}
	if !prev.Dial {
		return true
	}
	return DialBeats(in.order(), prev.order())
}

// order is c's facts for DialBeats.
func (c HomeClaim) order() DialOrder {
	return DialOrder{Alias: c.Alias, Stamp: c.Stamp, Incarnation: c.Incarnation, ServingSeq: c.ServingSeq, TargetHost: c.TargetHost}
}

// Elected is a host's winning home entry: the box that published it and
// its assets block, nil when the winner publishes none. The block is the
// winner's whole, never merged with a losing box's.
type Elected struct {
	Box    string
	Assets *HostAssets
}

// electedEntry is a host entry decoded with every field the edge's own
// decoder types (internal/edge homemap.go edgesHostView): the reader's Host
// plus the owner, the installation stamp, the lifetime pair and the target.
// An entry this does not decode is one the edge cannot decode either.
type electedEntry struct {
	Host
	Account     string `json:"account"`
	App         string `json:"app"`
	Stamp       int64  `json:"stamp"`
	Incarnation uint64 `json:"incarnation"`
	ServingSeq  uint64 `json:"serving_seq"`
	TargetHost  string `json:"target_host"`
	// Fleet is the entry's fleet mark (hub HA spec §3.3, ClaimEligible).
	Fleet bool `json:"fleet"`
}

// electFile is one file's entries, decoded once for every reader.
type electFile struct {
	AdmissionFields
	key   string
	box   string
	dial  DialPoint
	hosts map[string]electedEntry
	// fleetServing is the file's fleet_serving (FleetServing).
	fleetServing bool
}

// decodeForElection decodes every host entry of every file, in bucket-key
// order (PlacementView.Key, or Key(Box) for a view built by hand), as the
// edge's fold takes them. Any entry that does not decode is an error: the
// edge's decoder types the whole file, so one bad entry, under any role and
// on any box, costs the edge that whole file (it keeps the file's previous
// parse, or has none), and an election that skipped the entry instead
// would answer for a file the edge is not reading.
func decodeForElection(files []PlacementView) ([]electFile, error) {
	sorted := slices.Clone(files)
	key := func(f PlacementView) string {
		if f.Key != "" {
			return f.Key
		}
		return Key(f.Box)
	}
	slices.SortStableFunc(sorted, func(a, b PlacementView) int { return strings.Compare(key(a), key(b)) })
	out := make([]electFile, 0, len(sorted))
	for _, f := range sorted {
		ef := electFile{AdmissionFields: f.AdmissionFields, key: key(f), box: f.Box, dial: f.DialPoint(), hosts: make(map[string]electedEntry, len(f.Hosts)),
			fleetServing: FleetServing(f.FleetServing)}
		for host, raw := range f.Hosts {
			var in electedEntry
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, fmt.Errorf("edgesfile: %s: host %q: %w", ef.key, host, err)
			}
			ef.hosts[host] = in
		}
		out = append(out, ef)
	}
	return out, nil
}

// elect retains closed ownership while choosing each reader's dial target.
// A closed route can block a foreign alias without becoming a serving home.
func elect(files []electFile, r Reader) map[string]Elected {
	claims := map[string][]NameClaim{}
	entries := map[string]map[string]Elected{}
	for _, f := range files {
		if f.box == "" || f.box == r.Box {
			continue
		}
		addr := r.Dial(f.dial)
		if addr == "" && len(f.BoxRole) == 0 && len(f.Admitted) == 0 && len(f.Drained) == 0 {
			continue
		}
		for host, in := range f.hosts {
			if host == "" || in.Role != RoleHome {
				continue
			}
			c := NameClaim{Source: f.key, Name: host, Class: NameClassOf(in.Role, in.Alias), Account: in.Account, App: in.App,
				TargetHost: in.TargetHost, Stamp: in.Stamp, Incarnation: in.Incarnation, ServingSeq: in.ServingSeq,
				Eligible: f.ClaimEligible(in.Fleet, f.fleetServing, addr), Fleet: in.Fleet, Dial: addr, Box: f.box}
			claims[host] = append(claims[host], c)
			if entries[host] == nil {
				entries[host] = map[string]Elected{}
			}
			entries[host][f.key] = Elected{Box: f.box, Assets: in.Assets}
		}
	}
	out := map[string]Elected{}
	for host, cs := range claims {
		resolved := ResolveNameAuthority(host, nil, cs)
		if resolved.State == NameDialable {
			out[host] = entries[host][resolved.Serving.Source]
		}
	}
	return out
}

// ElectHomes is the election r makes over files read by ReadSnapshot:
// host -> the winning home entry. The error is a host entry that does not
// decode, which leaves nothing to say about any host (decodeForElection).
func ElectHomes(files []PlacementView, r Reader) (map[string]Elected, error) {
	decoded, err := decodeForElection(files)
	if err != nil {
		return nil, err
	}
	return elect(decoded, r), nil
}

// Readers is every kind of edge whose election the files can tell apart,
// for a caller that is no edge: one that dials public addresses only (an
// edge in another region, or with region HA off, or without its own file),
// and, for each region network a file publishes, an edge on that network
// with region HA on. The readers own no box, so none is left out of its own
// election; the box an instance is homed on serves it itself either way.
func Readers(files []PlacementView) []Reader {
	out := []Reader{{}}
	seen := map[DialPoint]bool{}
	for _, f := range files {
		if f.Region == "" {
			continue
		}
		net := DialPoint{Region: f.Region, Placement: f.Placement, PrivateCIDR: f.PrivateCIDR}
		if seen[net] {
			continue
		}
		seen[net] = true
		out = append(out, Reader{Self: net, SelfKnown: true, PrivateDial: true})
	}
	return out
}

// ElectHomesForEveryReader is the election as a caller that is no edge
// (the console) can report it: host -> the winning home entry when every
// reader in Readers elects the same box for it, and split[host] when two
// readers elect different boxes, or one elects a box and another none. A
// split host has no single home to report. The error is ElectHomes'.
func ElectHomesForEveryReader(files []PlacementView) (won map[string]Elected, split map[string]bool, err error) {
	decoded, err := decodeForElection(files)
	if err != nil {
		return nil, nil, err
	}
	readers := Readers(files)
	won = elect(decoded, readers[0])
	split = map[string]bool{}
	for _, r := range readers[1:] {
		other := elect(decoded, r)
		for host, e := range other {
			if w, ok := won[host]; !ok || w.Box != e.Box {
				split[host] = true
			}
		}
		for host := range won {
			if _, ok := other[host]; !ok {
				split[host] = true
			}
		}
	}
	for host := range split {
		delete(won, host)
	}
	return won, split, nil
}

// DialPoint is f's dial fields.
func (f PlacementView) DialPoint() DialPoint {
	return DialPoint{EIP: f.EIP, PrivateIP: f.PrivateIP, PrivateCIDR: f.PrivateCIDR, Region: f.Region, Placement: f.Placement}
}
