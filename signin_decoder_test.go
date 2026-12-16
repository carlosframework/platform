package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestSigninDecoderContract: the sign-in gate's record-to-CLI contract
// (#852, spec §22 item 3; plan Task 15) through the real decoder, the list's
// and the get's: the console's six answers (TestSigninViewsContract), and an
// older console's with only gated, which decodes to no gate_kind and no
// signin_state, so the CLI reads a gated host as a password gate, as today.
func TestSigninDecoderContract(t *testing.T) {
	const host = "shop.k3v9qzt.apps.example.test"
	for _, c := range []struct {
		name, fields      string
		gated             bool
		kind, signinState string
	}{
		{"a password gate, no row", `"gated":true,"gate_kind":"password","signin_state":""`, true, "password", ""},
		{"a pending set", `"gated":true,"gate_kind":"password","signin_state":"pending"`, true, "password", "pending"},
		{"on", `"gated":true,"gate_kind":"signin","signin_state":"on"`, true, "signin", "on"},
		{"on, with a cause", `"gated":true,"gate_kind":"signin","signin_state":"on"`, true, "signin", "on"},
		{"a pending clear", `"gated":true,"gate_kind":"signin","signin_state":"pending"`, true, "signin", "pending"},
		{"off", `"gated":false,"gate_kind":"","signin_state":"off"`, false, "", "off"},
		{"an older console", `"gated":true`, true, "", ""},
	} {
		rec := `{"host":"` + host + `","channel":"stable",` + c.fields + `}`
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/api/cli/apps/bab/shop/instances" {
				_, _ = w.Write([]byte(`{"instances":[` + rec + `],"truncated":false,"total":1}`))
				return
			}
			_, _ = w.Write([]byte(rec))
		}))
		s := newTestSession(ts.URL)
		list, _, _, err := s.instanceList(context.Background(), apiAcct{Seg: "bab"}, "shop", "", "")
		if err != nil || len(list) != 1 {
			t.Fatalf("%s: list %v %v", c.name, list, err)
		}
		got, found, err := s.instanceGet(context.Background(), apiAcct{Seg: "bab"}, "shop", host)
		if err != nil || !found {
			t.Fatalf("%s: get %v %v", c.name, found, err)
		}
		ts.Close()
		for door, r := range map[string]apiInstanceRecord{"list": list[0], "get": got} {
			if r.Gated == nil || *r.Gated != c.gated || r.GateKind != c.kind || r.SigninState != c.signinState {
				t.Errorf("%s: %s decoded gated %v gate_kind %q signin_state %q", c.name, door, r.Gated, r.GateKind, r.SigninState)
			}
		}
	}
}
