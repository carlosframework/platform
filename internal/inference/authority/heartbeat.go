package authority

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/inference"
)

// The heartbeat's write gaps (§7.2, §10): a changed heartbeat waits until
// HeartbeatMinGap has passed since the last write, and an unchanged one
// is written again once HeartbeatMaxGap has.
const (
	HeartbeatMinGap = time.Minute
	HeartbeatMaxGap = 10 * time.Minute
)

// HeartbeatKey is box's heartbeat key in the deployment bucket.
func HeartbeatKey(box string) string { return HeartbeatPrefix + box + ".json" }

// Heartbeat is §7.2's control/inference-ack/<box>.json, plus the additive
// credits_refused (R3). It is unsigned and display only: the console
// prints it, and nothing reads it as an input to money. The per-account
// maps are keyed by account.
type Heartbeat struct {
	V   int    `json:"v"` // 1
	Box string `json:"box"`
	// ReadAt is the last successful read of Key, on the lease clock (the
	// clock sampled before that read's GET); zero if there has been none.
	ReadAt            time.Time `json:"read_at"`
	AuthorityRevision uint64    `json:"authority_revision"` // the held object's; 0 if none
	// CreditsApplied and CreditsRefused are the credit ids applied or
	// refused in the last 90 days, sorted, by account.
	CreditsApplied       map[string][]string         `json:"credits_applied"`
	CreditsRefused       map[string][]string         `json:"credits_refused,omitempty"`
	Balances             map[string]HeartbeatBalance `json:"balances"`
	OpenGrants           map[string]int              `json:"open_grants"`
	AtHoldSettlements24h int                         `json:"at_hold_settlements_24h"`
	// AuthorityError is a "; "-joined list of "<code>: <detail>", the codes
	// being the Code* constants, each at most once. A detail is fixed text
	// plus counts, never an account, an app or a label. "" when all is well.
	AuthorityError string    `json:"authority_error"`
	WrittenAt      time.Time `json:"written_at"`
}

// HeartbeatBalance is one account's currency and available balance (its
// balance less its open holds).
type HeartbeatBalance struct {
	Currency  string          `json:"currency"`
	Available inference.Micro `json:"available,string"` // integer micro-units as a decimal string (preflight F4)
}

// DecodeHeartbeat decodes the heartbeat read from key (plan 4). It
// refuses a key that is not HeartbeatKey of a valid box label, a body
// whose v is not 1, and one whose box is not the key's label: a box owns
// its own key, so a body naming another box was not written by it.
func DecodeHeartbeat(key string, raw []byte) (Heartbeat, error) {
	box, ok := strings.CutPrefix(key, HeartbeatPrefix)
	if ok {
		box, ok = strings.CutSuffix(box, ".json")
	}
	if !ok || !ValidBoxLabel(box) {
		return Heartbeat{}, fmt.Errorf("authority: heartbeat key %q is not %s<box>.json", key, HeartbeatPrefix)
	}
	var hb Heartbeat
	if err := json.Unmarshal(raw, &hb); err != nil {
		return Heartbeat{}, fmt.Errorf("authority: heartbeat %s: %w", key, err)
	}
	switch {
	case hb.V != 1:
		return Heartbeat{}, fmt.Errorf("authority: heartbeat %s: version %d, want 1", key, hb.V)
	case hb.Box != box:
		return Heartbeat{}, fmt.Errorf("authority: heartbeat %s names box %q", key, hb.Box)
	}
	return hb, nil
}

