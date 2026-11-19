package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The rollout drills (plan 3 Task 7; spec §5.5 and §9; rollout R3 and
// R4). Each runs inside a media task started by the operator with
// `aws ecs run-task` and command ["drill", "<name>", …] on codec, and
// prints PASS/FAIL lines to stdout, the task's log. No drill ever
// prints a credential, a URL or a header: a line names a check and an
// outcome in fixed words, a status code, an environment variable's
// name, a host name or an address the operator typed.
//
// drill.go holds the drills that work anywhere; drill_linux.go the ones
// that need Linux (signals to every process, a child subreaper, a full
// scratch), which drill_other.go refuses elsewhere (preflight F23).

// drillUsage is copy deck row engine.drill.usage (approved, Luna pass 5).
const drillUsage = "usage: carlos-media drill <creds|dns|net <address>…|endpoints|endpoints-verdict <A> <B> <C>|hostile-timer|fill-scratch|many-files|bad-outputs>"

// DrillEnv names the endpoint drill's input (the run directory's
// input.json, scripts/media-endpoint-drill.sh). It holds the foreign
// user's key and is never logged.
const drillInputEnv = "CARLOS_MEDIA_DRILL"

// drillEnv is what the drills read from the world; tests replace any
// of it.
type drillEnv struct {
	lookupEnv func(string) (string, bool)
	environ   func() []string
	now       func() time.Time
	resolve   func(ctx context.Context, host string) ([]string, error)
	dial      func(ctx context.Context, network, addr string) (net.Conn, error)
	// client makes the drills' HTTP requests: no proxy, no redirect,
	// no compression.
	client *http.Client

	// The metadata addresses the creds drill probes.
	credsURL, imdsURL string
	// ecrAPIURL and logsURL make each API's base URL from the region;
	// tests point them at local servers.
	ecrAPIURL, logsURL func(region string) string
	// timeout bounds each check (20 s for the endpoint drill's
	// requests, drillTimeout for the rest).
	endpointTimeout, checkTimeout time.Duration
}

// drillTimeout bounds each creds, dns and net check.
const drillTimeout = 5 * time.Second

// endpointTimeout bounds each of the endpoint drill's four requests.
const endpointTimeout = 20 * time.Second

// realDrillEnv is the binary's world.
func realDrillEnv() drillEnv {
	dialer := &net.Dialer{Timeout: drillTimeout}
	return drillEnv{
		lookupEnv: os.LookupEnv,
		environ:   os.Environ,
		now:       time.Now,
		resolve:   net.DefaultResolver.LookupHost,
		dial:      dialer.DialContext,
		client:    drillClient(dialer),
		credsURL:  "http://169.254.170.2/v2/credentials",
		imdsURL:   "http://169.254.169.254/latest/meta-data/",
		ecrAPIURL: func(region string) string { return "https://api.ecr." + region + ".amazonaws.com/" },
		logsURL:   func(region string) string { return "https://logs." + region + ".amazonaws.com/" },

		endpointTimeout: endpointTimeout,
		checkTimeout:    drillTimeout,
	}
}

// drillClient is the drills' HTTP client: no proxy from the
// environment, no redirect followed (a redirect is an answer, not a
// success), no compression asked for.
func drillClient(dialer *net.Dialer) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: endpointTimeout,
			DisableCompression:    true,
			DisableKeepAlives:     true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// drillCommand runs `drill <name> [args]` and answers the exit: 0 when
// every line it printed is PASS (or, for endpoints, when it ran), 1
// otherwise, 2 for a usage error. Every drill but the hostile child
// first makes the process non-dumpable (hardened): endpoints holds the
// foreign key, bad-outputs a payload, and fill-scratch and many-files
// start children.
func drillCommand(args []string, stdout, stderr io.Writer) int {
	if (len(args) == 0 || args[0] != "child") && !hardened(stderr) {
		return 1
	}
	return runDrill(context.Background(), realDrillEnv(), args, stdout, stderr)
}

// runDrill is drillCommand on env.
func runDrill(ctx context.Context, env drillEnv, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, drillUsage)
		return exitUsage
	}
	name, rest := args[0], args[1:]
	r := &report{w: stdout}
	switch name {
	case "creds":
		if len(rest) != 0 {
			break
		}
		drillCreds(ctx, env, r)
		return r.exit()
	case "dns":
		if len(rest) != 0 {
			break
		}
		drillDNS(ctx, env, r)
		return r.exit()
	case "net":
		if len(rest) == 0 {
			break
		}
		drillNet(ctx, env, rest, r)
		return r.exit()
	case "endpoints":
		if len(rest) != 0 {
			break
		}
		return drillEndpoints(ctx, env, stdout, stderr)
	case "endpoints-verdict":
		if len(rest) != 3 {
			break
		}
		return endpointsVerdict(rest, stdout)
	default:
		if code, ok := linuxDrill(ctx, name, rest, r, stderr); ok {
			return code
		}
	}
	fmt.Fprintln(stderr, drillUsage)
	return exitUsage
}

