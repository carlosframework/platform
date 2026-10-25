// The edge reference code API — what an app's owner asks when a visitor
// reads out the code from a block page. The code carries the rule, the tier
// and the minute, sealed with the deployment's mesh key, so this answers even
// when the full request record was sampled away; when the record survives it
// comes back too. It sits behind the logs door's gate for the same reason it
// reads the same data: whoever may read an app's logs may read its edge
// records, and no one else learns anything about a code.
package console

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/edgeguard"
	"github.com/carlosframework/platform/internal/reqrec"
)

// apiEdgeRef is the wire shape of one explained code. The seal's fields
// (code, sealed, verified, at, tier, rule_hash) are always there: they come
// from the code itself, so they tell the owner which rule fired and when
// whatever happened to the record. Sealed says whether the edge sealed the
// code at all; an unsealed code is never verified, so the two together tell
// "not checkable" from "checked and genuine". Rule and Group name the
// catalogue rule behind rule_hash, and are left out when the catalogue has
// no rule of that hash and tier (a tenant's own rule, or a rule from another
// catalogue version). RecordStatus says what happened to the record:
//
//	found        Record is the edge record carrying this code
//	absent       the logs were read and hold no such record (sampled away,
//	             evicted from the box's buffer, or past retention)
//	unavailable  the logs could not be read (store outage, a bad chunk);
//	             asking again later may find it
type apiEdgeRef struct {
	Code         string         `json:"code"`
	Sealed       bool           `json:"sealed"`
	Verified     bool           `json:"verified"`
	At           time.Time      `json:"at"`
	Tier         string         `json:"tier"`
	RuleHash     string         `json:"rule_hash"`
	Rule         string         `json:"rule,omitempty"`
	Group        string         `json:"group,omitempty"`
	RecordStatus string         `json:"record_status"`
	Record       *applog.Record `json:"record"`
}

// handleAPIEdgeRef answers GET /api/cli/apps/{account}/{app}/edge-refs/{code}.
// A malformed code and a forged one are the instance gate's own 404, so the
// answer never confirms that a code was looked at.
func (s *Server) handleAPIEdgeRef(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	cur, next := s.edgeProofKeys(r.Context())
	var keys [][]byte
	for _, k := range [][]byte{cur, next} {
		if len(k) > 0 {
			keys = append(keys, k)
		}
	}
	code := r.PathValue("code")
	ref, err := reqrec.ParseRef(code, keys...)
	if err != nil {
		// ErrBadRef and ErrForgedRef alike: the gate's own 404.
		http.NotFound(w, r)
		return
	}
	// ParseRef accepted it, so it has a canonical form: the spelling the edge
	// wrote into the record, look-alike letters folded.
	canon, err := reqrec.CanonicalRef(code)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	// The code names its own minute, so the read is three minutes of one
	// stream rather than a walk of the retention window. The slack on each
	// side covers clock skew between the box that minted the code and the
	// one that shipped the record.
	recs, _, err := applog.ReadWindow(ctx, s.cfg.Releases, acct.Sqid, app, applog.Filter{
		Since:  ref.At.Add(-time.Minute),
		Until:  ref.At.Add(2 * time.Minute),
		Stream: applog.StreamEdge,
		Fields: map[string]string{"ref": canon},
	}, 1000)
	resp := apiEdgeRef{
		Code:         canon,
		Sealed:       ref.Sealed,
		Verified:     ref.Verified,
		At:           ref.At,
		Tier:         ref.Tier.String(),
		RuleHash:     fmt.Sprintf("%08x", ref.RuleHash),
		RecordStatus: "absent",
	}
	// The hash is 32 bits, so a rule only counts as the code's when its tier
	// is the code's tier too; a chance collision across tiers names nothing.
	if rule, ok := edgeguard.RuleByHash(ref.RuleHash); ok && rule.Tier == ref.Tier {
		resp.Rule, resp.Group = rule.ID, rule.Group
	}
	switch {
	case err != nil:
		// The code still explains itself; a failed read must not take that
		// away (spec §7: a block stays explainable when its record is lost).
		log.Printf("console: api edge ref %s/%s: %v", acct.Sqid, app, err)
		resp.RecordStatus = "unavailable"
	case len(recs) > 0:
		resp.Record = &recs[0]
		resp.RecordStatus = "found"
	}
	writeJSON(w, http.StatusOK, resp)
}
