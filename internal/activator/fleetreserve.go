// fleetreserve.go is the box's memory reservation for overlap swaps to a
// fleet size (#892 S2, spec §4 S2 bullet 5, plan ruling P1). An overlap
// runs the old and the new generation side by side; at a fleet size the new
// one alone can be most of the box. So before the parent is raised, the
// successor's full memory limit is reserved against the box's available
// memory, under one lock shared by every app on the box. With no room the
// attempt is refused before anything runs, and the old build keeps serving.
//
// The existing sizes (small..xlarge) take no reservation: their overlaps
// are admitted exactly as before.
//
// Ownership (exactly once): the token is taken after admission and before
// the raise, and stored on the successor's genMember. A failure proven to
// have run nothing (the raise refused, the exec gate refused, a context
// cancelled before the spawn is called) releases it at once. Every other
// exit keeps it on the member, and it is released in leaveSet, after the
// member's termination is proven (dropMember, or a later reapExited). At
// promotion it moves to the retiring member, which then holds it until the
// old generation is proven gone.
package activator

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"

	"github.com/carlosframework/platform/internal/cgroup"
)

// errFleetNoRoom: the box's available memory, less what other overlaps
// have reserved, is below the successor's limit.
var errFleetNoRoom = errors.New("not enough free memory")

// ErrFleetOverlapRefused matches (errors.Is) every refused fleet-size
// overlap reservation, whatever its cause: the rollout reports its reason,
// PS-2-C05, on the instance's event stream.
var ErrFleetOverlapRefused = errors.New("fleet-size overlap refused: no memory reserved")

// fleetNoRoomMsg is PS-2-C05 (scale copy deck, S2): the refusal reason an
// overlap to a fleet size reports when its memory cannot be reserved. %s is
// the box's label, the one the rollout's own events name.
const fleetNoRoomMsg = "not enough free memory on %s to start the new build beside the old one. the old build is still serving"

// fleetSizeService is the Service's fleet-size state (#892 S2), embedded
// in Service.
type fleetSizeService struct {
	// BoxLabel is this box's label as the rollout's events name it
	// (host.rolloutBox): PS-2-C05, a refused fleet-size overlap, names it.
	// Set before the rollout manager starts.
	BoxLabel string
	// fleetReserve is the box's overlap memory reservation for fleet sizes:
	// one per Service, ready as its zero value (it reads MemAvailable).
	fleetReserve fleetReservations
}

// fleetReservations is the box's reserved overlap memory. One per Service.
type fleetReservations struct {
	mu       sync.Mutex
	reserved int64
	// avail is the box's available memory in bytes: /proc/meminfo
	// MemAvailable (memAvailable) when nil, as in production.
	avail func() (int64, error)
}

func newFleetReservations(avail func() (int64, error)) *fleetReservations {
	return &fleetReservations{avail: avail}
}

// reserve admits need bytes when avail() - reserved >= need, else returns
// errFleetNoRoom (or avail's error). The read, the comparison and the add
// are one critical section, so two overlaps never both count the same
// free memory.
func (r *fleetReservations) reserve(need int64) (*fleetToken, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	held := r.reserved
	read := r.avail
	if read == nil {
		read = memAvailable
	}
	avail, err := read()
	if err != nil {
		return nil, err
	}
	if avail-held < need {
		return nil, errFleetNoRoom
	}
	r.reserved += need
	return &fleetToken{r: r, n: need}, nil
}

// held is the bytes reserved now.
func (r *fleetReservations) held() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reserved
}

// fleetToken is one overlap's reservation.
type fleetToken struct {
	once sync.Once
	r    *fleetReservations
	n    int64
}

// release returns the token's bytes. Only the first call does; a nil token
// is no reservation.
func (t *fleetToken) release() {
	if t == nil {
		return
	}
	t.once.Do(func() {
		t.r.mu.Lock()
		t.r.reserved -= t.n
		t.r.mu.Unlock()
	})
}

// fleetSizeNeed is the bytes an overlap to tier must reserve: the tier's
// full memory limit when it is a fleet size (web and workers share it, S1),
// and 0 (no reservation) for every other tier.
func fleetSizeNeed(tier cgroup.Limit) int64 {
	s, ok := cgroup.SizeOf(tier)
	if !ok || !cgroup.FleetSize(s.Name) {
		return 0
	}
	return tier.MemoryMax
}

// reserveFleetOverlap takes the overlap's reservation for a successor at
// tier: nil with no error when tier is not a fleet size. A refusal is
// PS-2-C05, naming this box; an unreadable available memory refuses too.
func (a *Service) reserveFleetOverlap(host string, tier cgroup.Limit) (*fleetToken, error) {
	need := fleetSizeNeed(tier)
	if need == 0 {
		return nil, nil
	}
	tok, err := a.fleetReserve.reserve(need)
	if err != nil {
		if !errors.Is(err, errFleetNoRoom) {
			log.Printf("activator: %s: read the box's available memory for a fleet-size overlap: %v", host, err)
		}
		return nil, fleetNoRoomError{box: a.BoxLabel, cause: err}
	}
	return tok, nil
}

// fleetNoRoomError is a refused reservation: its text is PS-2-C05, and it
// wraps the cause (errFleetNoRoom or the read's error).
type fleetNoRoomError struct {
	box   string
	cause error
}

func (e fleetNoRoomError) Error() string { return fmt.Sprintf(fleetNoRoomMsg, e.box) }
func (e fleetNoRoomError) Unwrap() error { return e.cause }
func (e fleetNoRoomError) Is(target error) bool {
	return target == ErrFleetOverlapRefused
}

// parseMemAvailable is /proc/meminfo's MemAvailable, in bytes.
func parseMemAvailable(meminfo []byte) (int64, error) {
	sc := bufio.NewScanner(bytes.NewReader(meminfo))
	for sc.Scan() {
		line := sc.Text()
		rest, ok := strings.CutPrefix(line, "MemAvailable:")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) != 2 || f[1] != "kB" {
			return 0, fmt.Errorf("meminfo: malformed MemAvailable line %q", line)
		}
		kb, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil || kb < 0 {
			return 0, fmt.Errorf("meminfo: malformed MemAvailable line %q", line)
		}
		return kb << 10, nil
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}
	return 0, errors.New("meminfo: no MemAvailable line")
}
