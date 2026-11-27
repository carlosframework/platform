package demobuild

import (
	"context"
	"sync"
)

// outputTransfer admits one finished build's output into root's memory at a
// time (F3). An output is up to BinaryMaxBytes raw and about 4/3 of that
// again once instance-control JSON-encodes it, so four slots finishing
// together would hold four of each. The turn is taken before the output is
// read and given back after its response is written; other finished builds
// wait for it within their own deadline.
var outputTransfer = make(chan struct{}, 1)

type outputHold struct{ once sync.Once }

// AwaitOutputTransfer waits for this process's output turn and returns an
// empty output that holds it until Release. It fails when ctx ends first.
func AwaitOutputTransfer(ctx context.Context) (BuildOutput, error) {
	if err := ctx.Err(); err != nil {
		return BuildOutput{}, err
	}
	select {
	case outputTransfer <- struct{}{}:
		return BuildOutput{hold: &outputHold{}}, nil
	case <-ctx.Done():
		return BuildOutput{}, ctx.Err()
	}
}

// Release gives back the output turn o holds, if any. The holder calls it
// once the output's bytes are no longer needed: after the response is
// written, or when the output is discarded. Calling it again does nothing.
func (o BuildOutput) Release() {
	if o.hold != nil {
		o.hold.once.Do(func() { <-outputTransfer })
	}
}
