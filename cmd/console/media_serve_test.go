//go:build !windows

package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/mediaaws"
)

const (
	mediaWitnessOperator = "operator@example.com"
	// mediaCloudSecret is planted in what a failing cloud answers, and must
	// never reach the console's output.
	mediaCloudSecret = "hunter2-cloud-secret"
)

// mediaCloudStub stands in for AWS: the built console's every AWS client is
// pointed here by AWS_ENDPOINT_URL. It answers sts:GetCallerIdentity and
// records what reaches it.
type mediaCloudStub struct {
	srv *httptest.Server

	mu         sync.Mutex
	account    string
	denyIdent  bool
	denyCode   string
	identities int
	revisions  map[string]int
	listTasks  int
	listed     chan struct{} // receives once a ListTasks has arrived
}

func newMediaCloudStub(t *testing.T) *mediaCloudStub {
	t.Helper()
	s := &mediaCloudStub{account: testMediaAccount, revisions: map[string]int{}, listed: make(chan struct{}, 1)}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *mediaCloudStub) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.HasSuffix(r.Header.Get("X-Amz-Target"), ".ListTasks") {
		// Only the media pass lists tasks: recovery of a running row with
		// no ARN. ECS has none.
		s.listTasks++
		select {
		case s.listed <- struct{}{}:
		default:
		}
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		fmt.Fprint(w, `{"taskArns":[]}`)
		return
	}
	if strings.HasSuffix(r.Header.Get("X-Amz-Target"), ".DescribeTaskDefinition") {
		var in struct {
			TaskDefinition string `json:"taskDefinition"`
		}
		_ = json.Unmarshal(body, &in)
		s.revisions[in.TaskDefinition]++
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"__type":"ClientException","message":"stub"}`)
		return
	}
	form, _ := url.ParseQuery(string(body))
	// The infrastructure inventory (internal/awsinv) is the console's other
	// caller of GetCallerIdentity, from a background worker. Denied here as
	// on a deployment with no inventory grant, it stops before that call, so
	// every identity counted below is media wiring's.
	if form.Get("Action") == "DescribeRegions" {
		w.Header().Set("Content-Type", "text/xml")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `<Response><Errors><Error><Code>UnauthorizedOperation</Code><Message>stub</Message></Error></Errors><RequestID>stub</RequestID></Response>`)
		return
	}
	if form.Get("Action") == "GetCallerIdentity" {
		s.identities++
		w.Header().Set("Content-Type", "text/xml")
		if s.denyIdent {
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprintf(w, `<ErrorResponse><Error><Type>Sender</Type><Code>%[1]s</Code><Message>%[2]s</Message></Error><RequestId>%[2]s</RequestId></ErrorResponse>`, s.denyCode, mediaCloudSecret)
			return
		}
		fmt.Fprintf(w, `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult><Arn>arn:aws:iam::%[1]s:role/console</Arn><UserId>stub</UserId><Account>%[1]s</Account></GetCallerIdentityResult><ResponseMetadata><RequestId>stub</RequestId></ResponseMetadata></GetCallerIdentityResponse>`, s.account)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

// denyIdentity makes GetCallerIdentity answer 403 with this error code.
func (s *mediaCloudStub) denyIdentity(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.denyIdent, s.denyCode = true, code
}

// allowIdentity makes GetCallerIdentity answer again.
func (s *mediaCloudStub) allowIdentity() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.denyIdent = false
}

func (s *mediaCloudStub) listTasksCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listTasks
}

func (s *mediaCloudStub) identityCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.identities
}

func (s *mediaCloudStub) revisionCalls() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]int{}
	for k, v := range s.revisions {
		out[k] = v
	}
	return out
}

// mediaWitness runs the real console binary through serve. seed, when
// set, writes to the console's database before serve opens it.
type mediaWitness struct {
	bin  string
	stub *mediaCloudStub
	seed func(t *testing.T, db string)
}

// env is what a console with a store backend boots on, every AWS client held
// to the stub. Built from nothing rather than os.Environ, so no credential,
// profile or proxy of the machine running the test can reach a client.
func (w mediaWitness) env(dir, addr string, extra ...string) []string {
	return append([]string{
		"HOME=" + dir,
		"CONSOLE_ORIGIN=http://" + addr,
		"CONSOLE_ADDR=" + addr,
		"CONSOLE_DB=" + filepath.Join(dir, "console.db"),
		"CARLOS_DEPLOYMENT_DIR=" + filepath.Join(dir, "bucket"),
		"CARLOS_REGISTRY=" + filepath.Join(dir, "registry.db"),
		// 32 zero bytes: a well-formed Ed25519 public key.
		"CARLOS_RELEASE_PUBKEY=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
		"CARLOS_SYSTEM_OPERATORS=" + mediaWitnessOperator,
		"CARLOS_STORE_BACKEND=aws",
		"CARLOS_STORE_REGION=" + testMediaRegion,
		"CARLOS_STORE_BUCKET_PREFIX=" + testMediaPrefix,
		"CARLOS_STORE_USER_BOUNDARY=arn:aws:iam::" + testMediaAccount + ":policy/store-boundary",
		"AWS_ENDPOINT_URL=" + w.stub.srv.URL,
		"AWS_REGION=" + testMediaRegion,
		"AWS_ACCESS_KEY_ID=AKIASTUBSTUBSTUBSTUB",
		"AWS_SECRET_ACCESS_KEY=stub",
		"AWS_EC2_METADATA_DISABLED=true",
		"NO_PROXY=127.0.0.1",
	}, extra...)
}

// holdLoopbackAddr picks a free loopback address and keeps it for the test's
// life, for a serve the test starts to listen on or as an address where
// nothing listens. Choosing a port and letting it go left a gap in which
// anything else on the machine could take it before serve did (discussion
// 2030).
//
// The socket is bound with SO_REUSEADDR and never listens. While it is open
// Linux gives the port to no automatic bind and no outgoing connection, but
// lets another SO_REUSEADDR socket, as Go's listeners are, bind it by number.
// Elsewhere that second bind is refused, so there the port is let go at once.
func holdLoopbackAddr(t *testing.T) string {
	t.Helper()
	syscall.ForkLock.RLock()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	release := func() { _ = syscall.Close(fd) }
	if runtime.GOOS == "linux" {
		t.Cleanup(release)
	} else {
		defer release()
	}
	if err := syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("127.0.0.1:%d", sa.(*syscall.SockaddrInet4).Port)
}

// mintMediaToken makes the operator's CLI token in the database the console
// is about to open, through the same store calls `carlos auth login` drives.
func mintMediaToken(t *testing.T, db string) string {
	t.Helper()
	st, err := console.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now()
	user, device, err := st.NewCLIAuth("media witness", "127.0.0.1", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApproveCLIAuth(user, mediaWitnessOperator, now); err != nil {
		t.Fatal(err)
	}
	_, token, _, err := st.PollCLIAuth(device, now)
	if err != nil || token == "" {
		t.Fatalf("mint token: %q, %v", token, err)
	}
	return token
}

// runningConsole is a serve process that reached its listener.
type runningConsole struct {
	addr, token string

	mu    sync.Mutex
	log   strings.Builder
	lines chan struct{} // receives after each log line, when nobody has yet
}

// waitFor blocks until the log holds line, or fails after d.
func (c *runningConsole) waitFor(t *testing.T, line string, d time.Duration) {
	t.Helper()
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	for !strings.Contains(c.output(), line) {
		select {
		case <-c.lines:
		case <-deadline.C:
			t.Fatalf("the log never said %q:\n%s", line, c.output())
		}
	}
}

func (c *runningConsole) output() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.log.String()
}

// boot starts serve and returns once it logs its listener, which it does with
// the socket already open. The console is stopped when the test ends.
func (w mediaWitness) boot(t *testing.T, extra ...string) *runningConsole {
	t.Helper()
	dir := t.TempDir()
	addr := holdLoopbackAddr(t)
	c := &runningConsole{addr: addr, token: mintMediaToken(t, filepath.Join(dir, "console.db")), lines: make(chan struct{}, 1)}
	if w.seed != nil {
		w.seed(t, filepath.Join(dir, "console.db"))
	}
	cmd := exec.Command(w.bin, "serve")
	cmd.Dir = dir
	cmd.Env = w.env(dir, addr, extra...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	listening := make(chan struct{})
	drained := make(chan struct{})
	var readErr error // the scanner's, set before drained closes
	go func() {
		defer close(drained)
		var once sync.Once
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			c.mu.Lock()
			c.log.WriteString(sc.Text() + "\n")
			c.mu.Unlock()
			select {
			case c.lines <- struct{}{}:
			default:
			}
			if strings.Contains(sc.Text(), "listening on") {
				once.Do(func() { close(listening) })
			}
		}
		readErr = sc.Err()
	}()
	// wait reaps serve once, after its stderr is drained (StderrPipe's
	// rule), and answers how it ended.
	var waitOnce sync.Once
	var waitErr error
	wait := func() error {
		<-drained
		waitOnce.Do(func() { waitErr = cmd.Wait() })
		return waitErr
	}
	// waitWithin reaps serve, killing it first if it has not ended within
	// d: a serve that closed its stderr but kept running would otherwise
	// hold the test past its own timeouts. After the kill it also closes
	// the stderr pipe, so the reader ends even when a grandchild that
	// inherited stderr keeps it open. killed says the test ended it.
	waitWithin := func(d time.Duration) (killed bool, err error) {
		done := make(chan error, 1)
		go func() { done <- wait() }()
		select {
		case err = <-done:
			return false, err
		case <-time.After(d):
			_ = cmd.Process.Kill()
			_ = stderr.Close()
			return true, <-done
		}
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_, _ = waitWithin(30 * time.Second)
	})
	select {
	case <-listening:
	case <-drained:
		// Say how it ended: an exit status, a signal, or (with the process
		// still running) a stderr the test could not read.
		if readErr != nil {
			t.Fatalf("serve's stderr could not be read before it listened: %v\n%s", readErr, c.output())
		}
		// The time is for matching against the machine's log (an OOM kill).
		killed, err := waitWithin(10 * time.Second)
		how := exitDescription(err, cmd.ProcessState)
		if killed {
			how = "stderr closed but it kept running, so the test killed it"
		}
		t.Fatalf("serve exited before listening (%s, %v after its start at %s):\n%s",
			how, time.Since(started).Round(time.Millisecond),
			started.UTC().Format(time.RFC3339Nano), c.output())
	case <-time.After(90 * time.Second):
		t.Fatalf("serve did not reach its listener:\n%s", c.output())
	}
	return c
}

// exitDescription says how a reaped process ended, with the signal named
// when one ended it.
func exitDescription(err error, ps *os.ProcessState) string {
	if ps == nil {
		return fmt.Sprintf("not reaped: %v", err)
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return fmt.Sprintf("killed by signal %d (%v), pid %d", ws.Signal(), ws.Signal(), ps.Pid())
	}
	return fmt.Sprintf("%v, pid %d", ps, ps.Pid())
}

// mediaStatus is the part of GET /api/cli/system/media the wiring decides.
type mediaStatus struct {
	Configured bool              `json:"configured"`
	Region     string            `json:"region"`
	Checks     map[string]string `json:"checks"`
	Image      struct {
		Digest string `json:"digest"`
	} `json:"image"`
}

// status reads system media status as the CLI does.
func (c *runningConsole) status(t *testing.T) mediaStatus {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://"+c.addr+"/api/cli/system/media", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	client := &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("system media status: %v\n%s", err, c.output())
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("system media status: %d %s\n%s", resp.StatusCode, body, c.output())
	}
	var out mediaStatus
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("system media status: %v: %s", err, body)
	}
	return out
}

// operatorStatus is what `carlos system media status` prints to the operator,
// from the real CLI logged in to this console.
func (c *runningConsole) operatorStatus(t *testing.T, carlos string) string {
	t.Helper()
	dir := t.TempDir()
	origin := "http://" + c.addr
	creds, err := json.Marshal(map[string]any{"version": 1, "credentials": []map[string]string{
		{"console": origin, "address": mediaWitnessOperator, "token": c.token},
	}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "credentials")
	if err := os.WriteFile(path, creds, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, carlos, "system", "media", "status", "--console", origin)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "CARLOS_CREDENTIALS=" + path, "NO_PROXY=127.0.0.1"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("carlos system media status: %v\n%s", err, out)
	}
	return string(out)
}

// refusal runs serve expecting it to stop at boot, and answers what it said.
func (w mediaWitness) refusal(t *testing.T, extra ...string) string {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, w.bin, "serve")
	cmd.Dir = dir
	cmd.Env = w.env(dir, holdLoopbackAddr(t), extra...)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("serve did not stop:\n%s", out)
	}
	if err == nil {
		t.Fatalf("serve exited 0:\n%s", out)
	}
	return string(out)
}

// TestServeMediaWiring is the production-wired witness: the built console,
// through serve, with only the cloud's HTTP endpoint replaced.
func TestServeMediaWiring(t *testing.T) {
	if os.Geteuid() == 0 {
		// rootaws.ScrubEnvironment drops AWS_ENDPOINT_URL for root, and these
		// clients must never reach AWS.
		t.Skip("the stub endpoint is scrubbed from a console running as root")
	}
	bin, binDir := buildConsole(t)
	carlos := filepath.Join(binDir, "carlos")
	if out, err := exec.Command("go", "build", "-o", carlos, "../..").CombinedOutput(); err != nil {
		t.Fatalf("build carlos: %v\n%s", err, out)
	}

	t.Run("an engine reaches the door and the checks", func(t *testing.T) {
		w := mediaWitness{bin: bin, stub: newMediaCloudStub(t)}
		c := w.boot(t, "CARLOS_STORE_CONVERSION=1", "CARLOS_MEDIA_ENGINE="+testMediaEngine(t, nil))
		got := c.status(t)
		if !got.Configured || got.Region != testMediaRegion || got.Image.Digest != testMediaDigest {
			t.Fatalf("status = %+v\n%s", got, c.output())
		}
		// Each class's check went through the real ECS adapter to the stub.
		revisions := w.stub.revisionCalls()
		for class, arn := range testMediaConfig().TaskDefinitions {
			if _, ok := got.Checks[class]; !ok {
				t.Errorf("no check for class %s in %v", class, got.Checks)
			}
			if revisions[arn] == 0 {
				t.Errorf("revision %s never reached the ECS client", arn)
			}
		}
		if n := w.stub.identityCalls(); n != 1 {
			t.Errorf("GetCallerIdentity called %d times, want once", n)
		}
	})

	t.Run("no media settings is a console with no engine", func(t *testing.T) {
		w := mediaWitness{bin: bin, stub: newMediaCloudStub(t)}
		c := w.boot(t)
		got := c.status(t)
		if got.Configured || got.Region != "" || got.Image.Digest != "" || len(got.Checks) != 0 {
			t.Fatalf("status = %+v", got)
		}
		if n := w.stub.identityCalls(); n != 0 {
			t.Errorf("GetCallerIdentity called %d times with nothing configured", n)
		}
		if n := len(w.stub.revisionCalls()); n != 0 {
			t.Errorf("%d revisions read with nothing configured", n)
		}
	})

	t.Run("conversion alone wires no engine", func(t *testing.T) {
		w := mediaWitness{bin: bin, stub: newMediaCloudStub(t)}
		c := w.boot(t, "CARLOS_STORE_CONVERSION=1")
		if got := c.status(t); got.Configured || got.Region != "" {
			t.Fatalf("status = %+v", got)
		}
		if n := w.stub.identityCalls(); n != 1 {
			t.Errorf("GetCallerIdentity called %d times, want once", n)
		}
	})

	t.Run("a cloud that refuses leaves the console up with media off", func(t *testing.T) {
		w := mediaWitness{bin: bin, stub: newMediaCloudStub(t)}
		w.stub.denyIdentity("InvalidClientTokenId")
		c := w.boot(t, "CARLOS_STORE_CONVERSION=1", "CARLOS_MEDIA_ENGINE="+testMediaEngine(t, nil))
		if got := c.status(t); got.Configured || got.Region != "" {
			t.Fatalf("status = %+v", got)
		}
		if n := strings.Count(c.output(), strings.TrimSuffix(mediaOffAtBoot, "%v")); n != 1 {
			t.Fatalf("the boot log says media is off %d times, want once:\n%s", n, c.output())
		}
		if got := c.operatorStatus(t, carlos); got != "engine   not configured\n" {
			t.Fatalf("carlos system media status printed %q", got)
		}
		if strings.Contains(c.output(), mediaCloudSecret) {
			t.Fatalf("the boot log repeats the cloud's answer:\n%s", c.output())
		}
		if !strings.Contains(c.output(), "sts GetCallerIdentity: InvalidClientTokenId (HTTP 403)") {
			t.Fatalf("the boot log does not name the step and the code:\n%s", c.output())
		}
	})

	t.Run("a cloud that answers later turns media on and starts the pass", func(t *testing.T) {
		// Branch review round 1, P2-2: a row running when the console
		// started must be tracked once the cloud answers, not after the
		// next start.
		w := mediaWitness{bin: bin, stub: newMediaCloudStub(t), seed: seedRunningMediaRow}
		w.stub.denyIdentity("InvalidClientTokenId")
		c := w.boot(t, "CARLOS_STORE_CONVERSION=1", "CARLOS_MEDIA_ENGINE="+testMediaEngine(t, nil))
		if got := c.status(t); got.Configured {
			t.Fatalf("status before the cloud answers = %+v", got)
		}
		if n := w.stub.listTasksCalls(); n != 0 {
			t.Fatalf("%d ListTasks before the cloud answered: a pass ran with no engine", n)
		}
		w.stub.allowIdentity()
		const on = "console: media conversion is on: the cloud answered"
		c.waitFor(t, on, 2*time.Minute)
		got := c.status(t)
		if !got.Configured || got.Region != testMediaRegion || got.Image.Digest != testMediaDigest {
			t.Fatalf("status after the cloud answered = %+v\n%s", got, c.output())
		}
		if out := c.operatorStatus(t, carlos); strings.Contains(out, "not configured") {
			t.Fatalf("carlos system media status printed %q", out)
		}
		// The pass runs: it lists ECS's tasks to recover the seeded row.
		select {
		case <-w.stub.listed:
		case <-time.After(time.Minute):
			t.Fatalf("the pass never listed ECS's tasks:\n%s", c.output())
		}
		for line, want := range map[string]int{strings.TrimSuffix(mediaOffAtBoot, "%v"): 1, on: 1} {
			if n := strings.Count(c.output(), line); n != want {
				t.Fatalf("the log says %q %d times, want %d:\n%s", line, n, want, c.output())
			}
		}
	})

	t.Run("a secret in the error code stays out of the log", func(t *testing.T) {
		w := mediaWitness{bin: bin, stub: newMediaCloudStub(t)}
		w.stub.denyIdentity(mediaCloudSecret)
		c := w.boot(t, "CARLOS_STORE_CONVERSION=1", "CARLOS_MEDIA_ENGINE="+testMediaEngine(t, nil))
		if strings.Contains(c.output(), mediaCloudSecret) {
			t.Fatalf("the boot log repeats the response's error code:\n%s", c.output())
		}
		if n := strings.Count(c.output(), strings.TrimSuffix(mediaOffAtBoot, "%v")); n != 1 {
			t.Fatalf("the boot log says media is off %d times, want once:\n%s", n, c.output())
		}
		if !strings.Contains(c.output(), "sts GetCallerIdentity: HTTP 403") {
			t.Fatalf("the boot log does not name the step and the status:\n%s", c.output())
		}
	})

	t.Run("a transport failure keeps its URL out of the log", func(t *testing.T) {
		w := mediaWitness{bin: bin, stub: newMediaCloudStub(t)}
		// Nothing listens here, and the SDK's error quotes the request URL.
		c := w.boot(t, "CARLOS_STORE_CONVERSION=1", "CARLOS_MEDIA_ENGINE="+testMediaEngine(t, nil),
			"AWS_ENDPOINT_URL_STS=http://"+holdLoopbackAddr(t)+"/"+mediaCloudSecret)
		if got := c.status(t); got.Configured {
			t.Fatalf("status = %+v", got)
		}
		if n := strings.Count(c.output(), strings.TrimSuffix(mediaOffAtBoot, "%v")); n != 1 {
			t.Fatalf("the boot log says media is off %d times, want once:\n%s", n, c.output())
		}
		if strings.Contains(c.output(), mediaCloudSecret) {
			t.Fatalf("the boot log repeats the request URL:\n%s", c.output())
		}
	})

	t.Run("bad settings stop the boot", func(t *testing.T) {
		const secret = "hunter2-do-not-print"
		foreign := func(c *mediaaws.Config) {
			c.AccountID = "210987654321"
			c.ConversionRole = "arn:aws:iam::210987654321:role/media-conversion"
			for k, v := range c.TaskDefinitions {
				c.TaskDefinitions[k] = strings.Replace(v, testMediaAccount, "210987654321", 1)
			}
		}
		for _, tc := range []struct {
			name string
			env  []string
			want string
		}{
			{"malformed engine", []string{"CARLOS_STORE_CONVERSION=1", `CARLOS_MEDIA_ENGINE={"token":"` + secret + `"}`}, "CARLOS_MEDIA_ENGINE"},
			{"engine that is not JSON", []string{"CARLOS_STORE_CONVERSION=1", "CARLOS_MEDIA_ENGINE=" + secret}, "CARLOS_MEDIA_ENGINE"},
			{"engine without conversion", []string{"CARLOS_MEDIA_ENGINE=" + testMediaEngine(t, nil)}, "CARLOS_STORE_CONVERSION=1"},
			{"another prefix", []string{"CARLOS_STORE_CONVERSION=1", "CARLOS_MEDIA_ENGINE=" + testMediaEngine(t, func(c *mediaaws.Config) { c.StorePrefix = "other-" })}, "CARLOS_STORE_BUCKET_PREFIX"},
			{"another account", []string{"CARLOS_STORE_CONVERSION=1", "CARLOS_MEDIA_ENGINE=" + testMediaEngine(t, foreign)}, "account"},
			{"custom store endpoint", []string{"CARLOS_STORE_CONVERSION=1", "CARLOS_STORE_ENDPOINT=http://127.0.0.1:9", "CARLOS_MEDIA_ENGINE=" + testMediaEngine(t, nil)}, "CARLOS_STORE_ENDPOINT"},
			{"malformed security group", []string{"CARLOS_STORE_CONVERSION=1", "CARLOS_MEDIA_ENGINE=" + testMediaEngine(t, func(c *mediaaws.Config) { c.SecurityGroup = "sg-1" })}, "security_group"},
			{"malformed subnet", []string{"CARLOS_STORE_CONVERSION=1", "CARLOS_MEDIA_ENGINE=" + testMediaEngine(t, func(c *mediaaws.Config) { c.Subnets = []string{"subnet-1"} })}, "subnet"},
			{"malformed limits", []string{"CARLOS_STORE_CONVERSION=1", "CARLOS_MEDIA_ENGINE=" + testMediaEngine(t, nil), "CARLOS_MEDIA_LIMITS=short=none"}, "CARLOS_MEDIA_LIMITS"},
			{"conversion misspelt", []string{"CARLOS_STORE_CONVERSION=yes"}, "CARLOS_STORE_CONVERSION"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				w := mediaWitness{bin: bin, stub: newMediaCloudStub(t)}
				out := w.refusal(t, tc.env...)
				if !strings.Contains(out, tc.want) {
					t.Fatalf("the refusal does not name %s:\n%s", tc.want, out)
				}
				if strings.Contains(out, secret) {
					t.Fatalf("the refusal prints the setting's value:\n%s", out)
				}
			})
		}
	})
}

// seedRunningMediaRow writes, into the console's database, a row running
// when the console starts, with no task ARN saved: only a running media
// pass reaches ECS for it.
func seedRunningMediaRow(t *testing.T, db string) {
	t.Helper()
	st, err := console.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	h, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	now := time.Now().UnixMilli()
	if _, err := h.Exec(`INSERT INTO media_jobs
		(account, app, incarnation, job_id, key, etag, bytes, preset, class, bucket, state, submitted_at,
		 execution_id, dispatched_at, granted_s, deadline_s, task_stopped)
		VALUES ('acct', 'app', 'i', 'j', 'uploads/a.mov', 'e', 1, 'video-720p', 'short', 'b', 'running', ?,
		 '0123456789abcdef0123456789abcdef', ?, 600, 600, 0)`, now, now); err != nil {
		t.Fatal(err)
	}
}
