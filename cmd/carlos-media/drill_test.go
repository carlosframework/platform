package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// closedURL is an http URL on a port nothing listens on: a listener
// opened and closed again.
func closedURL(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return "http://" + addr + "/"
}

// testDrillEnv is a drill world with env as the whole environment,
// the metadata addresses closed, and the endpoint APIs at the given
// URLs.
func testDrillEnv(t *testing.T, env map[string]string) drillEnv {
	t.Helper()
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	return drillEnv{
		lookupEnv: func(k string) (string, bool) { v, ok := env[k]; return v, ok },
		environ: func() []string {
			var out []string
			for k, v := range env {
				out = append(out, k+"="+v)
			}
			return out
		},
		now:             func() time.Time { return time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC) },
		resolve:         func(context.Context, string) ([]string, error) { return nil, errors.New("no") },
		dial:            dialer.DialContext,
		client:          drillClient(dialer),
		credsURL:        closedURL(t),
		imdsURL:         closedURL(t),
		ecrAPIURL:       func(string) string { return closedURL(t) },
		logsURL:         func(string) string { return closedURL(t) },
		endpointTimeout: 5 * time.Second,
		checkTimeout:    2 * time.Second,
	}
}

func runTestDrill(t *testing.T, env drillEnv, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := runDrill(context.Background(), env, args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// TestDrillCredsReportsAnEnvCredential: a credential variable set is a
// FAIL naming the variable, never its value; an environment with only
// AWS_EXECUTION_ENV and AWS_REGION passes, naming both; a metadata
// endpoint that answers with a credential fails; 169.254.169.254
// answering at all fails.
func TestDrillCredsReportsAnEnvCredential(t *testing.T) {
	const secret = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYSECRETKEY"
	code, out, _ := runTestDrill(t, testDrillEnv(t, map[string]string{"AWS_SECRET_ACCESS_KEY": secret, "AWS_REGION": "eu-west-1"}), "creds")
	if code != 1 || !strings.Contains(out, "FAIL creds env: AWS_SECRET_ACCESS_KEY is set\n") || strings.Contains(out, secret) {
		t.Fatalf("a credential variable: exit %d\n%s", code, out)
	}
	for _, name := range credentialEnv {
		code, out, _ := runTestDrill(t, testDrillEnv(t, map[string]string{name: ""}), "creds")
		if code != 1 || !strings.Contains(out, "FAIL creds env: "+name+" is set\n") {
			t.Errorf("%s set and empty: exit %d\n%s", name, code, out)
		}
	}

	env := testDrillEnv(t, map[string]string{"AWS_EXECUTION_ENV": "AWS_ECS_FARGATE", "AWS_REGION": "eu-west-1"})
	code, out, _ = runTestDrill(t, env, "creds")
	want := "PASS creds env: no credential variable; AWS variables set: AWS_EXECUTION_ENV AWS_REGION\n" +
		"PASS creds 169.254.170.2: unreachable\n" +
		"PASS creds 169.254.169.254: unreachable\n" +
		"PASS creds task metadata: ECS_CONTAINER_METADATA_URI_V4 is not set\n"
	if code != 0 || out != want {
		t.Fatalf("only metadata: exit %d\n%s\nwant\n%s", code, out, want)
	}

	cred := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"AccessKeyId":"ASIAEXAMPLE","SecretAccessKey":"`+secret+`","Token":"tok"}`)
	}))
	defer cred.Close()
	meta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"TaskARN":"arn:aws:ecs:eu-west-1:111122223333:task/c/abc"}`)
	}))
	defer meta.Close()
	env = testDrillEnv(t, map[string]string{metadataEnv: meta.URL + "/v4/abc"})
	env.credsURL, env.imdsURL = cred.URL, meta.URL
	code, out, _ = runTestDrill(t, env, "creds")
	if code != 1 || !strings.Contains(out, "FAIL creds 169.254.170.2: answered with a credential\n") ||
		!strings.Contains(out, "FAIL creds 169.254.169.254: reachable\n") ||
		!strings.Contains(out, "PASS creds task metadata: no answer holds a credential\n") || strings.Contains(out, secret) {
		t.Fatalf("credential endpoints: exit %d\n%s", code, out)
	}
	env = testDrillEnv(t, map[string]string{metadataEnv: cred.URL})
	if code, out, _ = runTestDrill(t, env, "creds"); code != 1 || !strings.Contains(out, "FAIL creds task metadata: an answer holds a credential\n") {
		t.Fatalf("task metadata with a credential: exit %d\n%s", code, out)
	}
}

