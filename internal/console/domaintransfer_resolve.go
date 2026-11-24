package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/registrar"
)

// The operator's door for a transfer whose outcome the registrar never made
// definite (spec §12.4, builder check T6): POST
// /api/cli/system/domains/purchases/{id}/resolve {"outcome","note"}. A
// person on the store operator list only (apiSystemOperator, no ops-account
// owner fallback), closed to every service credential, not registered where
// buying is off, and audited. "completed" needs the domain's active record
// in our account (activeTransferRecord); its registration is what the
// purchase records.

// transferResolveCopy is the door's operator-facing answers, approved by delegation (Luna), 2026-11-22:
// docs/superpowers/specs/LUNA-COPY-RESULT-TRANSFERS-1.md.
var transferResolveCopy = map[string]string{
	"outcome":    `outcome must be "failed", "completed" or "refunded_outside"`,
	"notUnknown": "only a live transfer whose outcome is unknown can be resolved",
	"notRefused": "only a failed transfer whose refund the payment provider has refused at least three times can be resolved as refunded_outside",
	"notOurs":    "the registrar does not show this domain in our account, so it cannot be resolved as completed",
	"registrar":  "could not read the domain at the registrar; try again",
	"busy":       "could not record the resolution; try again",
}

// errTransferNotUnknown refuses a resolution of anything but a live transfer
// whose recorded registrar outcome is unknown and unresolved.
var errTransferNotUnknown = errors.New("console: transfer is not unknown")

const maxResolveNote = 500