// heartbeat builds this tick's heartbeat and writes it when it is due
// (heartbeatDue). It runs at the end of every tick, whatever the read
// outcome, with r.mu held, and never takes heldMu. A failed write is
// logged and the next tick tries again.
//
// Its I/O is one HeartbeatFacts call (stateTimeout) and one write
// (writeTimeout for the write as a whole, a conflict's GET and second
// PUT included).
func (r *Reader) heartbeat(ctx context.Context, now time.Time) {
	if ctx.Err() != nil { // the Reader is stopping
		return
	}
	hb := r.buildHeartbeat(ctx, now)
	content, err := json.Marshal(hb) // read_at and written_at zeroed: the content key
	if err != nil {
		r.logf("authority: heartbeat: %v", err)
		return
	}
	if !r.heartbeatDue(content, now) {
		return
	}
	if s := r.snap.Load(); s != nil {
		hb.ReadAt = s.lastOK.UTC()
	}
	hb.WrittenAt = now.UTC()
	body, err := json.Marshal(hb)
	if err != nil {
		r.logf("authority: heartbeat: %v", err)
		return
	}
	if err := r.writeHeartbeat(ctx, body); err != nil {
		r.logf("authority: heartbeat: %v", err)
		return
	}
	r.hbWrote, r.hbLastWrite, r.hbContent = true, now, content
}

// heartbeatDue is the write rule: nothing written yet; or the content
// differs from the last written and HeartbeatMinGap has passed; or
// HeartbeatMaxGap has passed. The gaps run from the last write that
// landed, so a failed write is tried again on the next tick.
func (r *Reader) heartbeatDue(content []byte, now time.Time) bool {
	if !r.hbWrote {
		return true
	}
	gap := now.Sub(r.hbLastWrite)
	return gap >= HeartbeatMaxGap || gap >= HeartbeatMinGap && string(content) != string(r.hbContent)
}

// buildHeartbeat is this tick's heartbeat with read_at and written_at
// zero. When HeartbeatFacts fails, the per-account maps are the last good
// facts' and the error gains facts_failed.
func (r *Reader) buildHeartbeat(ctx context.Context, now time.Time) Heartbeat {
	sctx, cancel := context.WithTimeout(ctx, stateTimeout)
	f, ferr := r.state.HeartbeatFacts(sctx, now)
	cancel()
	if ferr != nil {
		r.logf("authority: heartbeat facts: %v", ferr)
	} else {
		r.hbFacts = f
	}
	s := r.snap.Load()
	hb := Heartbeat{
		V:                    1,
		Box:                  r.box,
		AuthorityRevision:    s.revision(),
		CreditsApplied:       cloneIDs(r.hbFacts.CreditsApplied),
		CreditsRefused:       cloneIDs(r.hbFacts.CreditsRefused),
		Balances:             make(map[string]HeartbeatBalance, len(r.hbFacts.Balances)),
		OpenGrants:           maps.Clone(r.hbFacts.OpenGrants),
		AtHoldSettlements24h: r.hbFacts.AtHoldSettlements24h,
		AuthorityError:       r.authorityError(s, now, ferr != nil),
	}
	for acct, b := range r.hbFacts.Balances {
		hb.Balances[acct] = HeartbeatBalance{Currency: b.Currency, Available: b.Available}
	}
	if hb.CreditsApplied == nil {
		hb.CreditsApplied = map[string][]string{}
	}
	if len(hb.CreditsRefused) == 0 {
		hb.CreditsRefused = nil // omitted (R3: additive)
	}
	if hb.OpenGrants == nil {
		hb.OpenGrants = map[string]int{}
	}
	return hb
}

// cloneIDs copies an id map and its lists.
func cloneIDs(m map[string][]string) map[string][]string {
	if m == nil {
		return nil
	}
	out := make(map[string][]string, len(m))
	for k, ids := range m {
		out[k] = slices.Clone(ids)
	}
	return out
}

// readCodes are the codes a tick's read and candidate record, which
// authority_error lists in the order recorded.
var readCodes = map[string]bool{
	CodeNoObject: true, CodeReadFailed: true, CodeUnverifiable: true,
	CodeExpired: true, CodeRollback: true, CodeStateFailed: true,
}

