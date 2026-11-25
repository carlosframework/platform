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

// ManagedAdmissionState is GET ManagedAdmissionPath's answer.
type ManagedAdmissionState struct {
	Managed  bool `json:"managed"`
	Admitted bool `json:"admitted"`
}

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

// managedGate refuses the workload start routes while root has not admitted
// this managed box. Any doubt from RootAdmission refuses too.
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

func (s *Server) handleManagedAdmission(w http.ResponseWriter, _ *http.Request) {
	s.writeManagedState(w)
}

func (s *Server) writeManagedState(w http.ResponseWriter) {
	managed, admitted, err := s.managedState()
	if err != nil {
		s.logf("instance-control: managed admission: %v", err)
		managed, admitted = true, false
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(ManagedAdmissionState{Managed: managed, Admitted: admitted})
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