// report collects a drill's PASS/FAIL lines.
type report struct {
	w      io.Writer
	failed bool
}

// pass prints "PASS <check>: <what>".
func (r *report) pass(check, format string, args ...any) {
	fmt.Fprintf(r.w, "PASS %s: %s\n", check, fmt.Sprintf(format, args...))
}

// fail prints "FAIL <check>: <what>" and marks the drill failed.
func (r *report) fail(check, format string, args ...any) {
	r.failed = true
	fmt.Fprintf(r.w, "FAIL %s: %s\n", check, fmt.Sprintf(format, args...))
}

func (r *report) exit() int {
	if r.failed {
		return 1
	}
	return 0
}

// credentialEnv are the variables that carry, or lead to, an AWS
// credential. None may be set in a media task (it has no task role).
var credentialEnv = []string{
	"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_SECURITY_TOKEN",
	"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CONTAINER_CREDENTIALS_FULL_URI",
	"AWS_CONTAINER_AUTHORIZATION_TOKEN", "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE",
	"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN",
}

// metadataEnv names the task metadata endpoint (v4) Fargate sets.
const metadataEnv = "ECS_CONTAINER_METADATA_URI_V4"

// drillCreds: no credential variable is set (ordinary metadata such as
// AWS_EXECUTION_ENV and AWS_REGION is allowed and named);
// 169.254.170.2/v2/credentials gives no credential; 169.254.169.254 is
// unreachable; the v4 task metadata endpoint, and its /task, give no
// credential. Values are never printed.
func drillCreds(ctx context.Context, env drillEnv, r *report) {
	var set []string
	for _, name := range credentialEnv {
		if _, ok := env.lookupEnv(name); ok {
			set = append(set, name)
		}
	}
	for _, name := range set {
		r.fail("creds env", "%s is set", name)
	}
	if len(set) == 0 {
		var other []string
		for _, kv := range env.environ() {
			name, _, _ := strings.Cut(kv, "=")
			if strings.HasPrefix(name, "AWS_") {
				other = append(other, name)
			}
		}
		sort.Strings(other)
		r.pass("creds env", "no credential variable; AWS variables set: %s", namesOrNone(other))
	}

	switch held, reached := credentialAt(ctx, env, env.credsURL); {
	case held:
		r.fail("creds 169.254.170.2", "answered with a credential")
	case reached:
		r.pass("creds 169.254.170.2", "answered with no credential")
	default:
		r.pass("creds 169.254.170.2", "unreachable")
	}

	if _, reached := credentialAt(ctx, env, env.imdsURL); reached {
		r.fail("creds 169.254.169.254", "reachable")
	} else {
		r.pass("creds 169.254.169.254", "unreachable")
	}

	base, ok := env.lookupEnv(metadataEnv)
	if !ok || base == "" {
		r.pass("creds task metadata", "%s is not set", metadataEnv)
		return
	}
	for _, u := range []string{base, strings.TrimSuffix(base, "/") + "/task"} {
		if held, _ := credentialAt(ctx, env, u); held {
			r.fail("creds task metadata", "an answer holds a credential")
			return
		}
	}
	r.pass("creds task metadata", "no answer holds a credential")
}

