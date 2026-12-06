package instancectl

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/carlosframework/platform/internal/managedboot"
)

// The root admission door (managed fleets 2b-2). Root alone decides whether
// a managed box may run workloads: the agent only relays the console's
// signed ready object here, and root verifies it against the box's own
// root-owned identity before it writes anything (managedboot.CommitAdmission).
const (
	ManagedAdmitPath     = "/managed-admit"
	ManagedAdmissionPath = "/managed-admission"
	// maxManagedAdmitBody bounds the relayed ready object.
	maxManagedAdmitBody = 4 << 10
)

// managedJoiningText is root's refusal of a workload start on a managed
// box that root has not admitted.
const managedJoiningText = "box is joining its fleet" // COPY

// managedHeldText is root's refusal of a workload start on a managed box
// root has held (managed fleets 2c-lite, rule 21; C64).
const managedHeldText = "box is leaving its fleet" // COPY

// ManagedAdmissionState is GET ManagedAdmissionPath's answer. Held is on
// every answer, from root's cheap marker read (ManagedHeldMarker: no
// record read, no fsync, no systemd read), so the join's fast-tick
// admission query stays cheap (Fable r1 P3-1). HoldID and HeldActive are
// filled only when the caller asks with managedHoldQuery (ManagedHoldState,
// the heartbeat), from RootHold, and HoldID on the hold door's own answer.
// HeldActive is root's systemd count of workload units still running,
// filled only when root reports a hold id.
type ManagedAdmissionState struct {
	Managed    bool   `json:"managed"`
	Admitted   bool   `json:"admitted"`
	Held       bool   `json:"held"`
	HoldID     string `json:"hold_id,omitempty"`
	HeldActive *int   `json:"held_active,omitempty"`
}

// managedHoldQuery is the GET ManagedAdmissionPath query that asks for
// root's hold and held_active.
const managedHoldQuery = "hold"

// managedGatedStarts are the POST routes that start workload units. While
// root has not admitted a managed box each answers 409 before any handler
// runs; stop, sweep, reset, size, ready and egress keep working.
var managedGatedStarts = map[string]bool{
	"/start": true, "/seed": true, "/cmd": true, "/tty": true, "/parent": true,
	"/demo-build": true, "/demo-snapshot": true,
}

// managedState asks ManagedAdmission. A nil hook is a service with no
// managed door (tests of other verbs): BYO, admitted.
func (s *Server) managedState() (managed, admitted bool, err error) {
	if s.ManagedAdmission == nil {
		return false, true, nil
	}
	return s.ManagedAdmission()
}

// heldState asks ManagedHeld. A nil hook is a service with no hold door:
// never held.
func (s *Server) heldState() (holdID string, held bool, err error) {
	if s.ManagedHeld == nil {
		return "", false, nil
	}
	return s.ManagedHeld()
}

// managedGate refuses the workload start routes while root has not admitted
// this managed box, and while root has held it (rule 21). Any doubt from
// RootAdmission or RootHold refuses too. This is the second layer: the
// admission drop-in's two conditions are the guarantee.
func (s *Server) managedGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && managedGatedStarts[r.URL.Path] {
			managed, admitted, err := s.managedState()
			if err != nil || (managed && !admitted) {
				if err != nil {
					s.logf("instance-control: managed admission: %v", err)
				}
				http.Error(w, managedJoiningText, http.StatusConflict)
				return
			}
			if _, held, err := s.heldState(); err != nil || held {
				if err != nil {
					s.logf("instance-control: managed hold: %v", err)
				}
				http.Error(w, managedHeldText, http.StatusConflict)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// handleManagedAdmit relays one ready object to root's verified commit.
// Every refusal writes nothing; 200 means admission is durable.
func (s *Server) handleManagedAdmit(w http.ResponseWriter, r *http.Request) {
	if s.ManagedAdmit == nil {
		http.NotFound(w, r)
		return
	}
	wire, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxManagedAdmitBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, "ready object too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "could not read the ready object", http.StatusBadRequest)
		return
	}
	if err = s.ManagedAdmit(wire); err != nil {
		if errors.Is(err, managedboot.ErrAdmissionRefused) {
			s.logf("instance-control: managed admission refused: %v", err)
			http.Error(w, "managed admission refused", http.StatusForbidden)
			return
		}
		s.logf("instance-control: managed admission could not be committed: %v", err)
		http.Error(w, "managed admission could not be committed", http.StatusInternalServerError)
		return
	}
	s.logf("instance-control: managed box admitted by root")
	s.writeManagedState(w)
}

// handleManagedAdmission is root's admission state and, when asked
// (?hold=1), its hold. On a box root reports a hold id for, held_active is
// read from systemd after that read, so the count postdates the commit;
// an error leaves it absent. Unasked, unheld and BYO answers make no
// systemctl call.
func (s *Server) handleManagedAdmission(w http.ResponseWriter, r *http.Request) {
	st := s.managedAdmissionState()
	if r.URL.Query().Get(managedHoldQuery) != "1" {
		writeManagedAdmission(w, st)
		return
	}
	holdID, held, err := s.heldState()
	if err != nil {
		s.logf("instance-control: managed hold: %v", err)
		holdID, held = "", true
	}
	st.Held, st.HoldID = held, holdID
	if st.HoldID != "" && s.ManagedRequired != nil {
		required, err := s.ManagedRequired()
		if err == nil {
			var n int
			if n, err = s.managedHeldActive(r.Context(), required); err == nil {
				st.HeldActive = &n
			}
		}
		if err != nil {
			s.logf("instance-control: managed hold: workload units: %v", err)
		}
	}
	writeManagedAdmission(w, st)
}

func (s *Server) writeManagedState(w http.ResponseWriter) {
	writeManagedAdmission(w, s.managedAdmissionState())
}

// managedAdmissionState is root's admission answer and its cheap held
// answer; doubt is joining, and held.
func (s *Server) managedAdmissionState() ManagedAdmissionState {
	managed, admitted, err := s.managedState()
	if err != nil {
		s.logf("instance-control: managed admission: %v", err)
		managed, admitted = true, false
	}
	held := false
	if s.ManagedHeldMarker != nil {
		if held, err = s.ManagedHeldMarker(); err != nil {
			s.logf("instance-control: managed hold: %v", err)
			held = true
		}
	}
	return ManagedAdmissionState{Managed: managed, Admitted: admitted, Held: held}
}

func writeManagedAdmission(w http.ResponseWriter, st ManagedAdmissionState) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(st)
}

// ManagedAdmit relays wire, the console's signed ready object, to root. nil
// means root verified it and admission is durable.
func (c *Client) ManagedAdmit(ctx context.Context, wire []byte) error {
	var out ManagedAdmissionState
	if _, _, err := c.doBody(ctx, DeadlineControl, http.MethodPost, ManagedAdmitPath, nil, wire, &out); err != nil {
		return err
	}
	if !out.Managed || !out.Admitted {
		return errors.New("instance control: root did not report the box admitted")
	}
	return nil
}

// ManagedAdmission is root's current answer: managed false is a BYO box.
func (c *Client) ManagedAdmission(ctx context.Context) (managed, admitted bool, err error) {
	var out ManagedAdmissionState
	if _, _, err = c.do(ctx, DeadlineControl, http.MethodGet, ManagedAdmissionPath, nil, &out); err != nil {
		return false, false, err
	}
	return out.Managed, out.Admitted, nil
}
