//go:build linux && rootrunner

package host

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/ec2rolecreds"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"golang.org/x/crypto/acme/autocert"
)

const terminateWitnessUnit = "ha-terminate-witness.service"
const terminateWitnessRoot = "/var/lib/ha-terminate-witness"
const terminateWitnessBucket = "carlos-dev-640012953448"
const terminateLockPath = "/data/instances/" + lifecycleHost + "/lock.json"

// The fixture tenant accepts the production generation socket as well as the
// legacy socket handled by the lifecycle fixture. It keeps SQLite open until
// the installed instance unit terminates it.
func init() {
	if len(os.Args) != 5 || os.Args[1] != "--socket" || os.Args[3] != "--db" || os.Args[4] != provision.NestedDBPath("/data", lifecycleHost) {
		return
	}
	pattern := "^" + regexp.QuoteMeta(provision.InstanceRunDir(lifecycleHost)) + `/g[1-9][0-9]*/app\.sock$`
	if !regexp.MustCompile(pattern).MatchString(os.Args[2]) {
		return
	}
	db, err := sql.Open("sqlite", os.Args[4])
	if err != nil {
		panic(err)
	}
	if _, err = db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE IF NOT EXISTS lifecycle (value TEXT)"); err != nil {
		panic(err)
	}
	listener, err := net.Listen("unix", os.Args[2])
	if err != nil {
		panic(err)
	}
	if err = http.Serve(listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "lifecycle tenant") })); err != nil {
		panic(err)
	}
	os.Exit(0)
}

// This payload uses the agent entry and shutdown code, including its generation
// arming checks. The cold placement payload normally composes a smaller service.
func terminateRootAgent(t *testing.T) {
	// The W6 ingress drain witness runs this same agent with a fake target
	// health reader in place of the AWS adapter (the runner has no NLB).
	if os.Getenv(ingressRootFakeEnv) == "1" {
		ingressRootArmFake()
	}
	store := release.NewDirStore(os.Getenv("CARLOS_DEPLOYMENT_DIR"))
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_S3_ENDPOINT", os.Getenv("COLD_ROOT_DATA_ENDPOINT"))
	t.Setenv("AWS_ENDPOINT_URL_S3", os.Getenv("COLD_ROOT_DATA_ENDPOINT"))
	t.Setenv("CARLOS_SWAP", "overlap")
	t.Setenv("CARLOS_REGION", "ie")
	t.Setenv("CARLOS_AWS_REGION", "eu-west-1")
	t.Setenv("CARLOS_HIBERNATE_IDLE", "1h")
	t.Setenv("CARLOS_PUBLIC_IP", "127.0.0.1")
	t.Setenv("CARLOS_PRIVATE_IP", "127.0.0.1")
	coldRootSeedCertificates(t, store, autocert.DirCache("/data/acme"))
	for _, ref := range []string{"leo", "sophie"} {
		lifecycleCheck(t, "remove unused logical peer", store.Delete(t.Context(), edgesFileKey(ref)))
	}
	RunAgent([]string{"--registry", "/data/registry.db", "--https", "127.0.0.1:443", "--http", "127.0.0.1:80"})
}

type terminateEvent struct {
	At    time.Time       `json:"at"`
	Kind  string          `json:"kind"`
	Lock  json.RawMessage `json:"lock,omitempty"`
	Error string          `json:"error,omitempty"`
	Units string          `json:"units,omitempty"`
}

type terminateMirror struct {
	client  *s3.Client
	prefix  string
	mu      sync.Mutex
	failure string
	command func(context.Context, string, ...string) ([]byte, error)
}

func newTerminateMirror(t *testing.T, run string) *terminateMirror {
	// No default config chain: the fixture installs fake credentials and S3
	// overrides. This client always uses IMDSv2 and the regional HTTPS endpoint.
	transport := &http.Transport{Proxy: nil}
	client := &http.Client{Transport: transport, Timeout: 15 * time.Second}
	metadata := imds.New(imds.Options{HTTPClient: client, Endpoint: "http://169.254.169.254", ClientEnableState: imds.ClientEnabled})
	creds := aws.NewCredentialsCache(ec2rolecreds.New(func(o *ec2rolecreds.Options) { o.Client = metadata }))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, err := creds.Retrieve(ctx)
	lifecycleCheck(t, "runner role credentials", err)
	return &terminateMirror{client: s3.NewFromConfig(aws.Config{Region: "eu-west-1", Credentials: creds, HTTPClient: client, RetryMaxAttempts: 2}, func(o *s3.Options) {
		o.BaseEndpoint = aws.String("https://s3.eu-west-1.amazonaws.com")
		o.UsePathStyle = true
	}), prefix: "root-runner/" + run + "/"}
}

