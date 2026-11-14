package mailer

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/mailsubmit"
	"github.com/carlosframework/platform/internal/registry"
)

// TestChainVerbToSESCarriesRastrilloMessages is the whole path once (Fable
// P3): an instance's POST /v1/mail on its control socket (the agent's verb)
// → the agent's SocketForwarder over a unix socket → the mailer → SES (the
// fake), fed the bytes rastrillo 1104469's mail package builds
// (testdata/rastrillo-1104469-*.eml, made by its submitMessage: a plain
// message, and a list message with an RFC 2047 subject, Reply-To,
// List-Id, a one-click unsubscribe and quoted-printable UTF-8). Each passes
// headerBlock, and reaches SES byte for byte.
func TestChainVerbToSESCarriesRastrilloMessages(t *testing.T) {
	h := newHarness(t)
	// A short directory: a unix socket's path is bounded (104 bytes on
	// macOS), and t.TempDir's can be longer.
	dir, err := os.MkdirTemp("", "mc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "m.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h.m}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	mux := http.NewServeMux()
	rt := registry.Route{Host: tHost, Account: tAcct, App: tApp}
	mailsubmit.Mount(mux, rt, func() (string, error) { return "tok", nil },
		mailsubmit.SocketForwarder{Path: sock}, func(string, string) bool { return true })

	for name, to := range map[string]string{"plain": "x@example.org", "list": "ana@example.org"} {
		raw, err := os.ReadFile(filepath.Join("testdata", "rastrillo-1104469-"+name+".eml"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := headerBlock(raw); err != nil {
			t.Fatalf("%s: headerBlock refused rastrillo's message: %v", name, err)
		}
		body, _ := json.Marshal(map[string]any{"from": "noreply@docs.example.com", "to": []string{to},
			"raw": base64.StdEncoding.EncodeToString(raw)})
		req := httptest.NewRequest(http.MethodPost, "/v1/mail", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer tok")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		var ans mailsubmit.Answer
		_ = json.Unmarshal(w.Body.Bytes(), &ans)
		if w.Code != http.StatusOK || ans.MessageID == "" {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
		in := h.ses.last()
		if got := in.Content.Raw.Data; !bytes.Equal(got, raw) {
			t.Fatalf("%s: SES got other bytes than rastrillo built:\n%q\nwant\n%q", name, got, raw)
		}
		if d := in.Destination.ToAddresses; len(d) != 1 || d[0] != to {
			t.Fatalf("%s: SES destination %q", name, d)
		}
	}
}
