//go:build linux && rootrunner

package host

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/controlsock"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/release"
)

func TestG2PoolIsolationProductionVerdict(t *testing.T) {
	resetLayoutGlobals(t)
	t.Setenv(layoutDefaultEnv, "nested")
	previousBuild := layoutBuild
	layoutBuild = func() string { return "v0.34.7" }
	t.Cleanup(func() { layoutBuild = previousBuild })
	var output bytes.Buffer
	previousWriter := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previousWriter) })
	store := release.NewDirStore(t.TempDir())
	const invocation = "0123456789abcdef0123456789abcdef"
	for _, ready := range []bool{false, true, false} {
		var failure error
		if !ready {
			failure = fmt.Errorf("instance control: box not ready: cgroup-ro fail edge not loaded")
		}
		armDefaultGate(t, failure)
		output.Reset()
		layoutLegWith(t.Context(), store, "fixture", func(context.Context, layout.Mode, bool) []layout.Result { return nil })
		raw, err := json.Marshal(map[string]string{
			"MESSAGE": strings.TrimSpace(output.String()), "_SYSTEMD_INVOCATION_ID": invocation,
			"_PID": "42", "_UID": "990", "_SYSTEMD_UNIT": "carlos-edge.service",
		})
		if err != nil {
			t.Fatal(err)
		}
		err = g2IsolationJournal(raw, invocation, "42", 990)
		if (err == nil) != ready {
			t.Fatalf("production gate ready=%t log=%q: %v", ready, output.String(), err)
		}
	}
}

func TestG2PoolIsolationPublishedSignal(t *testing.T) {
	const invocation = "0123456789abcdef0123456789abcdef"
	const ready = "layout: no intent recorded -> nested by default (CARLOS_LAYOUT_DEFAULT unset or nested; record `carlos system layout revert` to opt out)"
	entry := func(message, id, pid, uid, unit string) string {
		raw, err := json.Marshal(map[string]string{"MESSAGE": message, "_SYSTEMD_INVOCATION_ID": id, "_PID": pid, "_UID": uid, "_SYSTEMD_UNIT": unit})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw) + "\n"
	}
	good := entry("2026/11/06 12:00:00 "+ready, invocation, "42", "990", "carlos-edge.service")
	blocked := entry("layout: no intent recorded; nested by default is not in force -> isolation not ready: instance control: box not ready", invocation, "42", "990", "carlos-edge.service")
	for _, tc := range []struct {
		name, journal string
		want          bool
	}{
		{"ready", good, true},
		{"pending", "", false},
		{"blocked", blocked, false},
		{"became ready", good + blocked, true},
		{"became blocked", blocked + good, false},
		{"previous invocation", entry(ready, "abcdef0123456789abcdef0123456789", "42", "990", "carlos-edge.service"), false},
		{"other PID", entry(ready, invocation, "43", "990", "carlos-edge.service"), false},
		{"root caller", entry(ready, invocation, "42", "0", "carlos-edge.service"), false},
		{"other unit", entry(ready, invocation, "42", "990", "carlos-instance-control.service"), false},
		{"malformed", good + "{", false},
		{"partial message", entry("layout: no intent recorded -> nested by default", invocation, "42", "990", "carlos-edge.service"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := g2IsolationJournal([]byte(tc.journal), invocation, "42", 990)
			if (err == nil) != tc.want {
				t.Fatalf("ready=%t, want %t: %v", err == nil, tc.want, err)
			}
		})
	}
}

func TestG2PoolIsolationPublishedProcess(t *testing.T) {
	const invocation = "0123456789abcdef0123456789abcdef"
	state := "ActiveState=active\nMainPID=42\nInvocationID=" + invocation + "\n"
	ready := `{"MESSAGE":"layout: no intent recorded -> nested by default (CARLOS_LAYOUT_DEFAULT unset or nested; record ` + "`carlos system layout revert`" + ` to opt out)","_SYSTEMD_INVOCATION_ID":"` + invocation + `","_SYSTEMD_UNIT":"carlos-edge.service","_PID":"42","_UID":"990"}`
	for _, mode := range []string{"ready", "inactive", "missing PID", "missing invocation", "restarted", "journal error", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			states := 0
			run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("missing command deadline")
				}
				if name == "systemctl" {
					states++
					switch mode {
					case "inactive":
						return []byte(strings.ReplaceAll(state, "=active", "=inactive")), nil
					case "missing PID":
						return []byte(strings.ReplaceAll(state, "MainPID=42", "MainPID=0")), nil
					case "missing invocation":
						return []byte(strings.ReplaceAll(state, invocation, "")), nil
					case "restarted":
						if states == 2 {
							return []byte(strings.ReplaceAll(state, "MainPID=42", "MainPID=43")), nil
						}
					}
					return []byte(state), nil
				}
				if name != "journalctl" || !strings.Contains(strings.Join(args, " "), "_SYSTEMD_INVOCATION_ID="+invocation) || !strings.Contains(strings.Join(args, " "), "--reverse") {
					t.Fatalf("unexpected command: %s %v", name, args)
				}
				if mode == "journal error" {
					return nil, fmt.Errorf("journal unavailable")
				}
				if mode == "cancelled" {
					cancel()
				}
				return []byte(ready), nil
			}
			err := g2PublishedIsolation(ctx, 990, run)
			if (err == nil) != (mode == "ready") {
				t.Fatalf("%s: %v", mode, err)
			}
		})
	}
}

