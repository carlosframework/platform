package console

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/release"
)

type WakeRetryResetDoor struct {
	Claims      release.Store
	Authority   func(context.Context) error
	StopAttempt func(context.Context, hostclaim.Observed, hostclaim.WakeRetryAttempt) error
	NewID       func() string
}
type wakeResetRequest struct {
	Action      string `json:"action"`
	Incarnation string `json:"incarnation"`
	Episode     string `json:"episode"`
	RequestID   string `json:"request_id"`
}

func (d *WakeRetryResetDoor) reset(ctx context.Context, host, actor string, in wakeResetRequest) error {
	if d == nil || d.Claims == nil || d.Authority == nil || d.StopAttempt == nil || d.NewID == nil {
		return hostwrite.ErrUnavailable
	}
	if err := d.Authority(ctx); err != nil {
		return err
	}
	if actor == "" || in.Action != "reset-wake-retry" || in.Incarnation == "" || in.Episode == "" || in.RequestID == "" {
		return hostclaim.ErrWrongState
	}
	observed, err := hostclaim.Read(ctx, d.Claims, host)
	if err != nil {
		return err
	}
	if observed.Claim == nil || observed.Claim.Holder == nil || observed.Claim.Holder.Incarnation != in.Incarnation {
		return hostclaim.ErrWrongState
	}
	retry := observed.Claim.Holder.WakeRetry
	if retry == nil || retry.EpisodeID != in.Episode {
		return hostclaim.ErrWrongState
	}
	if retry.State == "attempting" {
		if retry.Attempt == nil {
			return hostclaim.ErrWrongState
		}
		if err = d.StopAttempt(ctx, observed, *retry.Attempt); err != nil {
			return err
		}
		fresh, err := hostclaim.Read(ctx, d.Claims, host)
		if err != nil {
			return err
		}
		if fresh.Claim == nil || fresh.Claim.Holder == nil || fresh.Claim.Holder.Incarnation != in.Incarnation {
			return hostclaim.ErrWrongState
		}
		r := fresh.Claim.Holder.WakeRetry
		if r == nil || r.EpisodeID != in.Episode || r.Attempt == nil || *r.Attempt != *retry.Attempt {
			return hostclaim.ErrWrongState
		}
		observed = fresh
	}
	audit, _ := json.Marshal(struct{ Actor, RequestID string }{actor, in.RequestID})
	_, err = hostclaim.Update(ctx, d.Claims, observed, hostclaim.ResetWakeRetry(hostclaim.WakeRetryReset{HolderIncarnation: in.Incarnation, ObservedEpisode: in.Episode, NewEpisodeID: d.NewID(), OperatorRequest: string(audit), AttemptSettled: true}))
	return err
}

func (s *Server) handleHostWakeRetryReset(w http.ResponseWriter, r *http.Request, actor string, raw json.RawMessage) {
	if len(raw) > 16<<10 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var in wakeResetRequest
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&in) != nil || decoder.Decode(new(any)) != io.EOF {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if s.cfg.WakeRetryReset == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if err := s.cfg.WakeRetryReset.reset(r.Context(), r.PathValue("host"), actor, in); err != nil {
		w.WriteHeader(http.StatusConflict)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
}