// codeDetail is each code's fixed detail. None names an account, an app
// or a label, and none quotes an error's text, which can (preflight F17).
var codeDetail = map[string]string{
	CodeWrongBox:       "the authority object names another gateway box",
	CodeNoObject:       "no authority object in the bucket",
	CodeReadFailed:     "the authority object could not be read",
	CodeUnverifiable:   "the authority object did not verify",
	CodeExpired:        "the authority object has expired",
	CodeRollback:       "the authority object's revision is below one already seen",
	CodeStateFailed:    "the gateway database could not check or record the revision",
	CodeLeaseLapsed:    "no successful read within the 15-minute lease",
	CodeRestorePending: "a restored gateway database awaits confirmation",
	CodeFactsFailed:    "the gateway database could not report balances and credits",
}

// authorityError is authority_error for the held state s at now: wrong_box;
// then this tick's read codes, in the order recorded; then lease_lapsed or
// expired from Serving (and a candidate commit refused for lapse); then
// restore_pending; then fold_failed; then facts_failed. Each code appears
// once, at its first position (preflight F18).
func (r *Reader) authorityError(s *snapshot, now time.Time, factsFailed bool) string {
	var parts []string
	listed := map[string]bool{}
	add := func(code, detail string) {
		if !listed[code] {
			listed[code] = true
			parts = append(parts, code+": "+detail)
		}
	}
	serving := r.servingOf(s, now)
	if errors.Is(serving, ErrWrongBox) {
		detail := codeDetail[CodeWrongBox]
		if s.v.obj.GatewayBox == "" {
			detail = "the authority object names no gateway box"
		}
		add(CodeWrongBox, detail)
	}
	for _, c := range r.codes {
		if readCodes[c.Code] {
			add(c.Code, codeDetail[c.Code])
		}
	}
	switch {
	case errors.Is(serving, ErrExpired):
		add(CodeExpired, codeDetail[CodeExpired])
	case errors.Is(serving, ErrLeaseLapsed):
		add(CodeLeaseLapsed, codeDetail[CodeLeaseLapsed])
	}
	for _, code := range []string{CodeLeaseLapsed, CodeRestorePending} {
		for _, c := range r.codes {
			if c.Code == code {
				add(code, codeDetail[code])
			}
		}
	}
	for _, c := range r.codes {
		if c.Code == CodeFoldFailed {
			add(CodeFoldFailed, foldDetail(c.Err))
		}
	}
	if factsFailed {
		add(CodeFactsFailed, codeDetail[CodeFactsFailed])
	}
	return strings.Join(parts, "; ")
}

// foldDetail is fold_failed's detail: the pass's counts.
func foldDetail(err error) string {
	var ff *foldFailure
	if !errors.As(err, &ff) {
		return "the fold pass failed"
	}
	d := fmt.Sprintf("%d accounts and %d credits failed", ff.accounts, ff.credits)
	if ff.outOfTime {
		d += ", and the pass ran out of time"
	}
	return d
}

// writeHeartbeat writes body to this box's key: one PUT against the ETag
// of this Reader's last write ("" before the first, which creates). A
// conflict, a foreign write or a key already present on the first write,
// costs one GET for the current ETag and one more PUT. Unlike the relay's
// WriteHeartbeat it does not GET before every PUT, so a write is one
// request (§10).
func (r *Reader) writeHeartbeat(ctx context.Context, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	key := HeartbeatKey(r.box)
	etag, err := r.bucket.Put(ctx, key, body, r.hbETag)
	if errors.Is(err, ErrConflict) {
		_, cur, _, gerr := r.bucket.GetIfChanged(ctx, key, "")
		switch {
		case errors.Is(gerr, os.ErrNotExist):
			cur = "" // gone since: create it
		case gerr != nil:
			return fmt.Errorf("read %s after a conflict: %w", key, gerr)
		}
		etag, err = r.bucket.Put(ctx, key, body, cur)
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", key, err)
	}
	r.hbETag = etag
	return nil
}