func (m *terminateMirror) put(key string, raw []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := m.client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(terminateWitnessBucket), Key: aws.String(m.prefix + key), Body: bytes.NewReader(raw)})
	return err
}

func (m *terminateMirror) event(e terminateEvent) error {
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return m.put(fmt.Sprintf("events/%d-%s.json", e.At.UnixNano(), e.Kind), raw)
}

func (m *terminateMirror) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != terminateLockPath {
			next.ServeHTTP(w, r)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		// Serialize lock mutation and its mirror; never acknowledge a successful
		// fixture PUT until its exact bytes have been stored off the runner.
		m.mu.Lock()
		defer m.mu.Unlock()
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		if rec.Code >= 200 && rec.Code < 300 {
			err = m.event(terminateEvent{At: time.Now().UTC(), Kind: "lock-write", Lock: json.RawMessage(raw)})
			if err != nil {
				m.failure = err.Error()
				fmt.Fprintf(os.Stderr, "lock mirror failed: %v\n", err)
				http.Error(w, "lock mirror failed", 500)
				return
			}
		}
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	})
}

const terminateJournalChunkLimit = 256 << 10
const terminateJournalTotalLimit = 16 << 20
const terminateJournalCountLimit = 900

type terminateBoundedOutput struct {
	buffer bytes.Buffer
	limit  int
}

func (b *terminateBoundedOutput) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buffer.Len() {
		return 0, fmt.Errorf("observer command output exceeds %d bytes", b.limit)
	}
	return b.buffer.Write(p)
}

func (m *terminateMirror) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if m.command != nil {
		return m.command(ctx, name, args...)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	out := &terminateBoundedOutput{limit: terminateJournalChunkLimit}
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Run()
	return out.buffer.Bytes(), err
}

func (m *terminateMirror) observerPut(ctx context.Context, key string, raw []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err := m.client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(terminateWitnessBucket), Key: aws.String(m.prefix + key), Body: bytes.NewReader(raw)})
	return err
}

func (m *terminateMirror) observerEvent(ctx context.Context, e terminateEvent) error {
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return m.observerPut(ctx, fmt.Sprintf("events/%d-%s.json", e.At.UnixNano(), e.Kind), raw)
}

func (m *terminateMirror) observerError(ctx context.Context, step string, err error) {
	if err == nil || ctx.Err() != nil {
		return
	}
	message := err.Error()
	if len(message) > 2048 {
		message = message[:2048]
	}
	fmt.Fprintf(os.Stderr, "observer %s: %s\n", step, message)
	_ = m.observerEvent(ctx, terminateEvent{At: time.Now().UTC(), Kind: step + "-error", Error: message})
}

func (m *terminateMirror) journal(ctx context.Context, cursors [2]string) ([]byte, [2]string, error) {
	var journal []byte
	for i := range cursors {
		args := []string{"-b", "--no-pager", "--quiet", "--utc", "-o", "short-iso-precise", "--show-cursor"}
		if cursors[i] != "" {
			args = append(args, "--after-cursor="+cursors[i])
		}
		if i == 0 {
			args = append(args, "-u", "carlos-edge.service", "-u", "carlos-instance-control.service", "-u", "carlos-instance*", "-u", terminateWitnessUnit)
		} else {
			args = append(args, "_PID=1")
		}
		raw, err := m.run(ctx, "journalctl", args...)
		if err != nil {
			return nil, cursors, fmt.Errorf("journal source %d: %w", i, err)
		}
		for _, line := range strings.SplitAfter(string(raw), "\n") {
			if strings.HasPrefix(line, "-- cursor: ") {
				cursors[i] = strings.TrimSpace(strings.TrimPrefix(line, "-- cursor: "))
			} else {
				journal = append(journal, line...)
			}
		}
		if len(journal) > terminateJournalChunkLimit {
			return nil, cursors, fmt.Errorf("journal chunk exceeds %d bytes", terminateJournalChunkLimit)
		}
	}
	return journal, cursors, nil
}

type terminateJournalStream struct {
	cursors   [2]string
	seq, size int
}

