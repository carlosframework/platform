package console

import (
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostfence"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/hostresolve"
	"github.com/carlosframework/platform/internal/release"
)

const claimHostResolveUnsupportedMsg = "host-loss resolution is unavailable until its lifecycle authority is connected"

const hostClaimUnavailable = "host claim authority is unavailable"

func (s *Server) hostClaimOperator(w http.ResponseWriter, r *http.Request) (string, bool) {
	addr, ok := s.cliUser(w, r)
	if !ok {
		return "", false
	}
	yes, err := s.store.IsOperator(addr)
	if err != nil || !yes || !s.cfg.HostClaim {
		http.NotFound(w, r)
		return "", false
	}
	if s.cfg.Bucket == "" || len(s.cfg.Key) == 0 || s.cfg.Releases == nil {
		jsonError(w, http.StatusServiceUnavailable, hostClaimUnavailable)
		return "", false
	}
	if _, err := hostfloor.Read(r.Context(), s.cfg.Releases, release.RootSigner(s.cfg.Key).RootPublicKey(), s.cfg.Bucket); err != nil {
		jsonError(w, http.StatusServiceUnavailable, hostClaimUnavailable)
		return "", false
	}
	return addr, true
}
func (s *Server) hostResolver() hostresolve.Service {
	signer := release.RootSigner(s.cfg.Key)
	return hostresolve.Service{Directory: hostactors.Directory{Store: s.cfg.Releases, PublicKey: signer.RootPublicKey(), Bucket: s.cfg.Bucket}, Signer: signer, Now: time.Now}
}
func (s *Server) handleAPIHostResolveInspect(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.hostClaimOperator(w, r)
	if !ok {
		return
	}
	var in struct {
		Action string `json:"action"`
		Box    string `json:"box"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in) != nil {
		jsonError(w, 400, "invalid resolution request")
		return
	}
	svc := s.hostResolver()
	if in.Action == "readmit" {
		ref, b, err := svc.Directory.Resolve(r.Context(), in.Box)
		if err != nil {
			writeClaimResponseError(w, err)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"box": ref, "enrollment": b.Enrollment, "revision": b.QuarantineRevision, "loss_ids": b.LossIDs})
		return
	}
	if in.Action != "declare-lost" {
		jsonError(w, 400, "invalid resolution action")
		return
	}
	inspected, err := svc.Inspect(r.Context(), actor, r.PathValue("host"), in.Box)
	if err != nil {
		writeClaimResponseError(w, err)
		return
	}
	json.NewEncoder(w).Encode(inspected)
}
func (s *Server) handleAPIHostResolve(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.hostClaimOperator(w, r)
	if !ok {
		return
	}
	var in struct {
		Action     string               `json:"action"`
		Submission hostfence.Submission `json:"submission"`
		Box        string               `json:"box"`
		Enrollment string               `json:"enrollment"`
		Revision   uint64               `json:"revision"`
		LossIDs    []string             `json:"loss_ids"`
	}
	var raw json.RawMessage
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if decoder.Decode(&raw) != nil || json.Unmarshal(raw, &in) != nil {
		jsonError(w, 400, "invalid resolution request")
		return
	}
	if in.Action == "reset-wake-retry" {
		if decoder.Decode(new(any)) != io.EOF {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.handleHostWakeRetryReset(w, r, actor, raw)
		return
	}
	// This service changes claim roots; an ordinary app permit is not its
	// authority. Refuse before acceptance or quarantine until the owning
	// lifecycle protocol supplies a scoped writer.
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, claimHostResolveUnsupportedMsg)
		return
	}
	svc := s.hostResolver()
	if in.Action == "readmit" {
		if err := svc.Readmit(r.Context(), in.Box, in.Enrollment, in.Revision, in.LossIDs); err != nil {
			jsonError(w, 409, err.Error())
			return
		}
	} else if in.Action == "declare-lost" {
		if _, err := svc.Declare(r.Context(), actor, r.PathValue("host"), in.Submission); err != nil {
			jsonError(w, 409, err.Error())
			return
		}
	} else {
		jsonError(w, 400, "invalid resolution action")
		return
	}
	json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}
