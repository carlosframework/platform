package pushsubmit

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The forwarder posts the stamped request to /v1/send over the socket,
// payload bytes unchanged, and returns the pusher's status, answer and
// Retry-After.
func TestSocketForwarderRoundTrip(t *testing.T) {
	dir, err := os.MkdirTemp("", "ps")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var got []byte
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/send" {
			http.NotFound(w, r)
			return
		}
		got, _ = io.ReadAll(r.Body)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(429)
		_ = json.NewEncoder(w).Encode(Answer{Code: CodeRate})
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	r := good()
	r.Payload, _ = r.Validate()
	status, ans, retry, err := SocketForwarder{Path: sock}.Send(context.Background(), SendRequest{Account: "abcxyz", App: "equipo", Host: "h.example.com", Request: r})
	if err != nil || status != 429 || ans.Code != CodeRate || retry != "1" {
		t.Fatalf("%d %+v %q %v", status, ans, retry, err)
	}
	var back SendRequest
	if err := json.Unmarshal(got, &back); err != nil || back.Host != "h.example.com" || string(back.Payload) != `{"aps":{"alert":"hi <b>"}}` {
		t.Fatalf("sent %s", got)
	}
	// No socket: an error, which the verb answers 503.
	if _, _, _, err := (SocketForwarder{Path: filepath.Join(dir, "none.sock")}).Send(context.Background(), SendRequest{}); err == nil {
		t.Fatal("a missing socket is not an error")
	}
}