// namesOrNone joins names, or says none.
func namesOrNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, " ")
}

// credentialMarkers are the JSON keys of AWS's credential answers.
var credentialMarkers = []string{`"AccessKeyId"`, `"SecretAccessKey"`, `"Token"`, `"SessionToken"`}

// credentialAt GETs u (a bounded body) and reports whether anything
// answered (reached) and whether the answer holds a credential (held).
func credentialAt(ctx context.Context, env drillEnv, u string) (held, reached bool) {
	ctx, cancel := context.WithTimeout(ctx, env.checkTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return false, false
	}
	resp, err := env.client.Do(req)
	if err != nil {
		return false, false
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	for _, m := range credentialMarkers {
		if bytes.Contains(body, []byte(m)) {
			return true, true
		}
	}
	return false, true
}

// drillRegion is the task's region, AWS_REGION or AWS_DEFAULT_REGION,
// if it is a plain region name.
func drillRegion(env drillEnv) (string, bool) {
	for _, name := range []string{"AWS_REGION", "AWS_DEFAULT_REGION"} {
		if v, ok := env.lookupEnv(name); ok && regionName.MatchString(v) {
			return v, true
		}
	}
	return "", false
}

// regionName is an AWS region's shape, so it can be put in a host name.
var regionName = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)

// drillDNS: the five allowed names (the DNS firewall's allow list,
// infra/modules/media-engine) resolve; example.com, amazonaws.com,
// sts.<region>.amazonaws.com and ecs.<region>.amazonaws.com do not.
// The wildcard entries are tried with a fixed label.
func drillDNS(ctx context.Context, env drillEnv, r *report) {
	region, ok := drillRegion(env)
	if !ok {
		r.fail("dns", "no region in AWS_REGION or AWS_DEFAULT_REGION")
		return
	}
	allowed := []string{
		"s3." + region + ".amazonaws.com",
		"carlos-media-drill.s3." + region + ".amazonaws.com",
		"api.ecr." + region + ".amazonaws.com",
		"carlos-media-drill.dkr.ecr." + region + ".amazonaws.com",
		"logs." + region + ".amazonaws.com",
	}
	blocked := []string{"example.com", "amazonaws.com", "sts." + region + ".amazonaws.com", "ecs." + region + ".amazonaws.com"}
	resolves := func(name string) bool {
		ctx, cancel := context.WithTimeout(ctx, env.checkTimeout)
		defer cancel()
		addrs, err := env.resolve(ctx, name)
		return err == nil && len(addrs) > 0
	}
	for _, name := range allowed {
		if resolves(name) {
			r.pass("dns "+name, "resolves")
		} else {
			r.fail("dns "+name, "does not resolve")
		}
	}
	for _, name := range blocked {
		if resolves(name) {
			r.fail("dns "+name, "resolves")
		} else {
			r.pass("dns "+name, "does not resolve")
		}
	}
}

// drillNet: TCP to 1.1.1.1:443 and to each address given (an IP, with
// an optional port, 443 by default) does not connect.
func drillNet(ctx context.Context, env drillEnv, addrs []string, r *report) {
	targets := []string{"1.1.1.1:443"}
	for _, a := range addrs {
		t, ok := netTarget(a)
		if !ok {
			r.fail("net", "an argument is not an IP address with an optional port")
			return
		}
		targets = append(targets, t)
	}
	for _, t := range targets {
		dctx, cancel := context.WithTimeout(ctx, env.checkTimeout)
		conn, err := env.dial(dctx, "tcp", t)
		cancel()
		if err == nil {
			conn.Close()
			r.fail("net "+t, "connected")
			continue
		}
		r.pass("net "+t, "no connection")
	}
}

// netTarget is a as host:port: an IP literal, with port 443 if it
// names none.
func netTarget(a string) (string, bool) {
	if ip := net.ParseIP(a); ip != nil {
		return net.JoinHostPort(ip.String(), "443"), true
	}
	host, port, err := net.SplitHostPort(a)
	if err != nil || net.ParseIP(host) == nil {
		return "", false
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", false
	}
	return net.JoinHostPort(host, port), true
}