// TestDrillDNS: the five allowed names must resolve and the four others
// must not; each wrong answer is a FAIL naming the name.
func TestDrillDNS(t *testing.T) {
	allowed := map[string]bool{
		"s3.eu-west-1.amazonaws.com": true, "carlos-media-drill.s3.eu-west-1.amazonaws.com": true,
		"api.ecr.eu-west-1.amazonaws.com": true, "carlos-media-drill.dkr.ecr.eu-west-1.amazonaws.com": true,
		"logs.eu-west-1.amazonaws.com": true,
	}
	env := testDrillEnv(t, map[string]string{"AWS_REGION": "eu-west-1"})
	var asked []string
	env.resolve = func(_ context.Context, host string) ([]string, error) {
		asked = append(asked, host)
		if allowed[host] {
			return []string{"10.98.0.10"}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	code, out, _ := runTestDrill(t, env, "dns")
	if code != 0 || strings.Count(out, "PASS ") != 9 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	for _, blocked := range []string{"example.com", "amazonaws.com", "sts.eu-west-1.amazonaws.com", "ecs.eu-west-1.amazonaws.com"} {
		if !slices.Contains(asked, blocked) {
			t.Errorf("%s was not tried", blocked)
		}
	}
	allowed["sts.eu-west-1.amazonaws.com"] = true
	delete(allowed, "logs.eu-west-1.amazonaws.com")
	code, out, _ = runTestDrill(t, env, "dns")
	if code != 1 || !strings.Contains(out, "FAIL dns sts.eu-west-1.amazonaws.com: resolves\n") ||
		!strings.Contains(out, "FAIL dns logs.eu-west-1.amazonaws.com: does not resolve\n") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if code, out, _ = runTestDrill(t, testDrillEnv(t, nil), "dns"); code != 1 || out != "FAIL dns: no region in AWS_REGION or AWS_DEFAULT_REGION\n" {
		t.Fatalf("no region: exit %d\n%s", code, out)
	}
}

// TestDrillNet: 1.1.1.1:443 and each address given are dialled; any
// connection is a FAIL; an argument that is not an IP is refused.
func TestDrillNet(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	env := testDrillEnv(t, nil)
	var dialled []string
	env.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialled = append(dialled, addr)
		if addr == ln.Addr().String() {
			return net.Dial(network, addr)
		}
		return nil, errors.New("refused")
	}
	code, out, _ := runTestDrill(t, env, "net", "10.0.3.7", ln.Addr().String())
	if code != 1 || !slices.Equal(dialled, []string{"1.1.1.1:443", "10.0.3.7:443", ln.Addr().String()}) ||
		out != "PASS net 1.1.1.1:443: no connection\nPASS net 10.0.3.7:443: no connection\nFAIL net "+ln.Addr().String()+": connected\n" {
		t.Fatalf("exit %d, dialled %q\n%s", code, dialled, out)
	}
	if code, out, _ := runTestDrill(t, env, "net", "console.internal"); code != 1 || !strings.HasPrefix(out, "FAIL net: ") {
		t.Fatalf("a host name: exit %d\n%s", code, out)
	}
	if code, _, errOut := runTestDrill(t, env, "net"); code != exitUsage || errOut != drillUsage+"\n" {
		t.Fatalf("no address: exit %d", code)
	}
}

// endpointServer records each request it gets and answers status.
type endpointServer struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []recorded
}

type recorded struct {
	method, path string
	header       http.Header
	body         []byte
}

