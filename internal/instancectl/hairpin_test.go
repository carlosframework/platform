package instancectl

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/hairpin"
)

func TestGroupHairpinClientRefusal(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		code   string
		closed bool
	}{
		{204, "", "", false},
		{409, "group_hairpin_closed\n", "group_hairpin_closed", true},
		{403, "group_hairpin_peer\n", "group_hairpin_peer", false},
		{400, "group_hairpin_request\n", "group_hairpin_request", false},
		{503, "group_hairpin_unavailable\n", "group_hairpin_unavailable", false},
		{503, "group_hairpin_closed\n", "group_hairpin_closed", false},
		{502, "unexpected response with private detail", "group_hairpin_unavailable", false},
	} {
		t.Run(fmt.Sprintf("%d/%s", tc.status, tc.code), func(t *testing.T) {
			client := &Client{Dial: func(context.Context, string) (net.Conn, error) {
				local, remote := net.Pipe()
				t.Cleanup(func() { local.Close(); remote.Close() })
				go func() {
					defer remote.Close()
					req, err := http.ReadRequest(bufio.NewReader(remote))
					if err != nil {
						return
					}
					io.Copy(io.Discard, req.Body)
					req.Body.Close()
					fmt.Fprintf(remote, "HTTP/1.1 %d %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", tc.status, http.StatusText(tc.status), len(tc.body), tc.body)
				}()
				return local, nil
			}}
			err := client.GroupHairpin(t.Context(), true, hairpin.Process{})
			if tc.status == 204 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var failure *GroupHairpinError
			if !errors.As(err, &failure) || failure.StatusCode != tc.status || failure.Code != tc.code {
				t.Fatalf("refusal=%#v err=%v", failure, err)
			}
			wrapped := fmt.Errorf("activation: %w", err)
			if errors.Is(wrapped, ErrGroupHairpinClosed) != tc.closed {
				t.Fatalf("closed=%v error=%v", tc.closed, wrapped)
			}
			if !strings.Contains(err.Error(), tc.code) || !strings.Contains(err.Error(), fmt.Sprint(tc.status)) || strings.Contains(err.Error(), "private detail") {
				t.Fatalf("log message=%s", err)
			}
		})
	}
}

func TestGroupHairpinRefusalLogs(t *testing.T) {
	for _, tc := range []struct {
		name, body, step, code string
		peer                   bool
		status                 int
	}{
		{"missing-peer", `{}`, "peer", "group_hairpin_peer", false, 403},
		{"malformed", `{`, "request", "group_hairpin_request", true, 400},
		{"missing-enable", `{}`, "request", "group_hairpin_request", true, 400},
		{"trailing", `{"enable":true} {}`, "request", "group_hairpin_request", true, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs []string
			s := &Server{Logf: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }}
			r := httptest.NewRequest("POST", "/group-hairpin", strings.NewReader(tc.body))
			if tc.peer {
				local, remote := net.Pipe()
				defer local.Close()
				defer remote.Close()
				r = r.WithContext(requestConnContext(r.Context(), local))
			}
			w := httptest.NewRecorder()
			s.handleHairpin(w, r)
			if w.Code != tc.status || strings.TrimSpace(w.Body.String()) != tc.code {
				t.Fatalf("response=%d %s", w.Code, w.Body.String())
			}
			if len(logs) != 1 || !strings.Contains(logs[0], "step="+tc.step) || !strings.Contains(logs[0], "code="+tc.code) || strings.Contains(logs[0], "<nil>") {
				t.Fatalf("logs=%q", logs)
			}
		})
	}
}
