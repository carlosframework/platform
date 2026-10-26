package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The hostname history at the create doors (nearest-region never-reuse,
// spec docs/superpowers/specs/2026-10-26-nearest-region-without-claims-design.md
// §2, plan Task 3). Every data-kind create writer marks its hostname
// (provision.MarkHostUsed) after every other check of its door and
// immediately before the call that persists the record: the create-only
// record write with lifetimes off and for sidecars, BeginAllocation with
// lifetimes on. Exempt kinds (static, service) never mark.
//
// Until the history is active (Task 6's complete) a mark that is already
// there passes: today's behaviour, with the history filling in. Once active
// it refuses the create (S1). A store that cannot be read or written
// refuses in every mode (S2): a create is never persisted unmarked.

// The approved strings (docs/superpowers/notes/copy/nearest-region-never-reuse.md).
func msgHostUsed(host string) string {
	return host + " is in use or has held an app's data before, so it can't be created. Choose another address."
}

func msgHostUnchecked(host string) string {
	return "Could not check whether " + host + " is free. Try again."
}

const (
	msgHostsInvalidated = "New instances can't be created right now. Try again later."
	msgHostsActivating  = "New instances can't be created during maintenance. Try again in a few minutes."
)

// hostsHistory is the process's copy of control/hosts-used/@mode. One
// console process serves a deployment (spec §3a), so the mode is read once
// per process and changed only by this process's own doors (Task 5).
type hostsHistory struct {
	mu   sync.Mutex
	mode string // "" until read
}

// hostsMode is the history mode: read from the control store the first time
// it is needed, then held. A failed read is not held, so the next caller
// reads again, and it is an error, never a default: the caller refuses.
// A console with no control store has no records to write, and reads
// incomplete.
func (s *Server) hostsMode(ctx context.Context) (string, error) {
	s.hosts.mu.Lock()
	defer s.hosts.mu.Unlock()
	if s.hosts.mode != "" {
		return s.hosts.mode, nil
	}
	if s.cfg.Releases == nil {
		return provision.HostsModeIncomplete, nil
	}
	mode, _, err := provision.ReadHostsMode(ctx, s.cfg.Releases)
	if err != nil {
		return "", err
	}
	s.hosts.mode = mode
	return mode, nil
}

// hostsUsedError carries a mark refusal out of a create core that answers
// errors (createRecordWithLifetimeLocked, createRecordMarked);
// lifetimeCreateRefusal turns it back into its door refusal.
type hostsUsedError struct{ ref doorRefusal }

func (e *hostsUsedError) Error() string { return "console: hosts used: " + e.ref.Msg }

// markResult is what one mark found.
type markResult int

const (
	markPass     markResult = iota + 1 // marked: fresh, or already there before the history is active
	markConflict                       // a mark was there already, and the history is active
)

// markHost is the mark step: the mode, then the create-only mark. A refusal
// is the door's answer; otherwise it reports whether the create may go on.
// A conflict once active is the caller's to judge (markForCreate,
// markBeforeCreate).
func (s *Server) markHost(ctx context.Context, u provision.HostUse) (markResult, *doorRefusal) {
	mode, err := s.hostsMode(ctx)
	if err != nil {
		log.Printf("console: hosts used: read the mode for %s: %v", u.Host, err)
		return 0, &doorRefusal{http.StatusServiceUnavailable, msgHostUnchecked(u.Host)}
	}
	switch mode {
	case provision.HostsModeActivating:
		return 0, &doorRefusal{http.StatusServiceUnavailable, msgHostsActivating}
	case provision.HostsModeInvalidated:
		return 0, &doorRefusal{http.StatusServiceUnavailable, msgHostsInvalidated}
	}
	if u.At.IsZero() {
		u.At = time.Now().UTC()
	}
	fresh, err := provision.MarkHostUsed(ctx, s.cfg.Releases, u)
	if err != nil {
		log.Printf("console: hosts used: mark %s: %v", u.Host, err)
		return 0, &doorRefusal{http.StatusServiceUnavailable, msgHostUnchecked(u.Host)}
	}
	if fresh || mode != provision.HostsModeActive {
		return markPass, nil
	}
	return markConflict, nil
}

// markForCreate marks u.Host for a create whose door has already settled
// that no record of its own stands under the key (the lifetime create's
// step 2). A mark already there refuses once the history is active (S1),
// whoever wrote it: an earlier record's, or a concurrent create's.
func (s *Server) markForCreate(ctx context.Context, u provision.HostUse) *doorRefusal {
	res, ref := s.markHost(ctx, u)
	if ref != nil {
		return ref
	}
	if res == markConflict {
		return &doorRefusal{http.StatusConflict, msgHostUsed(u.Host)}
	}
	return nil
}

// markBeforeCreate is the mark for a create-only writer that has not read
// its own key (lifetimes off, sidecars). On a conflict once active it reads
// the key: a record there is this create's own duplicate, answered as the
// write would (release.ErrCASConflict), so a create retried after its record
// landed gets the door's ordinary answer and not S1. Anything else is S1. A
// failed read refuses (S2). The read costs nothing until a mark conflicts.
func (s *Server) markBeforeCreate(ctx context.Context, u provision.HostUse, key string) error {
	res, ref := s.markHost(ctx, u)
	if ref != nil {
		return &hostsUsedError{*ref}
	}
	if res != markConflict {
		return nil
	}
	_, _, err := s.cfg.Releases.Get(ctx, key)
	switch {
	case err == nil:
		return release.ErrCASConflict
	case errors.Is(err, os.ErrNotExist):
		return &hostsUsedError{doorRefusal{http.StatusConflict, msgHostUsed(u.Host)}}
	}
	log.Printf("console: hosts used: read %s after a conflicting mark: %v", key, err)
	return &hostsUsedError{doorRefusal{http.StatusServiceUnavailable, msgHostUnchecked(u.Host)}}
}

// recordUse is the mark a data-kind instance record's create writes.
func recordUse(rec provision.Record) provision.HostUse {
	return provision.HostUse{Host: rec.Host, Account: rec.Account, App: rec.App, Kind: rec.KindOrDefault(), Source: "create"}
}

// createRecordMarked is the lifetimes-off create of an instance record
// (the instance, seed and import doors): the mark for a data kind, then
// provision.CreateRecord. Exempt kinds write as before.
func (s *Server) createRecordMarked(ctx context.Context, rec provision.Record) error {
	defer s.lockApp(rec.Account, rec.App)() // record writes hold the app lock (recordlock.go)
	if rec.DataKind() {
		if err := s.markBeforeCreate(ctx, recordUse(rec), provision.RecordKey(rec.Account, rec.App, rec.Host)); err != nil {
			return err
		}
	}
	return provision.CreateRecord(ctx, s.cfg.Releases, rec)
}

// createSidecarMarked is the sidecar door's create: a sidecar is always a
// data kind, marked at its host, then provision.CreateSidecarRecord.
func (s *Server) createSidecarMarked(ctx context.Context, rec provision.SidecarRecord) error {
	defer s.lockApp(rec.Account, rec.App)() // record writes hold the app lock (recordlock.go)
	u := provision.HostUse{Host: rec.Host, Account: rec.Account, App: rec.App, Kind: "sidecar", Source: "create"}
	if err := s.markBeforeCreate(ctx, u, provision.SidecarRecordKey(rec.Account, rec.App, rec.Name)); err != nil {
		return err
	}
	return provision.CreateSidecarRecord(ctx, s.cfg.Releases, rec)
}

// hostsUsedStatus is GET /api/cli/system/hosts-used/status (plan Task 4).
// InflightCreates and UnfinishedMoves are null until the activation window
// (Task 5) counts them: a zero there would claim a drain this console
// cannot see yet.
type hostsUsedStatus struct {
	Mode               string `json:"mode"`
	Marks              int    `json:"marks"`
	InflightCreates    *int   `json:"inflight_creates"`
	PendingAllocations int    `json:"pending_allocations"`
	PendingRetirements int    `json:"pending_retirements"`
	UnfinishedMoves    *int   `json:"unfinished_moves"`
}

// handleAPIHostsUsedStatus answers the history's mode and how many
// hostnames it holds, counted by listing the prefix (a page per 1,000
// keys; an operator action, never polled), with the console's pending
// lifetime rows. apiSystemRoller, like the other system doors. It writes
// nothing.
func (s *Server) handleAPIHostsUsedStatus(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.apiSystemRoller(w, r); !ok {
		return
	}
	if !s.systemBucket(w) {
		return
	}
	ctx := r.Context()
	mode, err := s.hostsMode(ctx)
	if err != nil {
		log.Printf("console: hosts used status: read the mode: %v", err)
		jsonError(w, http.StatusBadGateway, "could not read the hostname history's mode. Try again.")
		return
	}
	keys, err := s.cfg.Releases.List(ctx, provision.HostsUsedPrefix)
	if err != nil {
		log.Printf("console: hosts used status: list the marks: %v", err)
		jsonError(w, http.StatusBadGateway, "could not list the hostname history. Try again.")
		return
	}
	out := hostsUsedStatus{Mode: mode}
	for _, k := range keys {
		if host, ok := strings.CutSuffix(strings.TrimPrefix(k, provision.HostsUsedPrefix), ".json"); ok && provision.HostsUsedKey(host) == k {
			out.Marks++
		}
	}
	allocs, err := s.store.PendingAllocations()
	if err != nil {
		log.Printf("console: hosts used status: pending allocations: %v", err)
		jsonError(w, http.StatusBadGateway, "could not read the console's pending creates. Try again.")
		return
	}
	rets, err := s.store.PendingRetirements()
	if err != nil {
		log.Printf("console: hosts used status: pending retirements: %v", err)
		jsonError(w, http.StatusBadGateway, "could not read the console's pending deletes. Try again.")
		return
	}
	out.PendingAllocations, out.PendingRetirements = len(allocs), len(rets)
	writeJSON(w, http.StatusOK, out)
}
