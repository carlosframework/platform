package console

import "time"

// dpaNoticePeriod is how long a notice must have been delivered before a
// version that needs notice applies to an account (spec §3.5).
const dpaNoticePeriod = 30 * 24 * time.Hour

// noticeLookup returns when the notice for a document was first delivered
// to at least one owner of the account, or nil if it has not been.
type noticeLookup func(documentID, accountID int64) (deliveredAt *time.Time)

// dpaQualifies reports whether a later document d has taken effect for the
// account: effective by now, and either no notice is needed or the notice
// was delivered at least 30 days ago.
func dpaQualifies(d LegalDocument, accountID int64, notified noticeLookup, now time.Time) bool {
	if d.EffectiveAt == nil || d.EffectiveAt.After(now) {
		return false
	}
	if !d.NeedsNotice {
		return true
	}
	if notified == nil {
		return false
	}
	deliveredAt := notified(d.ID, accountID)
	return deliveredAt != nil && !deliveredAt.After(now.Add(-dpaNoticePeriod))
}

// dpaInForce returns the DPA version in force for an account that accepted
// accepted: the newest dpa document at or after the accepted one that is
// the accepted one or qualifies (spec §3.5). docs may be in any order. If
// the accepted document is missing from docs and nothing later qualifies,
// it returns a zero document carrying the accepted ID.
func dpaInForce(accepted DPAAcceptance, docs []LegalDocument, notified noticeLookup, now time.Time) LegalDocument {
	best := LegalDocument{ID: accepted.DocumentID}
	for _, d := range docs {
		if d.Kind != "dpa" || d.ID < accepted.DocumentID || d.ID < best.ID {
			continue
		}
		// The accepted document competes by ID like any other, but needs no
		// qualification.
		if d.ID == accepted.DocumentID || dpaQualifies(d, accepted.AccountID, notified, now) {
			best = d
		}
	}
	return best
}

// dpaPending returns the newest dpa document strictly newer than the one in
// force that does not apply yet, for the pane's "applies from" line, or nil.
func dpaPending(accepted DPAAcceptance, docs []LegalDocument, notified noticeLookup, now time.Time) *LegalDocument {
	inForce := dpaInForce(accepted, docs, notified, now).ID
	var pending *LegalDocument
	for i := range docs {
		d := docs[i]
		if d.Kind != "dpa" || d.ID <= inForce {
			continue
		}
		if dpaQualifies(d, accepted.AccountID, notified, now) {
			continue
		}
		if pending == nil || d.ID > pending.ID {
			pending = &d
		}
	}
	return pending
}