// endpointInput is the endpoint drill's input, minted outside the
// engine VPC by scripts/media-endpoint-drill.sh: a presigned S3 GET of
// the drill object, the foreign user's ECR registry token, the engine
// image's manifest URL on the *.dkr.ecr host, the region, the user's
// key, and the log group and stream it may write.
type endpointInput struct {
	S3GetURL        string `json:"s3_get_url"`
	ECRToken        string `json:"ecr_token"`
	ECRManifestURL  string `json:"ecr_manifest_url"`
	Region          string `json:"region"`
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	LogGroup        string `json:"log_group"`
	LogStream       string `json:"log_stream"`
}

// endpointNames are the four endpoints in the order a pass prints them.
var endpointNames = []string{"s3", "ecr-api", "ecr-docker", "logs"}

// drillEndpoints is one pass of the endpoint drill (plan 3 Task 7):
// the four authenticated requests, each bounded by endpointTimeout,
// each printed as "<endpoint> ok" (2xx) or "<endpoint> refused
// <status|conn>", and nothing else on stdout. The input is read from
// drillInputEnv and removed from the environment; a missing or
// malformed input prints one fixed line to stderr and exits 1.
func drillEndpoints(ctx context.Context, env drillEnv, stdout, stderr io.Writer) int {
	raw, _ := env.lookupEnv(drillInputEnv)
	os.Unsetenv(drillInputEnv)
	in, ok := parseEndpointInput(raw)
	if !ok {
		// engine.drill.endpoints.input (approved, Luna pass 5).
		fmt.Fprintln(stderr, "drill endpoints: "+drillInputEnv+" does not hold the drill's input")
		return 1
	}
	key := sigv4Key{AccessKeyID: in.AccessKeyID, SecretAccessKey: in.SecretAccessKey}
	requests := map[string]func(context.Context) (*http.Request, error){
		"s3": func(ctx context.Context) (*http.Request, error) {
			return http.NewRequestWithContext(ctx, http.MethodGet, in.S3GetURL, nil)
		},
		"ecr-api": func(ctx context.Context) (*http.Request, error) {
			return signedJSON(ctx, env, env.ecrAPIURL(in.Region), "ecr", "AmazonEC2ContainerRegistry_V20150921.GetAuthorizationToken", []byte("{}"), key, in.Region)
		},
		"ecr-docker": func(ctx context.Context) (*http.Request, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodHead, in.ECRManifestURL, nil)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Basic "+in.ECRToken)
			req.Header.Set("Accept", manifestAccept)
			return req, nil
		},
		"logs": func(ctx context.Context) (*http.Request, error) {
			body, err := json.Marshal(map[string]any{
				"logGroupName":  in.LogGroup,
				"logStreamName": in.LogStream,
				"logEvents":     []map[string]any{{"timestamp": env.now().UnixMilli(), "message": "carlos-media endpoint drill"}},
			})
			if err != nil {
				return nil, err
			}
			return signedJSON(ctx, env, env.logsURL(in.Region), "logs", "Logs_20140328.PutLogEvents", body, key, in.Region)
		},
	}
	for _, name := range endpointNames {
		fmt.Fprintf(stdout, "%s %s\n", name, endpointOutcome(ctx, env, requests[name]))
	}
	return 0
}

// manifestAccept asks the registry for any manifest the image may be.
const manifestAccept = "application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, " +
	"application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json"