func (m *terminateMirror) streamJournal(ctx context.Context, stream *terminateJournalStream) error {
	if stream.seq >= terminateJournalCountLimit || stream.size >= terminateJournalTotalLimit {
		return fmt.Errorf("journal stream limit reached")
	}
	raw, cursors, err := m.journal(ctx, stream.cursors)
	if err != nil {
		return err
	}
	if len(raw) > terminateJournalTotalLimit-stream.size {
		return fmt.Errorf("journal stream byte limit reached")
	}
	if len(raw) > 0 {
		if err := m.observerPut(ctx, fmt.Sprintf("journal/%06d.txt", stream.seq), raw); err != nil {
			return err
		}
		stream.seq++
		stream.size += len(raw)
	}
	stream.cursors = cursors
	return nil
}

func (m *terminateMirror) observe(ctx context.Context) {
	journalTick := time.NewTicker(2 * time.Second)
	heartbeatTick := time.NewTicker(10 * time.Second)
	defer journalTick.Stop()
	defer heartbeatTick.Stop()
	stream := &terminateJournalStream{}
	streamFailed := false
	attempts := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-journalTick.C:
			if attempts < terminateJournalCountLimit {
				attempts++
				if err := m.streamJournal(ctx, stream); err != nil {
					if !streamFailed {
						m.observerError(ctx, "journal-stream", err)
					}
					streamFailed = true
				} else {
					streamFailed = false
				}
				if attempts == terminateJournalCountLimit {
					m.observerError(ctx, "journal-stream", fmt.Errorf("journal polling limit reached"))
				}
			}
		case <-heartbeatTick.C:
			m.mu.Lock()
			failure := m.failure
			m.mu.Unlock()
			err := m.observerEvent(ctx, terminateEvent{At: time.Now().UTC(), Kind: "heartbeat", Error: failure})
			m.observerError(ctx, "heartbeat", err)
		}
	}
}

func (m *terminateMirror) finish(at time.Time) {
	ctx := context.Background()
	m.observerError(ctx, "sigterm", m.observerEvent(ctx, terminateEvent{At: at, Kind: "sigterm"}))
	units, err := m.run(ctx, "systemctl", "show", "carlos-edge.service", "carlos-instance-control.service", "-p", "Id", "-p", "ActiveState", "-p", "SubState", "-p", "MainPID")
	m.observerError(ctx, "unit-state", err)
	m.mu.Lock()
	failure := m.failure
	m.mu.Unlock()
	m.observerError(ctx, "unit-stop", m.observerEvent(ctx, terminateEvent{At: time.Now().UTC(), Kind: "unit-stop", Units: string(units), Error: failure}))
	journal, _, err := m.journal(ctx, [2]string{})
	if err != nil {
		m.observerError(ctx, "journal", err)
	} else {
		m.observerError(ctx, "journal", m.observerPut(ctx, "journal.txt", journal))
	}
}

