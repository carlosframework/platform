package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/registry"
)

// COPY: these refusals await the controller's copy review.
var errManagedEnrolForbidden = errors.New("enrolment token is invalid or unavailable")

const managedEnrolInvalid = "invalid enrolment report"
const managedEnrolRetry = "too many enrolment requests. try again later"

type managedEnrolRequest struct {
	Token          string `json:"token"`
	DataDirEmpty   bool   `json:"data_dir_empty"`
	DataDirEntries int    `json:"data_dir_entries"`
}
type managedEnrolReply struct {
	Fleet       string                 `json:"fleet"`
	Label       string                 `json:"label"`
	TunnelURL   string                 `json:"tunnel_url"`
	TunnelToken string                 `json:"tunnel_token"`
	Credentials fleetstore.Credentials `json:"credentials"`
	Joining     bool                   `json:"joining"`
}

func (s *Server) handleManagedEnrol(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	now := time.Now().UTC()
	if !s.cli.managedEnrolIP.allow(s.clientIP(r), now) || !s.cli.managedEnrolGlobal.allow("deployment", now) {
		w.Header().Set("Retry-After", "60")
		jsonError(w, 429, managedEnrolRetry)
		return
	}
	var wire struct {
		Token   string `json:"token"`
		Empty   *bool  `json:"data_dir_empty"`
		Entries *int   `json:"data_dir_entries"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	var extra any
	if dec.Decode(&wire) != nil || dec.Decode(&extra) != io.EOF || wire.Empty == nil || wire.Entries == nil || *wire.Entries < 0 {
		jsonError(w, 400, managedEnrolInvalid)
		return
	}
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, errManagedHostClaim.Error())
		return
	}
	reply, err := s.enrolManagedBox(r.Context(), managedEnrolRequest{Token: wire.Token, DataDirEmpty: *wire.Empty, DataDirEntries: *wire.Entries}, now)
	if err != nil {
		jsonError(w, 403, errManagedEnrolForbidden.Error())
		return
	}
	writeJSON(w, http.StatusOK, reply)
}

func (s *Server) enrolManagedBox(ctx context.Context, in managedEnrolRequest, now time.Time) (managedEnrolReply, error) {
	refused := func() (managedEnrolReply, error) { return managedEnrolReply{}, errManagedEnrolForbidden }
	if s.cfg.HostClaim || in.DataDirEntries < 0 || !managedHashRE.MatchString(in.Token) || now.UnixNano() <= 0 {
		return refused()
	}
	digest := sha256.Sum256([]byte(in.Token))
	hash := hex.EncodeToString(digest[:])
	boxes, err := managedLoadBoxes(ctx, s.store.db, `WHERE json_extract(CAST(launch AS TEXT),'$.EnrolHash')=? AND json_extract(CAST(launch AS TEXT),'$.EnrolHash') != ''`, hash)
	if err != nil || len(boxes) != 1 {
		return refused()
	}
	defer s.lockFleet(boxes[0].Fleet)()
	b, err := s.loadManagedBox(ctx, boxes[0])
	if err != nil || b.EnrolHash != hash || !b.EnrolUsedAt.IsZero() || (b.State != "launching" && b.State != "booting") || b.LaunchStartedAt.IsZero() || now.Before(b.LaunchStartedAt) || !now.Before(b.EnrolExpires) {
		return refused()
	}
	if !in.DataDirEmpty || in.DataDirEntries != 0 {
		next := b
		next.EnrolUsedAt = now
		next.State = "failed"
		next.LastError = "data directory not empty"
		next.NextCleanupAt = time.Time{}
		_ = s.saveManagedBox(ctx, b, next, now)
		s.wakeManagedFleets()
		return refused()
	}
	if s.cfg.TunnelHost == "" {
		return refused()
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return refused()
	}
	fleet, err := reg.GetFleet(b.Fleet)
	if err != nil || fleet == nil || !fleet.Managed || fleet.Account != b.Account || fleet.Bucket != b.Storage.Bucket {
		return refused()
	}
	// History admission precedes both the durable claim and active authority.
	if err = s.admitManagedHistory(ctx, *fleet, b.Label); err != nil {
		return refused()
	}
	token, tokenHash, err := mintFleetToken()
	if err != nil {
		return refused()
	}
	claimed := b
	claimed.EnrolUsedAt = now
	claimed.EnrolDrainStart = now.UnixNano()
	if err = s.saveManagedBox(ctx, b, claimed, now); err != nil {
		return refused()
	}
	// The SQL CAS includes unused claim, exact launch bytes (hash and expiry),
	// and state. Only its winner may open credentials or insert authority.
	b, err = s.loadManagedBox(ctx, b)
	if err != nil {
		s.wakeManagedFleets()
		return refused()
	}
	fail := func() (managedEnrolReply, error) {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), managedCallTimeout)
		defer cancel()
		_ = s.failManagedBoxHeld(cleanup, b, "managed_enrolment_incomplete", now)
		s.wakeManagedFleets()
		return refused()
	}
	credentials, err := s.openManagedEnrolCredentials(ctx, b.Fleet, b.Account)
	if err != nil {
		return fail()
	}
	if err = reg.AddManagedFleetBox(registry.FleetBox{Fleet: b.Fleet, Label: b.Label, TokenHash: tokenHash, Status: "active", AddedAt: now.Unix()}, b.EnrolDrainStart); err != nil {
		return fail()
	}
	next := b
	next.State = "enrolled"
	if err = s.saveManagedBox(ctx, b, next, now); err != nil {
		return fail()
	}
	s.wakeManagedFleets()
	return managedEnrolReply{Fleet: b.Fleet, Label: b.Label, TunnelURL: "https://" + s.cfg.TunnelHost, TunnelToken: token, Credentials: credentials, Joining: true}, nil
}
