//go:build linux || darwin

package grouprollaws

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/carlosframework/platform/internal/grouproll"
)

// fakePluginDir holds the fake session-manager-plugin TestMain built.
var fakePluginDir string

func init() {
	buildFakePlugin = func() func() {
		dir, err := os.MkdirTemp(os.Getenv("TMPDIR"), "fakeplugin-")
		if err != nil {
			panic(err)
		}
		cmd := exec.Command("go", "build", "-o", filepath.Join(dir, pluginName), "./testdata/fakeplugin")
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Run(); err != nil {
			os.RemoveAll(dir)
			panic(fmt.Sprintf("building the fake plugin: %v", err))
		}
		fakePluginDir = dir
		return func() { os.RemoveAll(dir) }
	}
}

const (
	testSession = "op-0a1b2c3d4e5f60718"
	testToken   = "TOKEN-c2VjcmV0LXNlc3Npb24tdG9rZW4tZm9yLXRlc3Rz"
	testStream  = "wss://ssmmessages.eu-west-1.amazonaws.com/v1/data-channel/op-0a1b2c3d4e5f60718?role=publish_subscribe"
	statusBody  = `{"v":1,"iid":"i-0123456789abcdef0"}`
)

func startAnswer() string {
	return `{"SessionId":"` + testSession + `","TokenValue":"` + testToken + `","StreamUrl":"` + testStream + `"}`
}

type fakeControl struct {
	Version     string `json:"version,omitempty"`
	Mode        string `json:"mode,omitempty"`
	Body        string `json:"body,omitempty"`
	Code        string `json:"code,omitempty"`
	Exit        int    `json:"exit,omitempty"`
	FloodTotal  int    `json:"flood_total,omitempty"`
	BannerID    string `json:"banner_id,omitempty"`
	VersionMode string `json:"version_mode,omitempty"`
}

type fakeRecord struct {
	Argv     []string `json:"argv"`
	Env      []string `json:"env"`
	PID      int      `json:"pid"`
	Child    int      `json:"child"`
	SID      int      `json:"sid"`
	PGID     int      `json:"pgid"`
	StdinTTY bool     `json:"stdin_tty"`
	StdinEOF bool     `json:"stdin_eof"`
	Raw      bool     `json:"raw"`
}

