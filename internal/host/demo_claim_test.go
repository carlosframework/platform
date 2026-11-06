package host

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
)

func TestDemoClaimWorkConsoleContract(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	id, _ := demobuild.NewJobID()
	work := democlaim.Work{ID: id, Demo: demo.Descriptor{ID: "AAAAAAAAAAAAAAAAAAAAAA", Host: "bright-otter-42.example.com", Lifetime: "life", ExpiresAt: time.Now().Add(time.Hour).Unix()}, Account: "shop", App: "tmp-demo-bright-otter-42", Fleet: "demo", Box: "box", Generation: 1, Action: "freeze", Deadline: time.Now().Add(20 * time.Second).UTC()}
	current := work
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test-secret" || r.Header.Get("Carlos-Tunnel-Name") != "demo/box" {
			t.Error("missing box auth")
		}
		switch r.URL.Path {
		case "/api/box/demo-claims/" + id + "/pickup":
			var req democlaim.PickupRequest
			if e := json.NewDecoder(r.Body).Decode(&req); e != nil || req.Action != work.Action || req.Generation != work.Generation {
				t.Errorf("pickup: %+v %v", req, e)
			}
			wire, _ := democlaim.SignWork(priv, current)
			json.NewEncoder(w).Encode(democlaim.PickupResponse{Work: wire})
		case "/api/box/demo-claims/" + id + "/snapshot":
			b, _ := io.ReadAll(r.Body)
			if string(b) != "sqlite" || r.ContentLength != 6 || r.Header.Get(democlaim.SnapshotBytesHeader) != "6" || r.Header.Get(democlaim.SnapshotSHA256Header) != strings.Repeat("a", 64) {
				t.Error("snapshot contract")
			}
			w.WriteHeader(204)
		case "/api/box/demo-claims/" + id + "/ack":
			var ack democlaim.AckRequest
			if e := json.NewDecoder(r.Body).Decode(&ack); e != nil || ack.Action != "freeze" || ack.Generation != 1 {
				t.Error("ack contract")
			}
			w.WriteHeader(204)
		default:
			t.Error("unexpected path")
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	w := &demoWorker{cfg: demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}, box: "box", pub: pub, base: srv.URL, http: srv.Client(), credentials: func() (string, string, bool) { return "demo/box", "test-secret", true }}
	if _, e := w.pickupDemoClaimHTTP(t.Context(), work); e != nil {
		t.Fatal(e)
	}
	current.Action = "abort"
	if _, e := w.pickupDemoClaimHTTP(t.Context(), work); e == nil {
		t.Fatal("stale freeze accepted")
	}
	current = work
	current.Generation++
	if _, e := w.pickupDemoClaimHTTP(t.Context(), work); e == nil {
		t.Fatal("generation rebound")
	}
	export := work
	export.Action = "export"
	if e := w.uploadDemoClaimHTTP(t.Context(), export, strings.NewReader("sqlite"), 6, strings.Repeat("a", 64)); e != nil {
		t.Fatal(e)
	}
	if e := w.ackDemoClaimHTTP(t.Context(), work); e != nil {
		t.Fatal(e)
	}
	before := calls
	work.Box = "other"
	if _, e := w.pickupDemoClaimHTTP(t.Context(), work); e == nil || calls != before {
		t.Fatal("foreign work contacted console")
	}
}
