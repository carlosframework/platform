package hadeparture

import (
	"context"
	"strings"
	"time"
)

const (
	MaxBodyBytes      = 64 * 1024
	MaxInboxRows      = 1024
	InitializeTimeout = 5 * time.Second
	ReceiveTimeout    = 25 * time.Second
	LongPoll          = 20 * time.Second
)

type Scope struct{ CloudRegion, Placement, DataBucket, SecretsKeyFP string }
type Box struct {
	Ref, InstanceID, Account, RecordSHA256 string
	Scope                                  Scope
}
type BoxObservation struct {
	Box                             Box
	Known                           bool
	PlacementNull                   bool
	EdgesKey, EdgesETag, Generation string
	PublishedAt                     time.Time
	// ServedPools is the box's published served_pools, encoded by
	// EncodePools so the observation stays comparable. PoolsKnown is false
	// when the field is missing or malformed (DR-5: a possible server).
	ServedPools string
	PoolsKnown  bool
}

// EncodePools writes each pool as "|"+name, so the shared pool "" and an
// empty list stay distinct. Pool names never contain "|".
func EncodePools(pools []string) string {
	var b strings.Builder
	for _, p := range pools {
		b.WriteString("|")
		b.WriteString(p)
	}
	return b.String()
}

// Serves reports whether the observed box publishes pool among known
// served pools. Unknown evidence serves nothing here; callers treat
// !PoolsKnown as a possible server themselves.
func (o BoxObservation) Serves(pool string) bool {
	return o.PoolsKnown && strings.Contains(o.ServedPools+"|", "|"+pool+"|")
}

type Departure struct {
	ID                  string
	Box                 Box
	EdgesKey, EdgesETag string
	ObservedAt          time.Time
}
type DepartureView struct {
	Self     BoxObservation
	Peers    []BoxObservation
	Complete bool
}
type Message struct {
	ID, Receipt string
	Body        []byte
}
type Queue interface {
	Receive(context.Context, time.Duration) ([]Message, error)
	Delete(context.Context, string) error
}
type Lifecycle interface {
	Started() <-chan struct{}
	Done() <-chan struct{}
	Running() bool
	Stop(context.Context) error
}
