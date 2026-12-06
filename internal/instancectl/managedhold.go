package instancectl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/carlosframework/platform/internal/managedboot"
)

// The root hold door (managed fleets 2c-lite Task 1, Paul's rule 21). The
// agent relays the console's signed hold, which the hub forwarded down this
// box's own channel; root checks that every workload unit's admission
// drop-in carries the held condition, reloads systemd so every loaded unit
// does, and then commits the hold (managedboot.CommitHold). From then on
// systemd starts no workload unit, and GET ManagedAdmissionPath reports the
// hold id and root's own count of workload units still running.

// ManagedHoldPath is the root hold door.
const ManagedHoldPath = "/managed-hold"

// handleManagedHold relays one signed hold to ManagedHold. Every refusal
// writes nothing; 200 means the hold is durable and carries the id root
// holds (the first hold's).
func (s *Server) handleManagedHold(w http.ResponseWriter, r *http.Request) {
	if s.ManagedHold == nil {
		http.NotFound(w, r)
		return
	}
	wire, err := io.ReadAll(http.MaxBytesReader(w, r.Body, managedboot.MaxHoldBytes))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, "hold too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "could not read the hold", http.StatusBadRequest)
		return
	}
	holdID, err := s.ManagedHold(wire)
	if err != nil {
		if errors.Is(err, managedboot.ErrAdmissionRefused) {
			s.logf("instance-control: managed hold refused: %v", err)
			http.Error(w, "managed hold refused", http.StatusForbidden)
			return
		}
		s.logf("instance-control: managed hold could not be committed: %v", err)
		http.Error(w, "managed hold could not be committed", http.StatusInternalServerError)
		return
	}
	s.logf("instance-control: managed box held by root (hold %s)", holdID)
	st := s.managedAdmissionState()
	st.Held, st.HoldID = true, holdID
	writeManagedAdmission(w, st)
}

// managedHoldOps is what managedHoldAt works over: the root and owner the
// coverage check reads, and root's no-write check, current hold and
// commit. Production is "/", root, managedboot.CheckHold, RootHold and
// CommitHold (ProductionManagedHold); a test passes a fake root's (the
// seam of ruling F10(a)).
type managedHoldOps struct {
	root   string
	owner  managedboot.RootOwner
	check  func(wire []byte) error
	held   func() (holdID string, held bool, err error)
	commit func(wire []byte) (string, error)
}

// managedHoldAt is production's ManagedHold, in order:
//
//  1. the required set (ManagedRequired);
//  2. root's no-write check of the hold against its own identity and
//     release key (Astra r1 P2-2, Fable r1 P2-1), so nothing unverified
//     costs a reload;
//  3. a box root already holds answers its committed (first) id, with no
//     reload; a doubtful hold state refuses or fails as RootHold says;
//  4. every admission drop-in of the required set current on disk
//     (managedboot.AdmissionDropInsCurrent);
//  5. one systemctl daemon-reload, so every loaded unit, including an
//     instance loaded before its drop-in was rewritten, carries both
//     conditions;
//  6. the commit, which verifies again.
//
// Every refusal before the commit writes nothing, so a box never reports
// a hold its systemd does not enforce.
func (s *Server) managedHoldAt(ops managedHoldOps) func(wire []byte) (string, error) {
	return func(wire []byte) (string, error) {
		if s.ManagedRequired == nil {
			return "", fmt.Errorf("%w: no required unit set", managedboot.ErrAdmissionRefused)
		}
		required, err := s.ManagedRequired()
		if err != nil {
			return "", fmt.Errorf("%w: the required units: %v", managedboot.ErrAdmissionRefused, err)
		}
		if err = ops.check(wire); err != nil {
			return "", err
		}
		if holdID, _, err := ops.held(); err != nil || holdID != "" {
			return holdID, err
		}
		if err = managedboot.AdmissionDropInsCurrent(ops.root, ops.owner, required); err != nil {
			return "", fmt.Errorf("%w: %v", managedboot.ErrAdmissionRefused, err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), DeadlineControl)
		defer cancel()
		if out, err := s.Systemctl(ctx, "daemon-reload"); err != nil {
			return "", fmt.Errorf("%w: daemon-reload: %v %s", managedboot.ErrAdmissionRefused, err, strings.TrimSpace(out))
		}
		return ops.commit(wire)
	}
}

// ProductionManagedHold is the ManagedHold every production service
// carries: managedHoldAt over "/" and root. Exported for the root runner's
// witness, which drives the same path under the control unit's sandbox.
func (s *Server) ProductionManagedHold() func(wire []byte) (string, error) {
	return s.managedHoldAt(managedHoldOps{
		root:   "/",
		check:  func(wire []byte) error { return managedboot.CheckHold("/", wire) },
		held:   func() (string, bool, error) { return managedboot.RootHold("/") },
		commit: func(wire []byte) (string, error) { return managedboot.CommitHold("/", wire) },
	})
}

