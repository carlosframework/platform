package hadeparture

import (
	"context"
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