func TestG2PoolIsolationSocketActivation(t *testing.T) {
	raw, err := os.ReadFile("region_ha_g2_root_fixture_test.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"start", "carlos-instance-control.socket", "carlos-instance-control.service"`) {
		t.Fatal("fixture starts control before the edge exists instead of using production socket activation")
	}
	if strings.Contains(string(raw), "instancectl.NewClient(controlsock.Path).Ready") {
		t.Fatal("root fixture dials a socket that requires the edge MainPID")
	}
}

func TestG2PoolIsolationReadiness(t *testing.T) {
	client := instancectl.NewClient(controlsock.Path)
	calls := 0
	client.Dial = func(ctx context.Context, path string) (net.Conn, error) {
		if path != controlsock.Path {
			t.Fatalf("unexpected control socket: %s", path)
		}
		calls++
		attempt := calls
		local, remote := net.Pipe()
		go func() {
			defer remote.Close()
			req, err := http.ReadRequest(bufio.NewReader(remote))
			if err != nil {
				t.Error(err)
				return
			}
			defer req.Body.Close()
			if req.Method != "GET" || req.URL.Path != "/ready" {
				t.Errorf("unexpected probe request: %s %s", req.Method, req.URL.Path)
			}
			if attempt == 1 {
				body := `{"ready":false,"lines":[{"check":"cgroup-ro","verdict":"fail","detail":"edge not loaded"},{"check":"imds-v6","verdict":"unverified","detail":"deny not exercised"}]}`
				fmt.Fprintf(remote, "HTTP/1.1 503 Service Unavailable\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
			} else {
				fmt.Fprintf(remote, "HTTP/1.1 204 No Content\r\n%s: %s\r\n\r\n", instancectl.BuildHeader, client.Build)
			}
		}()
		return local, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	evidence, err := g2WaitIsolation(ctx, time.Millisecond, func(ctx context.Context) error {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("probe request lacks gate deadline")
		}
		return client.Ready(ctx)
	})
	if err != nil || !evidence.Ready || calls != 2 || len(evidence.History) != 2 {
		t.Fatalf("calls=%d evidence=%+v err=%v", calls, evidence, err)
	}
	first := evidence.History[0]
	if first.Report == nil || len(first.Report.Lines) != 2 || !strings.Contains(first.Error, "edge not loaded") {
		t.Fatalf("lost probe report: %+v", first)
	}
	if evidence.Elapsed <= 0 || evidence.StartedAt.IsZero() || evidence.History[1].Error != "" {
		t.Fatalf("lost time-to-ready or final verdict: %+v", evidence)
	}
}

func TestG2PoolIsolationReadinessTimeout(t *testing.T) {
	for _, mode := range []string{"not-ready", "transport", "stale-build", "blocked", "late-success"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
			defer cancel()
			calls := 0
			evidence, err := g2WaitIsolation(ctx, time.Millisecond, func(ctx context.Context) error {
				calls++
				switch mode {
				case "transport":
					return fmt.Errorf("control socket unavailable")
				case "stale-build":
					return &instancectl.StaleBuildError{Running: "old", Want: "new"}
				case "blocked", "late-success":
					<-ctx.Done()
					if mode == "late-success" {
						return nil
					}
					return ctx.Err()
				default:
					return &instancectl.NotReadyError{Report: instancectl.ProbeReport{Lines: []instancectl.VerdictLine{{Check: "probe", Verdict: "fail", Detail: "not yet run"}}}}
				}
			})
			if err == nil || !strings.Contains(err.Error(), "G2_ENVIRONMENT_NOT_READY") || evidence.Ready || calls == 0 {
				t.Fatalf("calls=%d evidence=%+v err=%v", calls, evidence, err)
			}
			if len(evidence.History) != calls || evidence.Elapsed < 15*time.Millisecond || evidence.Elapsed > time.Second {
				t.Fatalf("unbounded wait or lost history: %+v", evidence)
			}
			if !strings.Contains(err.Error(), "history") || !strings.Contains(err.Error(), evidence.History[0].Error) {
				t.Fatalf("failure lacks probe history: %v", err)
			}
		})
	}
}

func TestG2PoolIsolationReadinessImmediate(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	evidence, err := g2WaitIsolation(ctx, time.Hour, func(context.Context) error { return nil })
	if err != nil || !evidence.Ready || len(evidence.History) != 1 {
		t.Fatalf("ready box waited: %+v %v", evidence, err)
	}
	cancel()
	evidence, err = g2WaitIsolation(ctx, time.Hour, func(context.Context) error {
		t.Fatal("queried after deadline")
		return nil
	})
	if err == nil || evidence.Ready {
		t.Fatalf("expired gate passed: %+v %v", evidence, err)
	}
}