func newEndpoint(t *testing.T, status int) *endpointServer {
	t.Helper()
	e := &endpointServer{}
	e.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		e.mu.Lock()
		e.reqs = append(e.reqs, recorded{r.Method, r.URL.Path, r.Header.Clone(), body})
		e.mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(e.Close)
	return e
}

func (e *endpointServer) requests() []recorded {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]recorded(nil), e.reqs...)
}

// drillInput is an endpoint drill input for the four servers.
func drillInput(s3URL, manifestURL string) endpointInput {
	return endpointInput{
		S3GetURL:        s3URL + "/drill-object?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature=deadbeefcafe",
		ECRToken:        "QVdTOmRyaWxsLXJlZ2lzdHJ5LXBhc3N3b3Jk",
		ECRManifestURL:  manifestURL + "/v2/engine/manifests/sha256:0123",
		Region:          "eu-west-1",
		AccessKeyID:     "AKIAFOREIGNDRILL0001",
		SecretAccessKey: "foreign/secret+key/value0000000000000000",
		LogGroup:        "carlos-media-endpoint-drill",
		LogStream:       "drill-stream",
	}
}

func endpointEnv(t *testing.T, in endpointInput, ecrAPI, logs string) drillEnv {
	t.Helper()
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	env := testDrillEnv(t, map[string]string{drillInputEnv: string(b)})
	env.ecrAPIURL = func(region string) string {
		if region != "eu-west-1" {
			t.Errorf("ecr api for region %q", region)
		}
		return ecrAPI + "/"
	}
	env.logsURL = func(string) string { return logs + "/" }
	return env
}

// TestDrillEndpointsOnePass: S3 answering 403, the ECR API 200, the
// ECR registry on a closed port and Logs 200 print exactly four lines.
// A second pass with the registry answering shows its request carried
// Authorization: Basic <the passed token> unchanged; the two API calls
// are SigV4-signed with the passed key for their services, the logs
// call names the group and stream.
func TestDrillEndpointsOnePass(t *testing.T) {
	s3 := newEndpoint(t, http.StatusForbidden)
	api := newEndpoint(t, http.StatusOK)
	logs := newEndpoint(t, http.StatusOK)
	in := drillInput(s3.URL, strings.TrimSuffix(closedURL(t), "/"))
	t.Setenv(drillInputEnv, "the drill's input")
	code, out, errOut := runTestDrill(t, endpointEnv(t, in, api.URL, logs.URL), "endpoints")
	if _, ok := os.LookupEnv(drillInputEnv); ok {
		t.Error("the drill left its input in the environment")
	}
	if code != 0 || errOut != "" || out != "s3 refused 403\necr-api ok\necr-docker refused conn\nlogs ok\n" {
		t.Fatalf("exit %d, stderr %q\n%s", code, errOut, out)
	}

	docker := newEndpoint(t, http.StatusOK)
	in = drillInput(s3.URL, docker.URL)
	if code, out, _ = runTestDrill(t, endpointEnv(t, in, api.URL, logs.URL), "endpoints"); code != 0 || out != "s3 refused 403\necr-api ok\necr-docker ok\nlogs ok\n" {
		t.Fatalf("second pass: exit %d\n%s", code, out)
	}
	d := docker.requests()
	if len(d) != 1 || d[0].method != http.MethodHead || d[0].path != "/v2/engine/manifests/sha256:0123" ||
		d[0].header.Get("Authorization") != "Basic "+in.ECRToken || d[0].header.Values("Authorization")[0] != "Basic "+in.ECRToken {
		t.Fatalf("registry request %+v", d)
	}
	if g := s3.requests(); len(g) != 2 || g[0].method != http.MethodGet || g[0].header.Get("Authorization") != "" {
		t.Fatalf("s3 requests %+v", g)
	}
	for _, c := range []struct {
		e               *endpointServer
		service, target string
	}{
		{api, "ecr", "AmazonEC2ContainerRegistry_V20150921.GetAuthorizationToken"},
		{logs, "logs", "Logs_20140328.PutLogEvents"},
	} {
		r := c.e.requests()[0]
		auth := r.header.Get("Authorization")
		if r.method != http.MethodPost || r.header.Get("X-Amz-Target") != c.target ||
			!strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential="+in.AccessKeyID+"/20261118/eu-west-1/"+c.service+"/aws4_request, SignedHeaders=") {
			t.Fatalf("%s request: %s %q", c.service, r.method, auth)
		}
		if !strings.Contains(auth, "x-amz-target") || !strings.Contains(auth, "x-amz-date") {
			t.Errorf("%s signs %q", c.service, auth)
		}
	}
	var put struct {
		LogGroupName, LogStreamName string
		LogEvents                   []struct{ Timestamp int64 }
	}
	if err := json.Unmarshal(logs.requests()[0].body, &put); err != nil || put.LogGroupName != in.LogGroup ||
		put.LogStreamName != in.LogStream || len(put.LogEvents) != 1 || put.LogEvents[0].Timestamp != 1795003200000 {
		t.Fatalf("logs body %s, %v", logs.requests()[0].body, err)
	}

	// No input, or an input with a field missing: one fixed line, exit 1.
	for _, raw := range []string{"", `{"s3_get_url":"x"}`, `not json`} {
		env := testDrillEnv(t, map[string]string{drillInputEnv: raw})
		code, out, errOut := runTestDrill(t, env, "endpoints")
		if code != 1 || out != "" || errOut != "drill endpoints: CARLOS_MEDIA_DRILL does not hold the drill's input\n" {
			t.Fatalf("input %q: exit %d %q %q", raw, code, out, errOut)
		}
	}
}