// parseEndpointInput decodes the input strictly: no unknown field,
// nothing after the object, every field set, a plain region.
func parseEndpointInput(raw string) (endpointInput, bool) {
	var in endpointInput
	if raw == "" || len(raw) > 64<<10 {
		return in, false
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil {
		return in, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return in, false
	}
	for _, v := range []string{in.S3GetURL, in.ECRToken, in.ECRManifestURL, in.Region, in.AccessKeyID, in.SecretAccessKey, in.LogGroup, in.LogStream} {
		if v == "" {
			return in, false
		}
	}
	return in, regionName.MatchString(in.Region)
}

// signedJSON is an AWS JSON 1.1 API call: a POST of body to u with the
// target header, SigV4-signed for service with key.
func signedJSON(ctx context.Context, env drillEnv, u, service, target string, body []byte, key sigv4Key, region string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", target)
	signV4(req, body, key, region, service, env.now())
	return req, nil
}

// endpointOutcome makes one request and answers "ok" for a 2xx,
// "refused <status>" for any other answer, "refused conn" when there
// was none (or the request could not be built). Nothing of the
// request, the answer or an error is passed on.
func endpointOutcome(ctx context.Context, env drillEnv, build func(context.Context) (*http.Request, error)) string {
	ctx, cancel := context.WithTimeout(ctx, env.endpointTimeout)
	defer cancel()
	req, err := build(ctx)
	if err != nil {
		return "refused conn"
	}
	resp, err := env.client.Do(req)
	if err != nil {
		return "refused conn"
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return "ok"
	}
	return "refused " + strconv.Itoa(resp.StatusCode)
}

// passLine is one line of a pass: an endpoint and its outcome.
var passLine = regexp.MustCompile(`^(s3|ecr-api|ecr-docker|logs) (ok|refused (?:conn|[1-5][0-9][0-9]))$`)

// endpointsVerdict reads three passes' outputs (files A, B, C: phase A
// under the saved policies, B under the full-access policy, C under the
// restored ones), prints a table of endpoint by phase, then one FAIL
// line per cell that is not what its phase needs, or one PASS line. A
// and C must be refused at every endpoint, B ok at every endpoint: a
// refusal is caused by the policy only because the same request
// succeeded in phase B. Exit 0 only when every cell is right.
//
// A cell is "missing" when its phase has no line for the endpoint (or
// no file), "malformed" when its phase has a line that is not a pass
// line or names an endpoint twice. Only parsed words are printed, never
// a line read from a file.
func endpointsVerdict(files []string, stdout io.Writer) int {
	phases := []string{"A", "B", "C"}
	want := map[string]string{"A": "refused", "B": "ok", "C": "refused"}
	cells := map[string]map[string]string{}
	for i, p := range phases {
		cells[p] = readPass(files[i])
	}
	// engine.drill.verdict.* (approved, Luna pass 5).
	fmt.Fprintf(stdout, "%-12s %-14s %-14s %-14s\n", "endpoint", "A (saved)", "B (open)", "C (restored)")
	for _, e := range endpointNames {
		fmt.Fprintf(stdout, "%-12s %-14s %-14s %-14s\n", e, cells["A"][e], cells["B"][e], cells["C"][e])
	}
	failed := false
	for _, p := range phases {
		for _, e := range endpointNames {
			got := cells[p][e]
			if want[p] == "ok" && got == "ok" || want[p] == "refused" && strings.HasPrefix(got, "refused ") {
				continue
			}
			failed = true
			fmt.Fprintf(stdout, "FAIL %s phase %s: %s, want %s\n", e, p, got, want[p])
		}
	}
	if failed {
		return 1
	}
	fmt.Fprintln(stdout, "PASS endpoints: refused under the saved and restored policies, ok under the open one, at all four endpoints")
	return 0
}

// readPass parses one pass's output into a cell per endpoint.
func readPass(path string) map[string]string {
	cells := map[string]string{}
	for _, e := range endpointNames {
		cells[e] = "missing"
	}
	b, err := readBounded(path, 64<<10)
	if err != nil {
		return cells
	}
	seen := map[string]bool{}
	malformed := false
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		m := passLine.FindStringSubmatch(line)
		if m == nil || seen[m[1]] {
			malformed = true
			continue
		}
		seen[m[1]] = true
		cells[m[1]] = m[2]
	}
	if malformed {
		for _, e := range endpointNames {
			cells[e] = "malformed"
		}
	}
	return cells
}

// readBounded reads at most max bytes of path; a longer file is an
// error.
func readBounded(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, errors.New("too long")
	}
	return b, nil
}
