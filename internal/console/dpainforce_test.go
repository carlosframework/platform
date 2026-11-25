package console

import (
	"testing"
	"time"
)

func TestDPAInForce(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	past := now.Add(-48 * time.Hour)
	future := now.Add(48 * time.Hour)
	ago := func(d time.Duration) *time.Time { v := now.Add(-d); return &v }
	day := 24 * time.Hour

	doc := func(id int64, eff *time.Time, notice bool) LegalDocument {
		return LegalDocument{ID: id, Kind: "dpa", Version: "v", EffectiveAt: eff, NeedsNotice: notice}
	}
	pp := func(t time.Time) *time.Time { return &t }

	delivered := func(m map[int64]*time.Time) noticeLookup {
		return func(documentID, accountID int64) *time.Time { return m[documentID] }
	}

	tests := []struct {
		name        string
		acceptedDoc int64
		docs        []LegalDocument
		notified    noticeLookup
		wantInForce int64
		wantPending int64 // 0 means nil
	}{
		{"accepted is newest", 1, []LegalDocument{doc(1, pp(past), true)}, nil, 1, 0},
		{"later, no notice needed, effective passed", 1,
			[]LegalDocument{doc(1, pp(past), false), doc(2, pp(past), false)}, nil, 2, 0},
		{"later needs notice, none delivered", 1,
			[]LegalDocument{doc(1, pp(past), true), doc(2, pp(past), true)}, delivered(nil), 1, 2},
		{"nil lookup counts as none delivered", 1,
			[]LegalDocument{doc(1, pp(past), true), doc(2, pp(past), true)}, nil, 1, 2},
		{"delivered 29 days ago", 1,
			[]LegalDocument{doc(1, pp(past), true), doc(2, pp(past), true)},
			delivered(map[int64]*time.Time{2: ago(29 * day)}), 1, 2},
		{"delivered exactly 30 days ago, effective passed", 1,
			[]LegalDocument{doc(1, pp(past), true), doc(2, pp(past), true)},
			delivered(map[int64]*time.Time{2: ago(30 * day)}), 2, 0},
		{"delivered 30 days ago, effective in future", 1,
			[]LegalDocument{doc(1, pp(past), true), doc(2, pp(future), true)},
			delivered(map[int64]*time.Time{2: ago(30 * day)}), 1, 2},
		{"three versions, only v2 qualifies", 1,
			[]LegalDocument{doc(1, pp(past), true), doc(2, pp(past), false), doc(3, pp(future), false)},
			nil, 2, 3},
		{"three versions out of order, only v2 qualifies", 1,
			[]LegalDocument{doc(3, pp(future), false), doc(1, pp(past), true), doc(2, pp(past), false)},
			nil, 2, 3},
		{"newer qualifying version hides the older pending one", 1,
			[]LegalDocument{doc(1, pp(past), true), doc(2, pp(past), true), doc(3, pp(past), false)},
			nil, 3, 0},
		{"v2 qualifies and v3 is pending", 1,
			[]LegalDocument{doc(1, pp(past), true), doc(2, pp(past), false), doc(3, pp(past), true)},
			nil, 2, 3},
		{"qualifying later version listed before the accepted one", 1,
			[]LegalDocument{doc(2, pp(past), false), doc(1, pp(past), true)}, nil, 2, 0},
		{"pending and qualifying listed before the accepted one", 1,
			[]LegalDocument{doc(3, pp(past), true), doc(2, pp(past), false), doc(1, pp(past), true)},
			nil, 2, 3},
		{"accepted v2 during v2's notice period", 2,
			[]LegalDocument{doc(1, pp(past), true), doc(2, pp(past), true)}, nil, 2, 0},
		{"earlier documents are ignored", 2,
			[]LegalDocument{doc(1, pp(past), false), doc(2, pp(past), true)}, nil, 2, 0},
		{"nil effective_at never qualifies", 1,
			[]LegalDocument{doc(1, pp(past), false), doc(2, nil, false)}, nil, 1, 2},
		{"other kinds are ignored", 1,
			[]LegalDocument{doc(1, pp(past), false),
				{ID: 2, Kind: "terms", EffectiveAt: pp(past)}}, nil, 1, 0},
		{"accepted document missing, later qualifies", 5,
			[]LegalDocument{doc(6, pp(past), false), doc(7, pp(future), false)}, nil, 6, 7},
		{"accepted document missing, none qualifies", 5,
			[]LegalDocument{doc(6, pp(future), false)}, nil, 5, 6},
		{"accepted document missing, no later documents", 5, nil, nil, 5, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			acc := DPAAcceptance{AccountID: 9, DocumentID: tc.acceptedDoc}
			got := dpaInForce(acc, tc.docs, tc.notified, now)
			if got.ID != tc.wantInForce {
				t.Errorf("dpaInForce ID = %d, want %d", got.ID, tc.wantInForce)
			}
			pend := dpaPending(acc, tc.docs, tc.notified, now)
			switch {
			case tc.wantPending == 0 && pend != nil:
				t.Errorf("dpaPending = %d, want nil", pend.ID)
			case tc.wantPending != 0 && pend == nil:
				t.Errorf("dpaPending = nil, want %d", tc.wantPending)
			case pend != nil && pend.ID != tc.wantPending:
				t.Errorf("dpaPending ID = %d, want %d", pend.ID, tc.wantPending)
			}
		})
	}
}
