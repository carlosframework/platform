package provision

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"
)

type DepartureHost struct {
	Account, App, Host, Kind, Placement, Pool, Lifetime, Revision string
	HA                                                            bool
	SidecarPlacement                                              string
}
type InventorySnapshot struct {
	Generation                         string
	Records                            []DepartureHost
	Complete                           bool
	WalkStartedAt, SourceReadStartedAt time.Time
}

func (s InventorySnapshot) FreshAfter(at time.Time) bool {
	return s.Complete && s.WalkStartedAt.After(at) && s.SourceReadStartedAt.After(at)
}

type DepartureInventory struct {
	mu       sync.Mutex
	snapshot InventorySnapshot
	serial   uint64
}
type DeparturePass struct {
	inventory      *DepartureInventory
	serial         uint64
	families       map[string][]DepartureHost
	complete       map[string]bool
	sourceComplete bool
	snapshot       InventorySnapshot
}

func (i *DepartureInventory) Snapshot() InventorySnapshot {
	i.mu.Lock()
	defer i.mu.Unlock()
	s := i.snapshot
	s.Records = slices.Clone(s.Records)
	return s
}
func (i *DepartureInventory) Begin(generation string, walk, source time.Time, complete bool) *DeparturePass {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.serial++
	return &DeparturePass{inventory: i, serial: i.serial, families: map[string][]DepartureHost{}, complete: map[string]bool{}, sourceComplete: complete, snapshot: InventorySnapshot{Generation: generation, WalkStartedAt: walk, SourceReadStartedAt: source}}

}
func (p *DeparturePass) family(kind string, hosts []DepartureHost, complete bool) {
	if p == nil {
		return
	}
	i := p.inventory
	i.mu.Lock()
	defer i.mu.Unlock()
	if p.serial != i.serial {
		return
	}
	p.families[kind] = slices.Clone(hosts)
	p.complete[kind] = complete
	if len(p.families) != 2 {
		return
	}
	all := append(slices.Clone(p.families["instance"]), p.families["sidecar"]...)
	good := p.sourceComplete && p.complete["instance"] && p.complete["sidecar"]
	seen := map[string]bool{}
	for _, h := range all {
		if seen[h.Host] {
			good = false
		}
		seen[h.Host] = true
	}
	if !good {
		for _, h := range i.snapshot.Records {
			if !seen[h.Host] {
				all = append(all, h)
			}
		}
	}
	slices.SortFunc(all, func(a, b DepartureHost) int {
		if a.Host < b.Host {
			return -1
		}
		if a.Host > b.Host {
			return 1
		}
		return 0
	})
	i.snapshot = p.snapshot
	i.snapshot.Records = all
	i.snapshot.Complete = good
}
func departureInstance(rec Record, raw []byte) (DepartureHost, bool) {
	life, err := LifetimeEntryOf(rec)
	return DepartureHost{Account: rec.Account, App: rec.App, Host: rec.Host, Kind: rec.KindOrDefault(), Placement: rec.Region, Pool: rec.Pool, Lifetime: life.ID, Revision: fmt.Sprintf("%x", sha256.Sum256(raw)), HA: rec.HA}, err == nil && !departureNullRegion(raw)
}
func departureSidecar(rec SidecarRecord, raw []byte) (DepartureHost, bool) {
	life, err := SidecarLifetimeEntryOf(rec)
	return DepartureHost{Account: rec.Account, App: rec.App, Host: rec.Host, Kind: SidecarKind, Placement: rec.Region, Pool: rec.Pool, Lifetime: life.ID, HA: rec.HA, Revision: fmt.Sprintf("%x", sha256.Sum256(raw))}, err == nil && !departureNullRegion(raw)
}
func departureNullRegion(raw []byte) bool {
	var o map[string]json.RawMessage
	if json.Unmarshal(raw, &o) != nil {
		return true
	}
	return bytes.Equal(bytes.TrimSpace(o["region"]), []byte("null"))
}