// withFakePlugin puts the fake plugin first on PATH and gives it a fresh
// TMPDIR holding its instructions. It returns that directory.
func withFakePlugin(t *testing.T, c fakeControl) string {
	t.Helper()
	if fakePluginDir == "" {
		t.Fatal("the fake plugin was not built")
	}
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	t.Setenv("PATH", fakePluginDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	setControl(t, dir, c)
	return dir
}

func setControl(t *testing.T, dir string, c fakeControl) {
	t.Helper()
	raw, _ := json.Marshal(c)
	if err := os.WriteFile(filepath.Join(dir, "fakeplugin.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readRecord(t *testing.T, dir string) fakeRecord {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "fakeplugin-record.json"))
	if err != nil {
		t.Fatalf("the fake plugin left no record: %v", err)
	}
	var r fakeRecord
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func versionCalls(t *testing.T, dir string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "fakeplugin-version.log"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

// shortBound sets the status verb's local bound for one test.
func shortBound(t *testing.T, d time.Duration) {
	t.Helper()
	old, had := sessionTimeouts["status"]
	sessionTimeouts["status"] = d
	t.Cleanup(func() {
		if had {
			sessionTimeouts["status"] = old
		} else {
			delete(sessionTimeouts, "status")
		}
	})
}

type observer struct{ ids []string }

func (o *observer) seen(id string) { o.ids = append(o.ids, id) }

func sessionAdapter(t *testing.T, region string) (*Adapter, *recorder) {
	t.Helper()
	rec := newRecorder().on("StartSession", startAnswer()).on("TerminateSession", `{"SessionId":"`+testSession+`"}`)
	cfg := aws.Config{
		Region:           region,
		Credentials:      credentials.NewStaticCredentialsProvider("AKIATEST", "secret", ""),
		HTTPClient:       rec,
		RetryMaxAttempts: 1,
	}
	c := testConfig()
	c.Region = region
	return newAdapter(cfg, c), rec
}

func TestSessionReadsFrame(t *testing.T) {
	dir := withFakePlugin(t, fakeControl{Body: statusBody})
	a, rec := sessionAdapter(t, "eu-west-1")
	var o observer
	r, err := a.Run(ctx, testIID, "status", grouproll.BoxArgs{}, o.seen)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := map[string]any{"v": int64(1), "iid": testIID}
	if r.Verb != "status" || !reflect.DeepEqual(r.Value, want) {
		t.Fatalf("result %#v, want status %v", r, want)
	}
	if !reflect.DeepEqual(o.ids, []string{testSession}) {
		t.Fatalf("sessions reported %q, want exactly %q once", o.ids, testSession)
	}
	if got := rec.actions(); !reflect.DeepEqual(got, []string{"StartSession"}) {
		t.Fatalf("requests %v", got)
	}
	f := readRecord(t, dir)
	if !f.StdinTTY || !f.Raw {
		t.Errorf("stdin is a terminal %v, raw %v; want a raw pseudo-terminal", f.StdinTTY, f.Raw)
	}
	if f.StdinEOF {
		t.Error("stdin reached EOF; it must stay open and silent")
	}
	if f.SID != f.PID || f.PGID != f.PID {
		t.Errorf("plugin pid %d sid %d pgid %d; want a new session and process group", f.PID, f.SID, f.PGID)
	}
}

func TestSessionScrapesLateBanner(t *testing.T) {
	// The StartSession answer's id is reported before the plugin runs; a
	// banner naming another id is reported as it appears, and a banner with
	// no line end only by the scan of the whole text afterwards (the
	// script's request branch). Each id once.
	const other = "op-ffffffffffffffff1"
	for _, mode := range []string{"", "latebanner"} {
		withFakePlugin(t, fakeControl{Body: statusBody, Mode: mode, BannerID: other})
		a, _ := sessionAdapter(t, "eu-west-1")
		var o observer
		if _, err := a.Run(ctx, testIID, "status", grouproll.BoxArgs{}, o.seen); err != nil {
			t.Fatalf("%q: %v", mode, err)
		}
		if !reflect.DeepEqual(o.ids, []string{testSession, other}) {
			t.Fatalf("%q: sessions reported %q", mode, o.ids)
		}
	}
}

func TestScanSessionsSplitReads(t *testing.T) {
	text := []byte("noise\nStarting session with SessionId: op-1\r\nmore Starting session with SessionId: op-2\nStarting session with SessionId: op-1\n")
	for step := 1; step <= len(text); step++ {
		var got []string
		from := 0
		for end := step; ; end += step {
			if end > len(text) {
				end = len(text)
			}
			from = scanSessions(text[:end], from, func(id string) { got = append(got, id) })
			if end == len(text) {
				break
			}
		}
		// The script's findall over the whole body, without its seen set.
		if !reflect.DeepEqual(got, []string{"op-1", "op-2", "op-1"}) {
			t.Fatalf("reads of %d bytes: %q", step, got)
		}
	}
}

func processGone(pid int) bool {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return true
	}
	if runtime.GOOS != "linux" {
		return false
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	// A zombie waiting for its new parent has nothing left running.
	i := bytes.LastIndexByte(raw, ')')
	return i > 0 && len(raw) > i+2 && raw[i+2] == 'Z'
}

func waitGone(t *testing.T, what string, pid int) {
	t.Helper()
	if pid <= 0 {
		t.Fatalf("%s pid %d not recorded", what, pid)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !processGone(pid) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("%s %d is still running after the bound", what, pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSessionBoundKillsGroup(t *testing.T) {
	dir := withFakePlugin(t, fakeControl{Mode: "hang"})
	shortBound(t, 1500*time.Millisecond)
	a, _ := sessionAdapter(t, "eu-west-1")
	var o observer
	start := time.Now()
	_, err := a.Run(ctx, testIID, "status", grouproll.BoxArgs{}, o.seen)
	elapsed := time.Since(start)
	u := uncertainKey(t, err)
	if u.Key != "remote" || !u.Timeout {
		t.Fatalf("error %#v, want Uncertain{remote, timeout}", u)
	}
	if elapsed < 1500*time.Millisecond || elapsed > 5*time.Second {
		t.Fatalf("Run took %v, want about the 1.5 s bound", elapsed)
	}
	f := readRecord(t, dir)
	// Both ignore SIGTERM; the group's SIGKILL takes both.
	waitGone(t, "plugin", f.PID)
	waitGone(t, "plugin child", f.Child)
	if !reflect.DeepEqual(o.ids, []string{testSession}) {
		t.Fatalf("sessions reported %q, want %q", o.ids, testSession)
	}
}

func TestSessionContextCancelKillsGroup(t *testing.T) {
	dir := withFakePlugin(t, fakeControl{Mode: "hang"})
	a, _ := sessionAdapter(t, "eu-west-1")
	c, cancel := context.WithCancel(ctx)
	time.AfterFunc(700*time.Millisecond, cancel)
	_, err := a.Run(c, testIID, "status", grouproll.BoxArgs{}, func(string) {})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v, want context.Canceled", err)
	}
	f := readRecord(t, dir)
	waitGone(t, "plugin", f.PID)
	waitGone(t, "plugin child", f.Child)
}

func TestSessionOutputCap(t *testing.T) {
	t.Run("over", func(t *testing.T) {
		withFakePlugin(t, fakeControl{Mode: "flood", Body: statusBody, FloodTotal: 4<<20 + 1})
		a, _ := sessionAdapter(t, "eu-west-1")
		_, err := a.Run(ctx, testIID, "status", grouproll.BoxArgs{}, func(string) {})
		if k := refusalKey(t, err); k != "remote" {
			t.Fatalf("refusal %q, want remote", k)
		}
	})
	t.Run("exactly", func(t *testing.T) {
		withFakePlugin(t, fakeControl{Mode: "flood", Body: statusBody, FloodTotal: 4 << 20})
		a, _ := sessionAdapter(t, "eu-west-1")
		r, err := a.Run(ctx, testIID, "status", grouproll.BoxArgs{}, func(string) {})
		if err != nil {
			t.Fatalf("4 MiB exactly: %v", err)
		}
		if r.Verb != "status" {
			t.Fatalf("result %#v", r)
		}
	})
}

func TestSessionPluginExitNonzero(t *testing.T) {
	withFakePlugin(t, fakeControl{Mode: "exit", Exit: 3, Body: statusBody})
	a, _ := sessionAdapter(t, "eu-west-1")
	_, err := a.Run(ctx, testIID, "status", grouproll.BoxArgs{}, func(string) {})
	if k := refusalKey(t, err); k != "remote" {
		t.Fatalf("refusal %q, want remote", k)
	}
}

func TestSessionFrameParsed(t *testing.T) {
	// The verb's own refusal (frame code 3) is ParseFramed's remote_said,
	// carrying the verb's last line (V15).
	withFakePlugin(t, fakeControl{Body: statusBody, Code: "3"})
	a, _ := sessionAdapter(t, "eu-west-1")
	_, err := a.Run(ctx, testIID, "status", grouproll.BoxArgs{}, func(string) {})
	if k := refusalKey(t, err); k != "remote_said" {
		t.Fatalf("refusal %q, want remote_said", k)
	}
}

func TestSessionStartFailure(t *testing.T) {
	dir := withFakePlugin(t, fakeControl{Body: statusBody})
	a, rec := sessionAdapter(t, "eu-west-1")
	rec.responses["StartSession"] = []canned{{status: 500}}
	var o observer
	_, err := a.Run(ctx, testIID, "status", grouproll.BoxArgs{}, o.seen)
	if u := uncertainKey(t, err); u.Key != "api" {
		t.Fatalf("error %#v, want Uncertain api", u)
	}
	if len(o.ids) != 0 {
		t.Fatalf("sessions reported %q", o.ids)
	}
	if _, err := os.Stat(filepath.Join(dir, "fakeplugin-record.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the plugin ran without a session")
	}
}

func TestPluginMissing(t *testing.T) {
	empty := t.TempDir()
	t.Setenv("PATH", empty)
	a, rec := sessionAdapter(t, "eu-west-1")
	for _, err := range []error{a.CheckPlugin(ctx), func() error {
		_, err := a.Run(ctx, testIID, "status", grouproll.BoxArgs{}, func(string) {})
		return err
	}()} {
		if k := refusalKey(t, err); k != "plugin_missing" {
			t.Fatalf("refusal %q, want plugin_missing", k)
		}
		if !strings.Contains(err.Error(), "session-manager-plugin") {
			t.Fatalf("refusal %q does not name the plugin", err)
		}
	}
	if len(rec.requests()) != 0 {
		t.Fatalf("requests sent: %v", rec.actions())
	}
}

var commandNonce = regexp.MustCompile(`([0-9a-f]{32}):BEGIN`)

func TestSessionStartArgs(t *testing.T) {
	withFakePlugin(t, fakeControl{Body: statusBody})
	a, rec := sessionAdapter(t, "eu-west-1")
	args := grouproll.BoxArgs{SHA256: strings.Repeat("ab", 32)}
	if _, err := a.Run(ctx, testIID, "prepare", args, func(string) {}); err != nil {
		t.Fatal(err)
	}
	reqs := rec.requests()
	if len(reqs) != 1 || reqs[0].Action != "StartSession" {
		t.Fatalf("requests %v", rec.actions())
	}
	body := reqs[0].JSON
	if body["Target"] != testIID || body["DocumentName"] != "carlos-group-roll" {
		t.Fatalf("StartSession target %v document %v", body["Target"], body["DocumentName"])
	}
	params, _ := body["Parameters"].(map[string]any)
	cmds, _ := params["command"].([]any)
	if len(params) != 1 || len(cmds) != 1 {
		t.Fatalf("Parameters %v, want exactly {command: [one]}", params)
	}
	cmd, _ := cmds[0].(string)
	m := commandNonce.FindStringSubmatch(cmd)
	if m == nil {
		t.Fatalf("command %q has no nonce", cmd)
	}
	want, err := grouproll.RemoteCommand("prepare", args, m[1])
	if err != nil || cmd != want {
		t.Fatalf("command\n%q\nwant RemoteCommand\n%q (%v)", cmd, want, err)
	}
	if len(body) != 3 {
		t.Fatalf("StartSession body %v carries more than target, document and parameters", body)
	}
}

func TestPluginArgs(t *testing.T) {
	for _, region := range []string{"eu-west-1", "cn-north-1"} {
		t.Run(region, func(t *testing.T) {
			for _, kv := range [][2]string{
				{"AWS_ACCESS_KEY_ID", "AKIAAMBIENT"}, {"AWS_SECRET_ACCESS_KEY", "ambient"},
				{"AWS_SESSION_TOKEN", "ambient-token"}, {"AWS_PROFILE", "other"},
				{"AWS_DEFAULT_PROFILE", "other"}, {"AWS_ENDPOINT_URL_SSM", "https://evil.example.com"},
				{"AWS_ENDPOINT_URL", "https://evil.example.com"}, {"AWS_CONTAINER_CREDENTIALS_FULL_URI", "http://x"},
				{"UNRELATED", "x"}, {"LC_ALL", "C"},
			} {
				t.Setenv(kv[0], kv[1])
			}
			dir := withFakePlugin(t, fakeControl{Body: statusBody})
			a, rec := sessionAdapter(t, region)
			var o observer
			if _, err := a.Run(ctx, testIID, "status", grouproll.BoxArgs{}, o.seen); err != nil {
				t.Fatal(err)
			}
			f := readRecord(t, dir)
			resolved, err := ssm.NewDefaultEndpointResolverV2().ResolveEndpoint(ctx, ssm.EndpointParameters{
				Region: aws.String(region), UseFIPS: aws.Bool(false), UseDualStack: aws.Bool(false)})
			if err != nil {
				t.Fatal(err)
			}
			endpoint := resolved.URI.String()
			wantHost := "ssm." + region + ".amazonaws.com"
			if strings.HasPrefix(region, "cn-") {
				wantHost += ".cn"
			}
			if endpoint != "https://"+wantHost {
				t.Fatalf("SDK resolution %q, want https://%s", endpoint, wantHost)
			}
			if h := rec.requests()[0].Host; h != wantHost {
				t.Fatalf("StartSession went to %q, want %q", h, wantHost)
			}
			if len(f.Argv) != 6 {
				t.Fatalf("argv %q", f.Argv)
			}
			wantArgv := []string{"AWS_SSM_START_SESSION_RESPONSE", region, "StartSession", "op", f.Argv[4], endpoint}
			if !reflect.DeepEqual(f.Argv, wantArgv) {
				t.Fatalf("argv %q\nwant %q", f.Argv, wantArgv)
			}
			var request map[string]any
			if err := json.Unmarshal([]byte(f.Argv[4]), &request); err != nil {
				t.Fatalf("request argument %q: %v", f.Argv[4], err)
			}
			if !reflect.DeepEqual(request, rec.requests()[0].JSON) {
				t.Fatalf("plugin request %v\nStartSession request %v", request, rec.requests()[0].JSON)
			}

			// The answer, token included, is only in the named variable.
			var answer string
			var others []string
			for _, kv := range f.Env {
				if v, ok := strings.CutPrefix(kv, "AWS_SSM_START_SESSION_RESPONSE="); ok {
					answer = v
				} else {
					others = append(others, kv)
				}
			}
			var resp map[string]any
			if err := json.Unmarshal([]byte(answer), &resp); err != nil {
				t.Fatalf("response variable %q: %v", answer, err)
			}
			wantResp := map[string]any{"SessionId": testSession, "TokenValue": testToken, "StreamUrl": testStream}
			if !reflect.DeepEqual(resp, wantResp) {
				t.Fatalf("response variable %v, want %v", resp, wantResp)
			}
			for _, s := range append(append([]string{}, f.Argv...), others...) {
				if strings.Contains(s, testToken) {
					t.Fatalf("the token is in %q", s)
				}
			}
			for _, id := range o.ids {
				if strings.Contains(id, testToken) {
					t.Fatalf("the token reached the observer: %q", id)
				}
			}

			// The rest is the isolated environment, whatever the caller had.
			want := allowedEnvironment(os.Environ())
			want = append(want, "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS=true", "AWS_EC2_METADATA_DISABLED=true", "AWS_PROFILE=op")
			sort.Strings(want)
			sort.Strings(others)
			if !reflect.DeepEqual(others, want) {
				t.Fatalf("plugin environment\n%q\nwant\n%q", others, want)
			}
			for _, kv := range others {
				for _, bad := range []string{"AWS_ACCESS_KEY_ID=", "AWS_SECRET_ACCESS_KEY=", "AWS_SESSION_TOKEN=",
					"AWS_DEFAULT_PROFILE=", "AWS_ENDPOINT_URL", "AWS_CONTAINER_", "UNRELATED=", "AWS_PROFILE=other"} {
					if strings.HasPrefix(kv, bad) {
						t.Fatalf("ambient %q reached the plugin", kv)
					}
				}
			}
			// The --version call ran in the same isolated environment,
			// without the session answer.
			calls := versionCalls(t, dir)
			if len(calls) != 1 {
				t.Fatalf("version calls %d, want 1", len(calls))
			}
			venv := strings.Split(calls[0], "\x00")
			sort.Strings(venv)
			if !reflect.DeepEqual(venv, want) {
				t.Fatalf("--version environment\n%q\nwant\n%q", venv, want)
			}
		})
	}
}

func TestTokenNeverInErrors(t *testing.T) {
	for _, c := range []fakeControl{
		{Mode: "exit", Exit: 2, Body: statusBody},
		{Mode: "flood", Body: statusBody, FloodTotal: 4<<20 + 1},
		{Body: "not json"},
		{Body: statusBody, Code: "1"},
	} {
		withFakePlugin(t, c)
		a, _ := sessionAdapter(t, "eu-west-1")
		var o observer
		_, err := a.Run(ctx, testIID, "status", grouproll.BoxArgs{}, o.seen)
		if err == nil {
			t.Fatalf("%+v: no error", c)
		}
		if strings.Contains(err.Error(), testToken) || strings.Contains(fmt.Sprintf("%#v", err), testToken) {
			t.Fatalf("%+v: the token is in the error %v", c, err)
		}
		for _, id := range o.ids {
			if strings.Contains(id, testToken) {
				t.Fatalf("the token reached the observer: %q", id)
			}
		}
	}
	shortBound(t, 500*time.Millisecond)
	withFakePlugin(t, fakeControl{Mode: "hang"})
	a, _ := sessionAdapter(t, "eu-west-1")
	_, err := a.Run(ctx, testIID, "status", grouproll.BoxArgs{}, func(string) {})
	if err == nil || strings.Contains(fmt.Sprintf("%v %#v", err, err), testToken) {
		t.Fatalf("timeout error %#v", err)
	}
}

func TestPluginVersionFloor(t *testing.T) {
	cases := []struct {
		version string
		ok      bool
	}{
		{"1.2.835.0", true},
		{"1.2.497.1", true},
		{"1.2.498.0", true},
		{"1.10.0.0", true},
		{"2", true},
		{" 1.2.4 98.0\t", true}, // the CLI removes all whitespace first
		{"1.2.497.0.1", false},  // five components: the CLI's regex refuses it
		{"1.2.497.0", false},    // the floor itself: the CLI's check is strict
		{"1.2.497", false},
		{"1.2.496.999", false},
		{"1.1.999.0", false},
		{"0.9", false},
		{"garbage", false},
		{"1.2.x.0", false},
		{" ", false},
	}
	for _, c := range cases {
		t.Run(c.version, func(t *testing.T) {
			dir := withFakePlugin(t, fakeControl{Version: c.version, Body: statusBody})
			a, rec := sessionAdapter(t, "eu-west-1")
			err := a.CheckPlugin(ctx)
			if c.ok {
				if err != nil {
					t.Fatalf("CheckPlugin: %v", err)
				}
				return
			}
			r, ok := err.(grouproll.Refusal)
			if !ok || r.Key != "plugin_old" {
				t.Fatalf("error %#v, want Refusal plugin_old", err)
			}
			if r.Args["floor"] != pluginFloorShown || r.Args["version"] == "" {
				t.Fatalf("refusal args %v", r.Args)
			}
			if c.version != "" && c.version == strings.TrimSpace(c.version) && r.Args["version"] != c.version {
				t.Fatalf("refusal names version %q, want %q", r.Args["version"], c.version)
			}
			_, err = a.Run(ctx, testIID, "status", grouproll.BoxArgs{}, func(string) {})
			if k := refusalKey(t, err); k != "plugin_old" {
				t.Fatalf("Run refusal %q", k)
			}
			if len(rec.requests()) != 0 {
				t.Fatalf("requests sent with an old plugin: %v", rec.actions())
			}
			if n := len(versionCalls(t, dir)); n != 1 {
				t.Fatalf("--version ran %d times, want once per adapter", n)
			}
		})
	}
}

func TestPluginVersionCached(t *testing.T) {
	dir := withFakePlugin(t, fakeControl{Body: statusBody})
	a, _ := sessionAdapter(t, "eu-west-1")
	for i := 0; i < 2; i++ {
		if err := a.CheckPlugin(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Run(ctx, testIID, "status", grouproll.BoxArgs{}, func(string) {}); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(versionCalls(t, dir)); n != 1 {
		t.Fatalf("--version ran %d times, want 1", n)
	}
}

func TestPluginFloorVersion(t *testing.T) {
	// awscli/customizations/sessionmanager.py LAST_PLUGIN_VERSION_WITHOUT_ENV_VAR.
	if pluginFloor != "1.2.497.0" {
		t.Fatalf("floor %q", pluginFloor)
	}
}

func TestCancelSession(t *testing.T) {
	a, rec := sessionAdapter(t, "eu-west-1")
	if err := a.CancelSession(ctx, testSession); err != nil {
		t.Fatal(err)
	}
	reqs := rec.requests()
	if len(reqs) != 1 || reqs[0].Action != "TerminateSession" || reqs[0].JSON["SessionId"] != testSession {
		t.Fatalf("requests %+v", reqs)
	}
	for _, bad := range []string{"", "op 1", "../x", "op;x", "op\n"} {
		if k := refusalKey(t, a.CancelSession(ctx, bad)); k != "remote" {
			t.Fatalf("%q: refusal %q, want remote", bad, k)
		}
	}
	if len(rec.requests()) != 1 {
		t.Fatalf("a bad id was sent: %v", rec.actions())
	}
	rec.responses["TerminateSession"] = []canned{{status: 500}}
	if u := uncertainKey(t, a.CancelSession(ctx, testSession)); u.Key != "api" {
		t.Fatalf("failed TerminateSession: %#v", u)
	}
}

func TestSessionTimeouts(t *testing.T) {
	want := map[string]time.Duration{
		"prepare": 360 * time.Second, "apply": 990 * time.Second, "rollback": 990 * time.Second,
		"drain": 3690 * time.Second, "edge-stop": 210 * time.Second, "fence-clear": 60 * time.Second,
		"drain-cancel": 390 * time.Second,
	}
	if !reflect.DeepEqual(sessionTimeouts, want) {
		t.Fatalf("session timeouts %v, want %v", sessionTimeouts, want)
	}
	for verb, d := range want {
		if sessionBound(verb) != d {
			t.Fatalf("%s bound %v", verb, sessionBound(verb))
		}
	}
	for _, verb := range []string{"status", "permit", "revoke"} {
		if sessionBound(verb) != 15*time.Second {
			t.Fatalf("%s bound %v, want the 15 s default", verb, sessionBound(verb))
		}
	}
}

func contextWithCancelAfter(d time.Duration) (context.Context, context.CancelFunc) {
	c, cancel := context.WithCancel(ctx)
	time.AfterFunc(d, cancel)
	return c, cancel
}

// Fable P3-3: a StartSession answer with a session id but no token or
// stream URL cannot be attached to, so the plugin never runs; the session
// it opened is cancelled at once (TerminateSession) before the error.
func TestSessionWithoutTokenOrStreamIsCancelled(t *testing.T) {
	for name, answer := range map[string]string{
		"no token":  `{"SessionId":"` + testSession + `","StreamUrl":"` + testStream + `"}`,
		"no stream": `{"SessionId":"` + testSession + `","TokenValue":"` + testToken + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := withFakePlugin(t, fakeControl{Body: statusBody})
			a, rec := sessionAdapter(t, "eu-west-1")
			rec.responses["StartSession"] = []canned{{status: 200, body: answer}}
			var o observer
			_, err := a.Run(ctx, testIID, "status", grouproll.BoxArgs{}, o.seen)
			if u := uncertainKey(t, err); u.Key != "api" {
				t.Fatalf("error %#v, want Uncertain api", u)
			}
			if !reflect.DeepEqual(o.ids, []string{testSession}) {
				t.Fatalf("sessions reported %q", o.ids)
			}
			reqs := rec.requests()
			if len(reqs) != 2 || reqs[1].Action != "TerminateSession" || reqs[1].JSON["SessionId"] != testSession {
				t.Fatalf("requests %v, want StartSession then TerminateSession", rec.actions())
			}
			if _, err := os.Stat(filepath.Join(dir, "fakeplugin-record.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("the plugin ran without a token")
			}
		})
	}
}

// Astra P1-1 (fix round 1): when the observer cuts the request (the
// engine does when it cannot journal the session id), the plugin never
// starts, so the remote command never runs; the session is ended by id
// (one TerminateSession) and Run returns the context's error.
func TestSessionObserverCancelNeverLaunchesPlugin(t *testing.T) {
	dir := withFakePlugin(t, fakeControl{Body: statusBody})
	a, rec := sessionAdapter(t, "eu-west-1")
	c, cut := context.WithCancel(ctx)
	defer cut()
	var ids []string
	_, err := a.Run(c, testIID, "status", grouproll.BoxArgs{}, func(id string) {
		ids = append(ids, id)
		cut()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled", err)
	}
	if !reflect.DeepEqual(ids, []string{testSession}) {
		t.Fatalf("sessions reported %q", ids)
	}
	if _, err := os.Stat(filepath.Join(dir, "fakeplugin-record.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the plugin started after the observer cut the request")
	}
	reqs := rec.requests()
	if len(reqs) != 2 || reqs[0].Action != "StartSession" || reqs[1].Action != "TerminateSession" ||
		reqs[1].JSON["SessionId"] != testSession {
		t.Fatalf("requests %v, want StartSession then one TerminateSession", rec.actions())
	}
}