func (s *Server) handleAPITransferResolve(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.apiSystemOperator(w, r)
	if !ok {
		return
	}
	if !s.domainPurchaseReady() {
		http.NotFound(w, r)
		return
	}
	var in struct {
		Outcome string `json:"outcome"`
		Note    string `json:"note"`
	}
	if !readJSONStrictLimit(w, r, &in, 8<<10) {
		return
	}
	if in.Outcome != transferResolvedFailed && in.Outcome != transferResolvedCompleted && in.Outcome != transferResolvedRefundedOutside {
		jsonError(w, http.StatusUnprocessableEntity, transferResolveCopy["outcome"])
		return
	}
	if len(in.Note) > maxResolveNote {
		in.Note = in.Note[:maxResolveNote]
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	p, status, msg := s.resolveTransfer(ctx, r.PathValue("id"), in.Outcome, addr, in.Note)
	if status != http.StatusOK {
		if status == http.StatusNotFound {
			http.NotFound(w, r)
			return
		}
		jsonError(w, status, msg)
		return
	}
	s.auditSystem(addr, "domain.transfer.resolve", fmt.Sprintf("purchase %s domain %s outcome %s note %q", p.ID, p.Domain, in.Outcome, in.Note))
	s.nudgePurchase(p.ID)
	writeJSON(w, http.StatusOK, map[string]string{"id": p.ID, "domain": p.Domain, "state": string(p.State), "resolution": in.Outcome})
}

// resolveTransfer records outcome, with the operator and their note, as
// the operator's resolution: "failed" or "completed" of an unknown
// transfer; "refunded_outside" of a failed transfer whose capture the
// provider has refused to refund refundRefusedOutsideAfter times, once the
// operator has refunded it another way. The answer is an HTTP status and,
// when not 200, its message.
func (s *Server) resolveTransfer(ctx context.Context, id, outcome, by, note string) (*DomainPurchase, int, string) {
	p, err := s.store.DomainPurchase(id)
	if err != nil {
		return nil, http.StatusServiceUnavailable, transferResolveCopy["busy"]
	}
	if p == nil || purchaseKindOf(p) != PurchaseKindTransfer {
		return nil, http.StatusNotFound, ""
	}
	if !transferResolvable(p, outcome) {
		return nil, http.StatusConflict, transferResolveRefusal(outcome)
	}
	var completed *registrar.Registered
	if outcome == transferResolvedCompleted {
		r, found, err := s.activeTransferRecord(ctx, p)
		if err != nil {
			log.Printf("console: transfer %s: resolve read: %v", p.ID, err)
			return nil, http.StatusBadGateway, transferResolveCopy["registrar"]
		}
		if !found {
			return nil, http.StatusConflict, transferResolveCopy["notOurs"]
		}
		completed = &r
	}
	err = s.purchaseMutation(ctx, p, func(ctx context.Context) error {
		if !transferResolvable(p, outcome) {
			return errTransferNotUnknown
		}
		return s.movePurchase(ctx, p, p.State, func(q *DomainPurchase) {
			if outcome == transferResolvedRefundedOutside {
				// The refund made another way, apart from the transfer's outcome.
				q.Facts.RefundedOutside, q.RefundedOutsideBy, q.RefundedOutsideNote = true, by, note
				return
			}
			q.Facts.Resolution, q.ResolvedBy, q.ResolutionNote = outcome, by, note
			if completed != nil {
				c := *completed
				q.Facts.Completed = &c
			}
		})
	})
	switch {
	case errors.Is(err, errTransferNotUnknown), errors.Is(err, ErrPurchaseStateMoved):
		return nil, http.StatusConflict, transferResolveRefusal(outcome)
	case err != nil:
		log.Printf("console: transfer %s: resolve: %v", p.ID, err)
		return nil, http.StatusServiceUnavailable, transferResolveCopy["busy"]
	}
	log.Printf("console: transfer %s: resolved %s by %s", p.ID, outcome, by)
	return p, http.StatusOK, ""
}

// activeTransferRecord is the domain's active (completed) record in our
// account, which a "completed" resolution records: the record named by the
// purchase's ref when it has one, else the only active one among the
// domain's records. Not Lookup: a domain retried after a failed transfer
// has several records, and Lookup answers only for a single one.
func (s *Server) activeTransferRecord(ctx context.Context, p *DomainPurchase) (registrar.Registered, bool, error) {
	var active []registrar.TransferStatus
	if ref := p.Facts.TransferRef; ref != "" {
		st, err := s.cfg.Registrar.TransferStatus(ctx, p.Domain, ref)
		if err != nil {
			return registrar.Registered{}, false, err
		}
		if st.Ref == ref && st.State == registrar.TransferCompleted {
			active = append(active, st)
		}
	} else {
		records, err := s.cfg.Registrar.TransferRecords(ctx, p.Domain)
		if err != nil {
			return registrar.Registered{}, false, err
		}
		for _, r := range records {
			if r.State == registrar.TransferCompleted {
				active = append(active, r)
			}
		}
	}
	if len(active) != 1 {
		return registrar.Registered{}, false, nil
	}
	r := active[0].Registered
	if r.Domain == "" {
		r.Domain = p.Domain
	}
	if r.Domain != p.Domain || r.RegistrarID == "" {
		return registrar.Registered{}, false, nil
	}
	return r, true, nil
}

// transferResolvable says whether p may take the operator's outcome now.
//   - "failed" or "completed": a transfer whose recorded outcome is unknown
//     and not yet resolved;
//   - "refunded_outside": a captured transfer that failed (at the registrar,
//     or by the operator's resolution of an unknown outcome) whose refund
//     the provider has refused refundRefusedOutsideAfter times in a row,
//     not already confirmed.
func transferResolvable(p *DomainPurchase, outcome string) bool {
	f := p.Facts
	if !purchaseLive(p.State) {
		return false
	}
	if outcome == transferResolvedRefundedOutside {
		return !f.RefundedOutside && effectiveRegistrar(f) == rFailed && f.Payment == pCaptured &&
			f.RefundReason == refundRefused && f.RefundRefusals >= refundRefusedOutsideAfter
	}
	return f.Registrar == rUnknown && f.Resolution == ""
}

func transferResolveRefusal(outcome string) string {
	if outcome == transferResolvedRefundedOutside {
		return transferResolveCopy["notRefused"]
	}
	return transferResolveCopy["notUnknown"]
}
