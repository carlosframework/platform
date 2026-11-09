package host

import (
	"context"
	"errors"
	"sync"
	"time"
)

// haDrainState is this box's planned-handover drain state (region HA spec
// §25.4 steps 1 and 4): what the box wants its edges file to say, and what
// the edges loop last published. The drain driver sets it; the edges loop
// carries it through the existing publisher (edgesFileWriteClaims), which
// reports each publication back with its generation, the value the driver's
// acknowledgement asks name.
//
// draining is the edges file's existing box-level field, which every
// placement reader already reads as withdrawn (§24 table in the Task 1
// report): wake and duty placement (internal/edge wakeplacement.go), the
// console's capacity count and choosers (boxchoice.Eligible), db-read
// elections and forwarding. drained is published as the additive
// ha_drained beside it, and implies draining. Neither is admission's
// drained (box_role/admitted/drained), so name authority, admission and
// holder reachability are unchanged.
//
// A group member also withdraws placement while its start fence is present
// (region HA §25.15 R3.1; branch review r1, Fable B1.1): a fenced box
// refuses every tenant start, so a peer must not place a wake on it. The
// fence outlives the agent (a roll restarts the agent behind it), so the
// state follows the fence, not only the driver: fenced reads as draining
// from the agent's first publication until fence-clear. The fence is read
// at wiring and on every edges loop tick (a local file, no store call);
// in between the last reading is used.
type haDrainState struct {
	mu                sync.Mutex
	draining, drained bool
	// fence reads the start fence; nil on boxes that have none (fixed
	// boxes). fenced is its last reading.
	fence  func() bool
	fenced bool
	// startsClosed is the agent's own start gate: closed by the drain
	// driver at an acknowledged withdrawal, opened only by clear (drain
	// --cancel). Process memory: a restarted agent holds none, and the
	// fence on disk gates it instead.
	startsClosed bool
	mark         *haDrainMark
	lastID       uint64
	pub          haDrainPublished
	// changed is closed and replaced at every reported publication.
	changed chan struct{}
}

// haDrainMark is the wire ha_drain object: the drain transaction and the
// identity of this drain-state publication. ID is new at every state
// change (begin, drained) and strictly increasing within the process; it is
// nanoseconds of the wall clock, so a restarted agent never reuses an ID a
// peer may remember. An acknowledgement names the transaction, the phase
// and this ID, so no two transitions can stand in for each other however
// close together they are published (generations are whole seconds).
type haDrainMark struct {
	Txn string `json:"txn"`
	ID  uint64 `json:"id"`
}

// haDrainSource is what edgesFileWriteClaims reports a written file's drain
// state to.
type haDrainSource interface {
	EdgesDrainPublished(draining, drained bool, mark *haDrainMark, generation string)
}

// haDrainPublished is what the edges loop last wrote.
type haDrainPublished struct {
	Draining, Drained bool
	Mark              *haDrainMark
	Generation        string
}

func newHADrainState() *haDrainState {
	return &haDrainState{changed: make(chan struct{})}
}

// boxDrain is this process's drain state. The activator reads IsDraining
// (agent.go wires it); the edges loop publishes it.
var boxDrain = newHADrainState()

// setFenceSource makes the state follow fence (group members), read now.
func (s *haDrainState) setFenceSource(fence func() bool) {
	s.mu.Lock()
	s.fence = fence
	s.mu.Unlock()
	s.refreshFence()
}

// refreshFence re-reads the fence, outside the lock (a file read).
func (s *haDrainState) refreshFence() {
	s.mu.Lock()
	fence := s.fence
	s.mu.Unlock()
	if fence == nil {
		return
	}
	fenced := fence()
	s.mu.Lock()
	s.fenced = fenced
	s.mu.Unlock()
}

// withdrawnLocked is the published draining field: the driver's drain
// state, or a present fence.
func (s *haDrainState) withdrawnLocked() bool { return s.draining || s.fenced }

// nextIDLocked is a fresh publication identity.
func (s *haDrainState) nextIDLocked() uint64 {
	id := uint64(time.Now().UnixNano())
	if id <= s.lastID {
		id = s.lastID + 1
	}
	s.lastID = id
	return id
}

// begin enters the drain state for transaction txn. The next edges loop
// tick publishes it.
func (s *haDrainState) begin(txn string) error {
	if txn == "" {
		return errors.New("ha drain: no transaction")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.draining, s.drained = true, false
	s.mark = &haDrainMark{Txn: txn, ID: s.nextIDLocked()}
	return nil
}

// clear leaves the drain state, drained included, and opens the agent's
// own start gate.
func (s *haDrainState) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.draining, s.drained, s.mark = false, false, nil
	s.startsClosed = false
}

// closeStarts closes the agent's own start gate until clear.
func (s *haDrainState) closeStarts() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.startsClosed = true
}

// startClosed is whether the agent's own start gate is closed: the start
// gate refuses every tenant start then, as it does while fenced.
func (s *haDrainState) startClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.startsClosed
}

// setDrained publishes drained (§25.4 step 4), which needs draining, under
// a new publication identity.
func (s *haDrainState) setDrained() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.draining || s.mark == nil {
		return errors.New("ha drain: drained without draining")
	}
	s.drained = true
	s.mark = &haDrainMark{Txn: s.mark.Txn, ID: s.nextIDLocked()}
	return nil
}

// IsDraining is whether this box is in the drain state now, published or
// not, or fenced: it places nothing on itself from the moment the state is
// set.
func (s *haDrainState) IsDraining() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.withdrawnLocked()
}

// want is the state the edges file should carry.
func (s *haDrainState) want() (draining, drained bool, mark *haDrainMark) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.withdrawnLocked(), s.drained, s.mark
}

func sameMark(a, b *haDrainMark) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// needsPublish is whether the wanted state has not been reported published:
// it differs from the last publication, or it is a drain state no
// publication of this process has reported. The edges loop then runs a pass
// and writes the file even if its body did not change.
func (s *haDrainState) needsPublish() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.withdrawnLocked()
	return w != s.pub.Draining || s.drained != s.pub.Drained || !sameMark(s.mark, s.pub.Mark) || (w && s.pub.Generation == "")
}

// EdgesDrainPublished is the edges loop's report of a written file.
func (s *haDrainState) EdgesDrainPublished(draining, drained bool, mark *haDrainMark, generation string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var m *haDrainMark
	if mark != nil {
		c := *mark
		m = &c
	}
	s.pub = haDrainPublished{Draining: draining, Drained: drained, Mark: m, Generation: generation}
	close(s.changed)
	s.changed = make(chan struct{})
}

// published is the last reported publication.
func (s *haDrainState) published() haDrainPublished {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pub
}

// waitPublished waits until the wanted drain state is published and
// returns its mark: the transaction and publication identity a drain
// acknowledgement names, with the phase.
func (s *haDrainState) waitPublished(ctx context.Context) (haDrainMark, error) {
	for {
		s.mu.Lock()
		if s.mark != nil && s.withdrawnLocked() == s.pub.Draining && s.drained == s.pub.Drained && sameMark(s.mark, s.pub.Mark) && s.pub.Generation != "" {
			m := *s.mark
			s.mu.Unlock()
			return m, nil
		}
		ch := s.changed
		s.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return haDrainMark{}, ctx.Err()
		}
	}
}