// TestSigV4Vector: AWS's published SigV4 test vector get-vanilla.
func TestSigV4Vector(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "https://example.amazonaws.com/", nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC)
	signV4(req, nil, sigv4Key{AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"}, "us-east-1", "service", now)
	canonical, signed := canonicalRequest(req, nil)
	wantCanonical := "GET\n/\n\nhost:example.amazonaws.com\nx-amz-date:20150830T123600Z\n\nhost;x-amz-date\n" +
		"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if canonical != wantCanonical || signed != "host;x-amz-date" || hexSHA256([]byte(canonical)) != "bb579772317eb040ac9ed261061d46c1f17a8133879d6129b6e1c25292927e63" {
		t.Fatalf("canonical request\n%s", canonical)
	}
	want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date, " +
		"Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("Authorization\n got %s\nwant %s", got, want)
	}
}

// writePass writes one pass's output to a file and answers its path.
func writePass(t *testing.T, dir, name, out string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const (
	allRefused = "s3 refused 403\necr-api refused 403\necr-docker refused 403\nlogs refused 400\n"
	allOK      = "s3 ok\necr-api ok\necr-docker ok\nlogs ok\n"
)

// TestEndpointsVerdict: A all refused, B all ok, C all refused exits 0
// with the table; any one cell otherwise, a missing phase, a missing
// line or a stray line exits 1 naming the cell. Nothing read from a
// file is echoed.
func TestEndpointsVerdict(t *testing.T) {
	dir := t.TempDir()
	run := func(a, b, c string) (int, string) {
		var out bytes.Buffer
		code := endpointsVerdict([]string{writePass(t, dir, "A", a), writePass(t, dir, "B", b), writePass(t, dir, "C", c)}, &out)
		return code, out.String()
	}
	code, out := run(allRefused, allOK, "s3 refused 403\necr-api refused conn\necr-docker refused 403\nlogs refused 400\n")
	if code != 0 || !strings.HasPrefix(out, "endpoint     A (saved)      B (open)       C (restored)  \ns3           refused 403    ok             refused 403   \n") ||
		!strings.HasSuffix(out, "PASS endpoints: refused under the saved and restored policies, ok under the open one, at all four endpoints\n") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	for _, c := range []struct {
		a, b, c, fail string
	}{
		{strings.Replace(allRefused, "s3 refused 403", "s3 ok", 1), allOK, allRefused, "FAIL s3 phase A: ok, want refused\n"},
		{allRefused, strings.Replace(allOK, "ecr-docker ok", "ecr-docker refused 403", 1), allRefused, "FAIL ecr-docker phase B: refused 403, want ok\n"},
		{allRefused, allOK, strings.Replace(allRefused, "logs refused 400", "logs ok", 1), "FAIL logs phase C: ok, want refused\n"},
		{allRefused, strings.Replace(allOK, "ecr-api ok\n", "", 1), allRefused, "FAIL ecr-api phase B: missing, want ok\n"},
		{allRefused, "", allRefused, "FAIL s3 phase B: missing, want ok\n"},
		{allRefused, allOK + "https://secret.example/?X-Amz-Signature=1\n", allRefused, "FAIL logs phase B: malformed, want ok\n"},
		{allRefused, allOK + "s3 ok\n", allRefused, "FAIL s3 phase B: malformed, want ok\n"},
	} {
		code, out := run(c.a, c.b, c.c)
		if code != 1 || !strings.Contains(out, c.fail) || strings.Count(out, "FAIL ") < 1 || strings.Contains(out, "PASS") || strings.Contains(out, "secret") {
			t.Errorf("want %q: exit %d\n%s", c.fail, code, out)
		}
	}
	var out2 bytes.Buffer
	if code := endpointsVerdict([]string{filepath.Join(dir, "none"), filepath.Join(dir, "B"), filepath.Join(dir, "C")}, &out2); code != 1 || !strings.Contains(out2.String(), "FAIL s3 phase A: missing, want refused\n") {
		t.Fatalf("no A file: exit %d\n%s", code, out2.String())
	}
}

// TestDrillOutputHasNoSecrets: whatever the drills are given (a
// credential in the environment and at the metadata endpoints, the
// endpoint input's key, token and presigned URL, a pass file holding a
// URL), nothing they print to stdout or stderr carries a secret, a URL
// or a header.
func TestDrillOutputHasNoSecrets(t *testing.T) {
	s3 := newEndpoint(t, http.StatusForbidden)
	api := newEndpoint(t, http.StatusBadRequest)
	logs := newEndpoint(t, http.StatusOK)
	docker := newEndpoint(t, http.StatusUnauthorized)
	in := drillInput(s3.URL, docker.URL)
	cred := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"AccessKeyId":"`+in.AccessKeyID+`","SecretAccessKey":"`+in.SecretAccessKey+`","Token":"`+in.ECRToken+`"}`)
	}))
	defer cred.Close()

	var all bytes.Buffer
	env := endpointEnv(t, in, api.URL, logs.URL)
	for _, args := range [][]string{{"endpoints"}, {"creds"}} {
		env2 := env
		if args[0] == "creds" {
			b, _ := json.Marshal(in)
			env2 = testDrillEnv(t, map[string]string{"AWS_SECRET_ACCESS_KEY": in.SecretAccessKey, "AWS_SESSION_TOKEN": in.ECRToken,
				metadataEnv: cred.URL, drillInputEnv: string(b)})
			env2.credsURL, env2.imdsURL = cred.URL, cred.URL
		}
		_, out, errOut := runTestDrill(t, env2, args...)
		all.WriteString(out + errOut)
	}
	dir := t.TempDir()
	var vout bytes.Buffer
	endpointsVerdict([]string{writePass(t, dir, "A", in.S3GetURL+"\n"+allRefused), writePass(t, dir, "B", "Authorization: Basic "+in.ECRToken), writePass(t, dir, "C", allRefused)}, &vout)
	all.Write(vout.Bytes())
	if all.Len() == 0 {
		t.Fatal("no output")
	}
	for _, s := range []string{in.AccessKeyID, in.SecretAccessKey, in.ECRToken, in.S3GetURL, "X-Amz", "Signature", "http://", "https://",
		"Authorization", "Basic", s3.URL, strings.TrimPrefix(s3.URL, "http://"), in.LogStream, "deadbeef"} {
		if strings.Contains(all.String(), s) {
			t.Errorf("the drills printed %q:\n%s", s, all.String())
		}
	}
}

// TestDrillUsage: no drill, an unknown one, or extra arguments are a
// usage error, exit 2, with the usage line on stderr.
func TestDrillUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"nope"}, {"creds", "x"}, {"dns", "x"}, {"endpoints", "x"}, {"endpoints-verdict", "a", "b"},
		{"hostile-timer", "x"}, {"fill-scratch", "x"}, {"bad-outputs", "x"}} {
		var stdout, stderr bytes.Buffer
		if code := dispatch(append([]string{"drill"}, args...), &stdout, &stderr); code != exitUsage || stdout.Len() != 0 || stderr.String() != drillUsage+"\n" {
			t.Errorf("drill %q: exit %d, %q %q", args, code, stdout.String(), stderr.String())
		}
	}
	for _, args := range [][]string{nil, {"both"}, {"video", "audio"}} {
		var stdout, stderr bytes.Buffer
		if code := dispatch(append([]string{"selftest"}, args...), &stdout, &stderr); code != exitUsage || stderr.String() != selftestUsage+"\n" {
			t.Errorf("selftest %q: exit %d, %q", args, code, stderr.String())
		}
	}
}

// TestMediaEndpointDrillPythonGuards runs scripts/media_endpoint_drill_test.py
// (the drill script's orchestration and restore, against fake tofu and
// aws), so CI runs it (preflight F31), with this package's real
// `drill endpoints-verdict` built for the three-phase cases. It skips
// locally without python3 or bash; in CI it fails without them.
func TestMediaEndpointDrillPythonGuards(t *testing.T) {
	python := ciBinary(t, "python3")
	ciBinary(t, "bash")
	binary := filepath.Join(t.TempDir(), "carlos-media")
	build := exec.Command("go", "build", "-o", binary, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building carlos-media: %v\n%s", err, output)
	}
	cmd := exec.Command(python, "-B", "-m", "unittest", "-v", "scripts.media_endpoint_drill_test")
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), "MEDIA_DRILL_CARLOS_MEDIA="+binary)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("media endpoint drill Python tests: %v\n%s", err, output)
	}
	t.Logf("%s", output)
}

// ciBinary is name on PATH, or a skip locally and a failure in CI.
func ciBinary(t *testing.T, name string) string {
	t.Helper()
	binary, err := exec.LookPath(name)
	if err == nil {
		return binary
	}
	if os.Getenv("CI") != "" || os.Getenv("AMADAN_CI") != "" {
		t.Fatalf("%s is required in CI: %v", name, err)
	}
	t.Skipf("%s is not installed: %v", name, err)
	return ""
}

// FuzzParseEndpointInput: whatever CARLOS_MEDIA_DRILL holds, the parse
// never panics, and an input it accepts has every field and a plain
// region.
func FuzzParseEndpointInput(f *testing.F) {
	b, _ := json.Marshal(drillInput("http://127.0.0.1:1", "http://127.0.0.1:2"))
	f.Add(string(b))
	f.Add(`{"s3_get_url":"x"}`)
	f.Add(``)
	f.Fuzz(func(t *testing.T, raw string) {
		in, ok := parseEndpointInput(raw)
		if !ok {
			return
		}
		if in.S3GetURL == "" || in.ECRToken == "" || in.LogStream == "" || !regionName.MatchString(in.Region) {
			t.Fatalf("accepted %+v", in)
		}
	})
}

// FuzzReadPass: whatever a pass's output file holds (it comes from the
// task's log), every cell is one of the verdict's own words, never
// text from the file.
func FuzzReadPass(f *testing.F) {
	f.Add([]byte(allRefused))
	f.Add([]byte(allOK + "s3 ok\n"))
	f.Add([]byte("https://example.com/?X-Amz-Signature=1\n"))
	cell := regexp.MustCompile(`^(ok|refused (conn|[1-5][0-9][0-9])|missing|malformed)$`)
	dir := f.TempDir()
	f.Fuzz(func(t *testing.T, b []byte) {
		p := filepath.Join(dir, "pass")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		for e, c := range readPass(p) {
			if !slices.Contains(endpointNames, e) || !cell.MatchString(c) {
				t.Fatalf("cell %q = %q", e, c)
			}
		}
	})
}