func TestRootHATerminateRelease(t *testing.T) {
	run := os.Getenv("HA_TERMINATE_RUN")
	if run == "" {
		t.Skip("HA_TERMINATE_RUN is unset")
	}
	if !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,79}$`).MatchString(run) {
		t.Fatal("HA_TERMINATE_RUN must name this driver's isolated root-runner prefix")
	}
	if os.Geteuid() != 0 {
		t.Fatal("requires the designated throwaway root runner")
	}
	if os.Getenv("HA_TERMINATE_PAYLOAD") != "1" {
		terminateRootLaunch(t, run)
		return
	}
	stopped := make(chan os.Signal, 1)
	signal.Notify(stopped, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(stopped)
	mirror := newTerminateMirror(t, run)
	f := newColdRootHarness(t, "terminate", mirror.wrap)
	// An HTTP wake must succeed through the real agent before the driver can
	// terminate. The active gen unit below also rules out silently declined swap.
	deadline := time.Now().Add(2 * time.Minute)
	var code int
	var body string
	for time.Now().Before(deadline) {
		code, body, _ = f.request("leo", lifecycleHost)
		if code == 200 && body == "lifecycle tenant" {
			break
		}
		time.Sleep(time.Second)
	}
	if code != 200 || body != "lifecycle tenant" {
		t.Fatalf("real agent wake: %d %q", code, body)
	}
	units, err := f.ctl("list-units", "--all", "--plain", "--no-legend", "carlos-instance-gen@*.service")
	lifecycleCheck(t, "generation units", err)
	running := false
	for _, line := range strings.Split(units, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 4 && strings.Contains(fields[0], lifecycleHost) && fields[2] == "active" && fields[3] == "running" {
			running = true
		}
	}
	if !running {
		t.Fatalf("no running generation unit: %s", units)
	}
	t.Logf("generation unit: %s", units)
	view, err := lease.ReadLock(t.Context(), "data", "instances/"+lifecycleHost, "eu-west-1")
	lifecycleCheck(t, "held lock", err)
	iid, account, region, err := readIdentity(&http.Client{Timeout: 5 * time.Second}, imdsBase)
	lifecycleCheck(t, "runner identity", err)
	owner, ok := hafresh.ParseOwner(view.Lock.Owner)
	if !ok || !owner.HA || owner.IID != iid || iid == "" || account != "640012953448" || region != "eu-west-1" || view.Absent || view.Lock.Release != nil || !view.Lock.ExpiresAt.After(time.Now()) {
		t.Fatalf("lock not held by this runner: %+v identity=%s/%s/%s", view, iid, account, region)
	}
	raw, err := json.Marshal(view.Lock)
	lifecycleCheck(t, "ready lock encode", err)
	mirror.mu.Lock()
	failure := mirror.failure
	mirror.mu.Unlock()
	if failure != "" {
		t.Fatal("mirror failed before ready: " + failure)
	}
	lifecycleCheck(t, "initial heartbeat", mirror.event(terminateEvent{At: time.Now().UTC(), Kind: "heartbeat"}))
	observeCtx, stopObserver := context.WithCancel(context.Background())
	defer stopObserver()
	go mirror.observe(observeCtx)
	lifecycleCheck(t, "off-box ready", mirror.put("ready.json", raw))
	lifecycleCheck(t, "local ready", os.WriteFile(filepath.Join(terminateWitnessRoot, "ready"), raw, 0600))
	<-stopped
	stopObserver()
	mirror.finish(time.Now().UTC())
	// Shutdown owns the machine now. Avoid test cleanups that would start
	// systemctl jobs or unmount fixtures during the poweroff transaction.
	os.Exit(0)
}

func terminateRootLaunch(t *testing.T, run string) {
	lifecycleCheck(t, "exclusive witness state", os.Mkdir(terminateWitnessRoot, 0700))
	exe, err := os.Executable()
	lifecycleCheck(t, "witness executable", err)
	// Default dependencies retain shutdown.target Conflicts/Before. Startup
	// Before=edge reverses at shutdown: edge stops first. After=network.target
	// keeps network teardown behind the fixture's final S3 writes.
	out, err := exec.Command("systemd-run", "--unit="+terminateWitnessUnit, "--property=Type=exec", "--property=Before=carlos-edge.service", "--property=After=network.target network-online.target", "--property=DefaultDependencies=yes", "--property=TimeoutStopSec=90s", "--setenv=HA_TERMINATE_PAYLOAD=1", "--setenv=HA_TERMINATE_RUN="+run, "--setenv=TMPDIR=/var/tmp", exe, "-test.run=^TestRootHATerminateRelease$", "-test.v", "-test.timeout=30m").CombinedOutput()
	lifecycleCheck(t, string(out), err)
	out, err = exec.Command("systemctl", "show", terminateWitnessUnit, "-p", "Before", "-p", "After", "-p", "Conflicts", "-p", "DefaultDependencies", "-p", "TimeoutStopUSec").CombinedOutput()
	lifecycleCheck(t, "effective witness properties", err)
	t.Logf("effective witness properties:\n%s", out)
	props := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		k, v, _ := strings.Cut(line, "=")
		props[k] = v
	}
	has := func(key, value string) bool {
		for _, word := range strings.Fields(props[key]) {
			if word == value {
				return true
			}
		}
		return false
	}
	if !has("Before", "carlos-edge.service") || !has("Before", "shutdown.target") || !has("Conflicts", "shutdown.target") || !has("After", "network.target") || props["DefaultDependencies"] != "yes" {
		t.Fatalf("unsafe witness shutdown ordering: %s", out)
	}
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(filepath.Join(terminateWitnessRoot, "ready")); err == nil {
			t.Logf("READY lock=%s", raw)
			return
		}
		out, err := exec.Command("systemctl", "is-active", terminateWitnessUnit).CombinedOutput()
		if err != nil {
			journal, _ := exec.Command("journalctl", "-u", terminateWitnessUnit, "-u", "carlos-edge.service", "-u", "carlos-instance-control.service", "-b", "--no-pager", "-n", "150").CombinedOutput()
			t.Fatalf("witness stopped: %s\n%s", out, journal)
		}
		time.Sleep(time.Second)
	}
	out, _ = exec.Command("journalctl", "-u", terminateWitnessUnit, "-u", "carlos-edge.service", "-u", "carlos-instance-control.service", "-b", "--no-pager", "-n", "150").CombinedOutput()
	t.Fatalf("witness readiness timeout:\n%s", out)
}

func TestHATerminateMirror(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			entered, allow := make(chan []byte, 1), make(chan struct{})
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				entered <- body
				<-allow
				w.WriteHeader(status)
			}))
			defer remote.Close()
			mirror := &terminateMirror{prefix: "root-runner/test/", client: s3.NewFromConfig(aws.Config{Region: "eu-west-1", Credentials: credentials.NewStaticCredentialsProvider("fake", "fake", ""), RetryMaxAttempts: 1}, func(o *s3.Options) {
				o.BaseEndpoint = aws.String(remote.URL)
				o.UsePathStyle = true
			})}
			lock := `{"generation":1,"owner":"held"}`
			fixture := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Header().Set("ETag", `"fixture"`); w.WriteHeader(200) })
			handler := mirror.wrap(fixture)
			reply := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				handler.ServeHTTP(reply, httptest.NewRequest("PUT", terminateLockPath, strings.NewReader(lock)))
				close(done)
			}()
			var raw []byte
			select {
			case raw = <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("mirror never started")
			}
			select {
			case <-done:
				t.Error("fixture replied before mirror completed")
			default:
			}
			close(allow)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("mirror never completed")
			}
			var event terminateEvent
			if err := json.Unmarshal(raw, &event); err != nil || string(event.Lock) != lock || event.Kind != "lock-write" {
				t.Fatalf("wrong event %s: %v", raw, err)
			}
			if status == 200 {
				if reply.Code != 200 || reply.Header().Get("ETag") != `"fixture"` || mirror.failure != "" {
					t.Fatalf("successful mirror: %v failure=%s", reply, mirror.failure)
				}
			} else if reply.Code != 500 || mirror.failure == "" {
				t.Fatal("mirror failure was acknowledged as a successful lock write")
			}
			rejected := mirror.wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(412) }))
			rejectedReply := httptest.NewRecorder()
			rejected.ServeHTTP(rejectedReply, httptest.NewRequest("PUT", terminateLockPath, strings.NewReader(lock)))
			select {
			case <-entered:
				t.Fatal("rejected PUT was mirrored")
			default:
			}
			if rejectedReply.Code != 412 {
				t.Fatal(rejectedReply.Code)
			}
		})
	}
}

func TestHATerminateMirrorFinish(t *testing.T) {
	for _, fail := range []string{"", "sigterm", "systemctl", "unit-stop", "journalctl", "journal.txt", "all-uploads"} {
		t.Run("failure="+fail, func(t *testing.T) {
			var steps []string
			var events []terminateEvent
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				key := strings.TrimPrefix(r.URL.Path, "/"+terminateWitnessBucket+"/")
				step := key
				if strings.HasPrefix(key, "events/") {
					var event terminateEvent
					if err := json.NewDecoder(r.Body).Decode(&event); err != nil {
						t.Error(err)
					}
					step = event.Kind
					events = append(events, event)
				}
				steps = append(steps, step)
				if step == fail || fail == "all-uploads" {
					w.WriteHeader(http.StatusServiceUnavailable)
				}
			}))
			defer remote.Close()
			mirror := &terminateMirror{client: s3.NewFromConfig(aws.Config{Region: "eu-west-1", Credentials: credentials.NewStaticCredentialsProvider("x", "x", ""), RetryMaxAttempts: 1}, func(o *s3.Options) {
				o.BaseEndpoint = aws.String(remote.URL)
				o.UsePathStyle = true
			})}
			mirror.command = func(ctx context.Context, name string, args ...string) ([]byte, error) {
				steps = append(steps, name)
				if _, ok := ctx.Deadline(); !ok {
					t.Error("command has no deadline")
				}
				if name == fail {
					return nil, fmt.Errorf("injected %s failure", name)
				}
				if name == "systemctl" {
					return []byte("Id=carlos-edge.service\nActiveState=inactive\n"), nil
				}
				return []byte("2026-11-08T04:00:00+00:00 journal\n-- cursor: test\n"), nil
			}
			at := time.Now().UTC()
			mirror.finish(at)
			if steps[0] != "sigterm" || events[0].At != at || events[0].Units != "" || events[0].Error != "" {
				t.Fatalf("first event must be timestamp-only sigterm: %v %+v", steps, events[0])
			}
			positions := map[string]int{}
			for i, step := range steps {
				if _, ok := positions[step]; !ok {
					positions[step] = i
				}
			}
			for _, step := range []string{"systemctl", "unit-stop", "journalctl"} {
				if _, ok := positions[step]; !ok {
					t.Fatalf("did not attempt %s after failure: %v", step, steps)
				}
			}
			if positions["systemctl"] >= positions["unit-stop"] || positions["unit-stop"] >= positions["journalctl"] {
				t.Fatalf("wrong shutdown evidence order: %v", steps)
			}
			if fail != "" && fail != "all-uploads" {
				errorStep := map[string]string{"systemctl": "unit-state", "journalctl": "journal", "journal.txt": "journal"}[fail]
				if errorStep == "" {
					errorStep = fail
				}
				if _, ok := positions[errorStep+"-error"]; !ok {
					t.Fatalf("failure not reported: %v", steps)
				}
			}
		})
	}
}

func TestHATerminateMirrorJournal(t *testing.T) {
	var keys []string
	var bodies []string
	fail := true
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		keys = append(keys, r.URL.Path)
		bodies = append(bodies, string(raw))
		if fail {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer remote.Close()
	mirror := &terminateMirror{client: s3.NewFromConfig(aws.Config{Region: "eu-west-1", Credentials: credentials.NewStaticCredentialsProvider("x", "x", ""), RetryMaxAttempts: 1}, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(remote.URL)
		o.UsePathStyle = true
	})}
	var calls [][]string
	mirror.command = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, args)
		if args[len(args)-1] == "_PID=1" {
			return []byte("systemd stop job\n-- cursor: manager\n"), nil
		}
		return []byte("edge: draining and shutting down\n-- cursor: units\n"), nil
	}
	ctx := context.Background()
	stream := &terminateJournalStream{}
	if mirror.streamJournal(ctx, stream) == nil || *stream != (terminateJournalStream{}) {
		t.Fatalf("failed upload advanced journal: %+v", stream)
	}
	fail = false
	if err := mirror.streamJournal(ctx, stream); err != nil {
		t.Fatal(err)
	}
	if stream.seq != 1 || stream.cursors != [2]string{"units", "manager"} || stream.size != len(bodies[1]) {
		t.Fatalf("wrong progress: %+v", stream)
	}
	if err := mirror.streamJournal(ctx, stream); err != nil {
		t.Fatal(err)
	}
	if keys[0] != keys[1] || !strings.HasSuffix(keys[2], "/journal/000001.txt") || strings.Contains(bodies[1], "-- cursor:") || !strings.Contains(bodies[1], "systemd stop job") {
		t.Fatalf("wrong chunks: %v %v", keys, bodies)
	}
	if !strings.Contains(strings.Join(calls[4], " "), "--after-cursor=units") || !strings.Contains(strings.Join(calls[5], " "), "--after-cursor=manager") {
		t.Fatalf("cursors not resumed: %v", calls)
	}
	for _, capped := range []terminateJournalStream{{seq: terminateJournalCountLimit}, {size: terminateJournalTotalLimit}, {size: terminateJournalTotalLimit - 1}} {
		if err := mirror.streamJournal(ctx, &capped); err == nil {
			t.Fatal("stream exceeded bound")
		}
	}
	mirror.command = func(context.Context, string, ...string) ([]byte, error) {
		return bytes.Repeat([]byte("x"), terminateJournalChunkLimit+1), nil
	}
	if err := mirror.streamJournal(ctx, &terminateJournalStream{}); err == nil {
		t.Fatal("oversized chunk accepted")
	}
	mirror.command = nil
	if raw, err := mirror.run(ctx, "head", "-c", "262145", "/dev/zero"); err == nil || len(raw) > terminateJournalChunkLimit {
		t.Fatalf("real command exceeded bound: size=%d err=%v", len(raw), err)
	}
	out := &terminateBoundedOutput{limit: 3}
	if _, err := out.Write([]byte("four")); err == nil || out.buffer.Len() != 0 {
		t.Fatal("command output bound not enforced")
	}
}