// managedHeldActive is root's count, from systemd and independent of any
// registry row, of the units of required still running or about to: one
// list-units and one list-jobs read, as handleSweep reads them. A listed
// unit of required counts unless its ACTIVE column is inactive or failed,
// or it is a socket plainly active (listening runs no tenant code; the
// service it triggers is counted when it runs, and refused after the
// hold); each job on a unit of required not already counted (a queued
// start) counts too; an unknown ACTIVE state counts. Any read error, and
// any row that is not a well-formed row of its listing (Astra r1 P2-1),
// is an error, never 0.
func (s *Server) managedHeldActive(ctx context.Context, required []string) (int, error) {
	if len(required) == 0 {
		return 0, errors.New("no required unit to count")
	}
	patterns := make([]string, 0, len(required))
	for _, u := range required {
		patterns = append(patterns, unitPattern(u))
	}
	out, err := s.Systemctl(ctx, append([]string{"list-units", "--all", "--plain", "--no-legend", "--no-pager"}, patterns...)...)
	if err != nil {
		return 0, fmt.Errorf("list-units: %w", err)
	}
	counted := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) < 4 || !systemdUnitRE.MatchString(f[0]) || !systemdWordRE.MatchString(f[1]) || !systemdWordRE.MatchString(f[2]) || !systemdWordRE.MatchString(f[3]) {
			return 0, fmt.Errorf("list-units: unreadable line %q", line)
		}
		unit, active := f[0], f[2]
		if !requiredUnit(required, unit) || active == "inactive" || active == "failed" || (strings.HasSuffix(unit, ".socket") && active == "active") {
			continue
		}
		counted[unit] = true
	}
	jobs, err := s.Systemctl(ctx, "list-jobs", "--plain", "--no-legend", "--no-pager")
	if err != nil {
		return 0, fmt.Errorf("list-jobs: %w", err)
	}
	for _, line := range strings.Split(jobs, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || strings.TrimSpace(line) == "No jobs running." {
			continue
		}
		if len(f) != 4 || !systemdJobRE.MatchString(f[0]) || !systemdUnitRE.MatchString(f[1]) || !systemdWordRE.MatchString(f[2]) || !systemdWordRE.MatchString(f[3]) {
			return 0, fmt.Errorf("list-jobs: unreadable line %q", line)
		}
		if requiredUnit(required, f[1]) {
			counted[f[1]] = true
		}
	}
	return len(counted), nil
}

// The shapes of a --plain listing's columns: a unit name with its type;
// a LOAD, ACTIVE, SUB, job TYPE or job STATE word (loaded, not-found,
// activating, start, waiting, ...); a job id.
var (
	systemdUnitRE = regexp.MustCompile(`^[A-Za-z0-9:_.\\@-]+\.(service|socket|timer|path|mount|automount|swap|target|slice|scope|device)$`)
	systemdWordRE = regexp.MustCompile(`^[a-z][a-z-]*$`)
	systemdJobRE  = regexp.MustCompile(`^[0-9]+$`)
)

// unitPattern is the list-units pattern for a required unit: x@*.type for
// a template x@.type, the name itself for a named unit.
func unitPattern(u string) string {
	if at := strings.Index(u, "@."); at >= 0 {
		return u[:at+1] + "*" + u[at+1:]
	}
	return u
}

// requiredUnit reports whether unit is a required named unit or an
// instance of a required template.
func requiredUnit(required []string, unit string) bool {
	for _, u := range required {
		if at := strings.Index(u, "@."); at >= 0 {
			prefix, suffix := u[:at+1], u[at+1:]
			if len(unit) > len(prefix)+len(suffix) && strings.HasPrefix(unit, prefix) && strings.HasSuffix(unit, suffix) {
				return true
			}
			continue
		}
		if unit == u {
			return true
		}
	}
	return false
}

// ManagedHold relays wire, the console's signed hold, to root. It returns
// the hold id root holds, and nil only when root answered held with an id.
func (c *Client) ManagedHold(ctx context.Context, wire []byte) (string, error) {
	var out ManagedAdmissionState
	if _, _, err := c.doBody(ctx, DeadlineControl, http.MethodPost, ManagedHoldPath, nil, wire, &out); err != nil {
		return "", err
	}
	if !out.Held || out.HoldID == "" {
		return "", errors.New("instance control: root did not report the box held")
	}
	return out.HoldID, nil
}

// ManagedHoldState is root's hold id and held_active from GET
// ManagedAdmissionPath: ("", 0, nil) when root reports no hold id; a hold
// id without held_active is an error.
func (c *Client) ManagedHoldState(ctx context.Context) (holdID string, heldActive int, err error) {
	var out ManagedAdmissionState
	if _, _, err = c.do(ctx, DeadlineControl, http.MethodGet, ManagedAdmissionPath, url.Values{managedHoldQuery: {"1"}}, &out); err != nil {
		return "", 0, err
	}
	if out.HoldID == "" {
		return "", 0, nil
	}
	if out.HeldActive == nil {
		return "", 0, errors.New("instance control: root reported a hold with no count of running workload units")
	}
	return out.HoldID, *out.HeldActive, nil
}
