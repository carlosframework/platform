package host

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/registry"
)

// unitInputsBody is the body UnitInputs puts on the wire for rt, read off
// the request the client really sends.
func unitInputsBody(t *testing.T, rt registry.Route) []byte {
	t.Helper()
	got := make(chan []byte, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request: %v", err)
		}
		got <- body
		// An older root's answer for a route it does not serve: the test
		// reads only what was sent.
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	client := &ClaimRoleRootClient{Socket: "unused", Dial: func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}
	_, _ = client.UnitInputs(t.Context(), rt)
	select {
	case body := <-got:
		return body
	default:
		t.Fatal("UnitInputs sent no request")
		return nil
	}
}

// A claim host never sends process sizes to root (#1743, Review C round 1):
// a policy recorded before host claims were armed keeps its process_sizes,
// and root's claim launch decodes the request strictly, so an older root
// would refuse the whole launch over a key it does not know. The request
// built from a row with process sizes is the request built from the same
// row without them, byte for byte.
func TestClaimUnitInputsCarriesNoProcessSizes(t *testing.T) {
	plain := registry.Route{Host: "shop-a.example.com", Kind: "instance", Account: "acme", App: "shop",
		EgressAllow: "api.example.com:443", Size: "12g", PolicyExpiresAt: "1900000000"}
	sized := plain
	sized.ProcessSizes = "mail-jobs=8g,sidekiq=12g"

	want := unitInputsBody(t, plain)
	got := unitInputsBody(t, sized)
	if !bytes.Equal(got, want) {
		t.Fatalf("a row with process sizes changed the claim launch request:\n got %s\nwant %s", got, want)
	}
	for _, key := range []string{"ProcessSizes", "process_sizes", "sidekiq"} {
		if bytes.Contains(got, []byte(key)) {
			t.Fatalf("the claim launch request carries %q: %s", key, got)
		}
	}
	// The request is still the inputs request for this row, and nothing
	// else of the row was dropped.
	q, err := hostbox.DecodeRoleLaunchRequest(bytes.NewReader(got))
	if err != nil {
		t.Fatal(err)
	}
	if q.Op != hostbox.RoleLaunchInputs || q.Route == nil || *q.Route != plain {
		t.Fatalf("request = %+v", q)
	}
	// The caller's row is its own: only the request's copy is cleared.
	if sized.ProcessSizes != "mail-jobs=8g,sidekiq=12g" {
		t.Fatalf("the caller's row was changed: %q", sized.ProcessSizes)
	}
}
