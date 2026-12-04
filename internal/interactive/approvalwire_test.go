package interactive

import (
	"encoding/json"
	"testing"
	"time"
)

// The passkey gate's wire changes are additive (interactive passkey gate
// spec §7.1): an Open or Status without the new fields marshals to the bytes
// it always did, and the new fields are optional both ways.
func TestApprovalWireIsAdditive(t *testing.T) {
	for _, c := range []struct {
		v    any
		want string
	}{
		{Status{State: StateWaiting}, `{"state":"waiting"}`},
		{Open{Schema: 1, Argv: []string{"sh"}, Term: "xterm", Cols: 80, Rows: 24}, `{"schema":1,"argv":["sh"],"term":"xterm","cols":80,"rows":24}`},
		{Open{Schema: 1, Process: "console", Term: "xterm", Cols: 80, Rows: 24, Approve: 1}, `{"schema":1,"process":"console","term":"xterm","cols":80,"rows":24,"approve":1}`},
		{Status{State: StateApproval, URL: "https://console.example/sessions/approve?code=WXYZ-2345", Code: "WXYZ-2345",
			Expires: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)},
			`{"state":"approval","url":"https://console.example/sessions/approve?code=WXYZ-2345","code":"WXYZ-2345","expires":"2026-12-03T10:00:00Z"}`},
	} {
		got, err := json.Marshal(c.v)
		if err != nil || string(got) != c.want {
			t.Errorf("Marshal(%+v) = %s, %v; want %s", c.v, got, err, c.want)
		}
	}
	// An old CLI's Open decodes with Approve 0; a new one carries it.
	var o Open
	if err := json.Unmarshal([]byte(`{"schema":1,"argv":["sh"],"term":"xterm","cols":80,"rows":24}`), &o); err != nil || o.Approve != 0 {
		t.Fatalf("old Open: %+v %v", o, err)
	}
	if err := json.Unmarshal([]byte(`{"schema":1,"argv":["sh"],"term":"xterm","cols":80,"rows":24,"approve":1}`), &o); err != nil || o.Approve != 1 {
		t.Fatalf("new Open: %+v %v", o, err)
	}
	var st Status
	if err := json.Unmarshal([]byte(`{"state":"owner-approval","url":"u","expires":"2026-12-03T10:00:00Z"}`), &st); err != nil ||
		st.State != StateOwnerApproval || st.URL != "u" || !st.Expires.Equal(time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("owner-approval Status: %+v %v", st, err)
	}
}
