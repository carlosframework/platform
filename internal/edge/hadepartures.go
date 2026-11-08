package edge

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/hadeparture"
)

type DepartureView = hadeparture.DepartureView

func WithDepartureTick(tick func(context.Context, DepartureView)) RunOption {
	return func(e *Edge) { e.departureTick = tick }
}
func (m *homeMap) departureView() DepartureView {
	s := m.snapshot()
	v := DepartureView{Complete: s.read && s.departureComplete}
	keys := make([]string, 0, len(s.files))
	for key := range s.files {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		f := s.files[key]
		var gen string
		_ = json.Unmarshal(f.Generation, &gen)
		at, _ := time.Parse(time.RFC3339Nano, gen)
		o := hadeparture.BoxObservation{Box: hadeparture.Box{Ref: f.Box, Scope: hadeparture.Scope{CloudRegion: f.Region, Placement: f.Placement, DataBucket: f.DataBucket, SecretsKeyFP: f.SecretsKeyFP}}, Known: true, PlacementNull: f.placementNull, EdgesKey: key, EdgesETag: f.etag, Generation: gen, PublishedAt: at}
		pools, known := f.ServedPools.Pools()
		o.ServedPools, o.PoolsKnown = hadeparture.EncodePools(pools), known
		if f.Box == m.self {
			v.Self = o
		} else {
			v.Peers = append(v.Peers, o)
		}
	}
	return v
}
