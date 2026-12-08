package instancectl

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/provision"
)

// Live size changes (#329, spec §5.4 rev 10, ruling 12). Memory never
// changes while an instance runs: a new size's memory lands at the host's
// next start or swap. CPU and IO change live: POST /size sets the host
// slice's CPUWeight, CPUQuota and IOWeight to a size's shares and reads
// the slice back; it never writes MemoryMax, MemoryHigh or MemorySwapMax
// and touches no generation unit. GET /size only reads. Both are legacy
// verbs: with host claims on they answer 503, and a new size waits for
// the host's next start.

// ErrSizeRefused wraps Size's and ReadSize's answer when root refused the
// request before any write: a bad shape (400), or host claims on (503).
// Any other failure may have written the slice.
var ErrSizeRefused = errors.New("instance control: size refused before any write")

// SizeReadBack is what the host slice holds, as systemd reports it. A
// value systemd reports as unlimited, or in a form this binary does not
// read, is 0. SliceMemoryMax is for information: /size never writes it.
//
// Workers is each worker slice of the copy physically present with a
// memory limit of its own (process sizes, #1743 spec §6.5), keyed by the
// worker's name, read the same way. A slice whose MemoryMax is infinity, a
// reverted residue, has no size of its own and is left out; a copy with
// none has no workers key, so its answer is the one it always was.
type SizeReadBack struct {
	SliceMemoryMax  int64                   `json:"slice_memory_max"`
	CPUQuotaPercent int                     `json:"cpu_quota_percent"`
	CPUWeight       int                     `json:"cpu_weight"`
	IOWeight        int                     `json:"io_weight"`
	Workers         map[string]SizeReadBack `json:"workers,omitempty"`
}

// parseSizeHost validates a /size query's host. memory_max and gen are
// refused: a live size carries no memory and names no generation (ruling
// 12), and the activator that sends it ships in the same binary. It calls
// nothing.
func parseSizeHost(q url.Values) (string, error) {
	for _, gone := range []string{"memory_max", "gen"} {
		if q.Has(gone) {
			return "", fmt.Errorf("%s is not a size parameter: memory changes only at a start", gone)
		}
	}
	host := q.Get("host")
	if !provision.ValidHostShape(host) {
		return "", fmt.Errorf("host %q is not a host", host)
	}
	return host, nil
}

// handleSize applies a size's CPU and IO shares to the host slice and
// reads the slice back (spec §5.4). The shares are hierarchical cgroup
// limits that kill nothing, and the slice has no drop-in of its own that
// a daemon-reload could restore over them.
func (s *Server) handleSize(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	host, err := parseSizeHost(q)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	size, ok := cgroup.SizeByName(q.Get("size"))
	if !ok {
		http.Error(w, "size "+strconv.Quote(q.Get("size"))+" is not a platform size", http.StatusBadRequest)
		return
	}
	// A fleet size's shares only where this box runs that size (#892 S2).
	if err := s.tierAllowed(size.Limit); err != nil {
		http.Error(w, "size "+strconv.Quote(q.Get("size"))+": "+err.Error(), http.StatusBadRequest)
		return
	}
	if s.DemoBox {
		size, _ = cgroup.SizeByName("small")
	}
	// /parent writes the same slice; the read-back is never taken in the
	// middle of another writer's call.
	defer s.lockSliceWrites(host)()
	sh := size.Shares
	if out, err := s.Systemctl(ctx, "set-property", "--runtime", SliceName(host),
		"CPUWeight="+strconv.Itoa(sh.CPUWeight), "CPUQuota="+strconv.Itoa(sh.CPUQuotaPercent)+"%",
		"IOWeight="+strconv.Itoa(sh.IOWeight)); err != nil {
		http.Error(w, "set-property "+SliceName(host)+": "+strings.TrimSpace(out+" "+err.Error()), http.StatusBadGateway)
		return
	}
	s.logf("instance-control: %s: size %s cpu and io applied live", host, size.Name)
	s.writeSizeReadBack(ctx, w, host)
}

// handleSizeReadBack is GET /size: the read-back alone, writing nothing.
func (s *Server) handleSizeReadBack(w http.ResponseWriter, r *http.Request) {
	host, err := parseSizeHost(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	defer s.lockSliceWrites(host)()
	s.writeSizeReadBack(r.Context(), w, host)
}

// writeSizeReadBack reads the memory, CPU and IO of every slice of the
// copy (HostSlices: the copy's own first, then each worker slice present,
// whatever the setting says) and answers them, the worker slices with a
// size of their own under Workers. A read that fails, or a listing that
// does, is a 502: after a write, the caller cannot tell what is in force.
// A copy with no worker slice makes the one show it always made.
func (s *Server) writeSizeReadBack(ctx context.Context, w http.ResponseWriter, host string) {
	all, err := HostSlices(s.CgroupRoot, host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	var rb SizeReadBack
	for i, slice := range all {
		show, err := s.Systemctl(ctx, "show", "-p", "MemoryMax", "-p", "CPUQuotaPerSecUSec", "-p", "CPUWeight", "-p", "IOWeight", slice)
		if err != nil {
			http.Error(w, "show "+slice+": "+strings.TrimSpace(show+" "+err.Error()), http.StatusBadGateway)
			return
		}
		if i == 0 {
			rb = parseSizeShow(show)
			continue
		}
		_, worker, ok := ParseWorkerSliceName(slice)
		if !ok || parseShow(show)["MemoryMax"] == "infinity" {
			continue
		}
		if rb.Workers == nil {
			rb.Workers = map[string]SizeReadBack{}
		}
		rb.Workers[worker] = parseSizeShow(show)
	}
	writeJSON(w, http.StatusOK, rb)
}

// parseSizeShow reads systemctl show's answer for the slice.
// CPUQuotaPerSecUSec is mapped back to a size's percent through
// cpuQuotaShown (500ms, 1s, 2s, 4s are 50, 100, 200, 400; 1min 4s is
// 32g's 6400); any other
// value, infinity included, is 0. MemoryMax=infinity is 0.
func parseSizeShow(slice string) SizeReadBack {
	sl := parseShow(slice)
	rb := SizeReadBack{
		SliceMemoryMax: showBytes(sl["MemoryMax"]),
		CPUWeight:      showInt(sl["CPUWeight"]),
		IOWeight:       showInt(sl["IOWeight"]),
	}
	for _, size := range cgroup.Sizes {
		if pct := size.Shares.CPUQuotaPercent; sl["CPUQuotaPerSecUSec"] == cpuQuotaShown(pct) {
			rb.CPUQuotaPercent = pct
			break
		}
	}
	return rb
}

// showBytes is a MemoryMax= value in bytes; infinity, or anything that is
// not a non-negative integer, is 0.
func showBytes(v string) int64 {
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func showInt(v string) int {
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0
	}
	return n
}
