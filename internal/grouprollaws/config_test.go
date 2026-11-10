package grouprollaws

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/carlosframework/platform/internal/grouproll"
)

// The helper subprocess: IsolateEnvironment clears the process environment,
// so the tests that call it run in a re-executed copy of the test binary.
const helperEnv = "GROUPROLLAWS_HELPER"

func TestMain(m *testing.M) {
	if name := os.Getenv(helperEnv); name != "" {
		runHelper(name)
		os.Exit(0)
	}
	cleanup := func() {}
	if buildFakePlugin != nil {
		cleanup = buildFakePlugin()
	}
	code := m.Run()
	cleanup()
	os.Exit(code)
}

// buildFakePlugin builds the fake session-manager-plugin where the session
// tests run (session_test.go); it returns the cleanup.
var buildFakePlugin func() (cleanup func())

type helperOutput struct {
	NewError  string            `json:"new_error,omitempty"`
	AccessKey string            `json:"access_key,omitempty"`
	Hosts     map[string]string `json:"hosts,omitempty"`
	Auth      []string          `json:"auth,omitempty"`
	Actions   []string          `json:"actions"`
	Errors    map[string]string `json:"errors,omitempty"`
	Env       []string          `json:"env"`
	Timeouts  map[string]string `json:"timeouts,omitempty"`
	// DescribeMillis is how long the first Describe took.
	DescribeMillis int64 `json:"describe_ms"`
}

func describeError(err error) string {
	switch e := err.(type) {
	case nil:
		return ""
	case grouproll.Refusal:
		return "refusal:" + e.Key
	case grouproll.Uncertain:
		if e.OutputTooLarge {
			return "uncertain-too-large:" + e.Key
		}
		if e.Timeout {
			return "uncertain-timeout:" + e.Key
		}
		return "uncertain:" + e.Key
	default:
		return "other:" + err.Error()
	}
}

func runHelper(name string) {
	profile := os.Getenv("GROUPROLLAWS_PROFILE")
	files := ResolveSharedFiles()
	if v := os.Getenv("GROUPROLLAWS_FILES_CONFIG"); v != "" {
		files.Config = []string{v}
	}
	if err := IsolateEnvironment(profile); err != nil {
		panic(err)
	}
	out := helperOutput{Hosts: map[string]string{}, Errors: map[string]string{}}
	rec := newRecorder().
		on("DescribeAutoScalingGroups", groupXML(2, 2, 2, [][2]string{{testIID, "InService"}, {otherIID, "InService"}})).
		on("DescribeTargetHealth", targetsXML([3]string{testIID, "80", "healthy"})).
		on("DescribeInstances", instancesXML("")).
		on("DescribeInstanceInformation", `{"InstanceInformationList":[]}`).
		on("DescribeLaunchTemplateVersions", templateXML("7", "")).
		on("GetCallerIdentity", `<GetCallerIdentityResponse><GetCallerIdentityResult><Arn>a</Arn><UserId>u</UserId><Account>123456789012</Account></GetCallerIdentityResult></GetCallerIdentityResponse>`)
	switch name {
	case "assume-stall":
		rec.onStall("AssumeRole")
	case "assume-big":
		rec.onStatus("AssumeRole", 403, `<ErrorResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>`+
			strings.Repeat("x", outputCap)+`</Message></Error><RequestId>r</RequestId></ErrorResponse>`)
	}
	c := testConfig()
	c.Profile = profile
	opts := []Option{WithSharedFiles(files), withHTTPClient(rec)}
	if name == "transport" {
		opts = opts[:1] // the production client; no call is made
	}
	a, err := New(ctx, c, opts...)
	if err == nil && name == "transport" {
		out.Timeouts = map[string]string{}
		for client, h := range map[string]aws.HTTPClient{
			"autoscaling": a.autoscaling.Options().HTTPClient, "elb": a.elb.Options().HTTPClient,
			"ec2": a.ec2.Options().HTTPClient, "ssm": a.ssm.Options().HTTPClient, "sts": a.sts.Options().HTTPClient,
		} {
			dial, tls, header, frozen := effectiveTimeouts(h)
			out.Timeouts[client] = fmt.Sprintf("dial=%v tls=%v header=%v frozen=%v", dial, tls, header, frozen)
		}
	} else if err != nil {
		out.NewError = describeError(err)
	} else {
		if strings.HasPrefix(name, "assume-") {
			// Leave the credential fetch to the first call.
		} else if creds, err := a.cfg.Credentials.Retrieve(ctx); err == nil {
			out.AccessKey = creds.AccessKeyID
		} else {
			out.Errors["retrieve"] = "other"
		}
		start := time.Now()
		_, err := a.Describe(ctx)
		out.Errors["describe"] = describeError(err)
		out.DescribeMillis = time.Since(start).Milliseconds()
		if name == "isolate" {
			_, err = a.Targets(ctx, testTG)
			out.Errors["targets"] = describeError(err)
			_, err = a.Instance(ctx, testIID)
			out.Errors["instance"] = describeError(err)
			_, err = a.Online(ctx, testIID)
			out.Errors["online"] = describeError(err)
			_, err = a.TemplateRelease(ctx, map[string]any{"LaunchTemplateId": "lt-0abc", "Version": "7"})
			out.Errors["template"] = describeError(err)
			_, _, err = a.CallerIdentity(ctx)
			out.Errors["caller"] = describeError(err)
		}
		if name == "sso" {
			_, err = a.Park(ctx, testIID)
			out.Errors["park"] = describeError(err)
			_, err = a.SetMinimum(ctx, 1)
			out.Errors["minimum"] = describeError(err)
		}
	}
	for _, q := range rec.requests() {
		out.Hosts[q.Action] = q.Host
		out.Auth = append(out.Auth, q.Auth)
		out.Actions = append(out.Actions, q.Action)
	}
	out.Env = os.Environ()
	sort.Strings(out.Env)
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		panic(err)
	}
}

func runHelperProcess(t *testing.T, name, profile string, env ...string) helperOutput {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append([]string{helperEnv + "=" + name, "GROUPROLLAWS_PROFILE=" + profile}, env...)
	stdout, err := cmd.Output()
	if err != nil {
		var stderr string
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = string(ee.Stderr)
		}
		t.Fatalf("helper %s: %v\n%s\n%s", name, err, stdout, stderr)
	}
	var out helperOutput
	if err := json.Unmarshal(stdout, &out); err != nil {
		t.Fatalf("helper %s output %q: %v", name, stdout, err)
	}
	return out
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestIsolatedEnvironment(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	cfgFile := filepath.Join(dir, "config")
	credFile := filepath.Join(dir, "credentials")
	writeFile(t, cfgFile, `[profile op]
region = us-east-1
endpoint_url = http://127.0.0.1:1
services = local

[services local]
ec2 =
  endpoint_url = http://127.0.0.1:1
sts =
  endpoint_url = http://127.0.0.1:1

[profile other]
aws_access_key_id = AKIAOTHER
aws_secret_access_key = other
`)
	writeFile(t, credFile, "[op]\naws_access_key_id = AKIAPROFILE\naws_secret_access_key = profile\n")
	out := runHelperProcess(t, "isolate", "op",
		"HOME="+home, "PATH=/usr/bin:/bin", "TMPDIR="+dir, "TERM=xterm", "LANG=C.UTF-8", "LC_ALL=C", "USER=op",
		"AWS_CONFIG_FILE="+cfgFile, "AWS_SHARED_CREDENTIALS_FILE="+credFile,
		"AWS_ACCESS_KEY_ID=AKIAAMBIENT", "AWS_SECRET_ACCESS_KEY=ambient", "AWS_SESSION_TOKEN=ambient",
		"AWS_PROFILE=other", "AWS_DEFAULT_PROFILE=other",
		"AWS_ENDPOINT_URL=http://127.0.0.1:1", "AWS_ENDPOINT_URL_AUTO_SCALING=http://127.0.0.1:1",
		"AWS_ENDPOINT_URL_SSM=http://127.0.0.1:1", "AWS_ENDPOINT_URL_STS=http://127.0.0.1:1",
		"AWS_ENDPOINT_URL_ELASTIC_LOAD_BALANCING_V2=http://127.0.0.1:1", "AWS_ENDPOINT_URL_EC2=http://127.0.0.1:1",
		"AWS_CONTAINER_CREDENTIALS_FULL_URI=http://127.0.0.1:1/creds", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI=/creds",
		"AWS_WEB_IDENTITY_TOKEN_FILE="+filepath.Join(dir, "token"), "AWS_ROLE_ARN=arn:aws:iam::123456789012:role/x",
		"AWS_REGION=us-west-2", "AWS_DEFAULT_REGION=us-west-2", "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS=false",
		"AWS_EC2_METADATA_DISABLED=false", "SSH_AUTH_SOCK=/x", "FOO=bar")
	if out.NewError != "" {
		t.Fatalf("New: %s", out.NewError)
	}
	if out.AccessKey != "AKIAPROFILE" {
		t.Fatalf("credentials %q, want the profile's static keys", out.AccessKey)
	}
	for _, auth := range out.Auth {
		if !strings.Contains(auth, "Credential=AKIAPROFILE/") {
			t.Fatalf("request signed with %q", auth)
		}
	}
	wantHosts := map[string]string{
		"DescribeAutoScalingGroups":      "autoscaling.eu-west-1.amazonaws.com",
		"DescribeTargetHealth":           "elasticloadbalancing.eu-west-1.amazonaws.com",
		"DescribeInstances":              "ec2.eu-west-1.amazonaws.com",
		"DescribeLaunchTemplateVersions": "ec2.eu-west-1.amazonaws.com",
		"DescribeInstanceInformation":    "ssm.eu-west-1.amazonaws.com",
		"GetCallerIdentity":              "sts.eu-west-1.amazonaws.com",
	}
	if !reflect.DeepEqual(out.Hosts, wantHosts) {
		t.Fatalf("hosts %v\nwant %v (errors %v)", out.Hosts, wantHosts, out.Errors)
	}
	wantEnv := []string{
		"AWS_CONFIG_FILE=" + cfgFile, "AWS_EC2_METADATA_DISABLED=true", "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS=true",
		"AWS_PROFILE=op", "AWS_SHARED_CREDENTIALS_FILE=" + credFile, "HOME=" + home, "LANG=C.UTF-8", "LC_ALL=C",
		"PATH=/usr/bin:/bin", "TERM=xterm", "TMPDIR=" + dir, "USER=op",
	}
	if !reflect.DeepEqual(out.Env, wantEnv) {
		t.Fatalf("environment after isolation\n%v\nwant\n%v", out.Env, wantEnv)
	}
}

func TestAllowedEnvironment(t *testing.T) {
	got := allowedEnvironment([]string{
		"HOME=/h", "PATH=/p", "TMPDIR=/t", "TERM=x", "LANG=C", "LC_ALL=C", "LC_CTYPE=C", "USER=u",
		"AWS_CONFIG_FILE=/c", "AWS_SHARED_CREDENTIALS_FILE=/s", "AWS_CA_BUNDLE=/ca",
		"LC=x", "LCX=y", "AWS_PROFILE=x", "AWS_ACCESS_KEY_ID=x", "HOMEX=y", "=C:=C:\\", "noequals",
		"AWS_CA_BUNDLE_X=1", "USERNAME=u",
	})
	want := []string{"HOME=/h", "PATH=/p", "TMPDIR=/t", "TERM=x", "LANG=C", "LC_ALL=C", "LC_CTYPE=C", "USER=u",
		"AWS_CONFIG_FILE=/c", "AWS_SHARED_CREDENTIALS_FILE=/s", "AWS_CA_BUNDLE=/ca"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("allowedEnvironment = %v\nwant %v", got, want)
	}
}

// TestProfileFromAllowedFile: validation and loading read the same explicit
// files, so a profile only in AWS_CONFIG_FILE's file validates and loads,
// and one only in the default file (not named) is refused, not half-loaded.
func TestProfileFromAllowedFile(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	cfgFile := filepath.Join(dir, "elsewhere", "config")
	writeFile(t, cfgFile, "[profile op]\naws_access_key_id = AKIAELSEWHERE\naws_secret_access_key = s\n")
	writeFile(t, filepath.Join(home, ".aws", "config"), "[profile homeonly]\naws_access_key_id = AKIAHOME\naws_secret_access_key = s\n")
	env := []string{"HOME=" + home, "AWS_CONFIG_FILE=" + cfgFile, "AWS_SHARED_CREDENTIALS_FILE=" + filepath.Join(dir, "none")}
	out := runHelperProcess(t, "load", "op", env...)
	if out.NewError != "" || out.AccessKey != "AKIAELSEWHERE" || out.Errors["describe"] != "" {
		t.Fatalf("profile in AWS_CONFIG_FILE: %+v", out)
	}
	out = runHelperProcess(t, "load", "homeonly", env...)
	if out.NewError != "refusal:profile_identity" || len(out.Actions) != 0 {
		t.Fatalf("profile only in the default file: %+v", out)
	}
	// The loader reads the list it was given, not what the environment names
	// after isolation: both the rule and the SDK see the passed file.
	passed := filepath.Join(dir, "passed")
	writeFile(t, passed, "[profile op]\naws_access_key_id = AKIAPASSED\naws_secret_access_key = s\n")
	out = runHelperProcess(t, "load", "op", append(env, "GROUPROLLAWS_FILES_CONFIG="+passed)...)
	if out.NewError != "" || out.AccessKey != "AKIAPASSED" {
		t.Fatalf("passed file: %+v", out)
	}
	// Without AWS_CONFIG_FILE the default file under HOME is the one read.
	out = runHelperProcess(t, "load", "homeonly", "HOME="+home)
	if out.NewError != "" || out.AccessKey != "AKIAHOME" {
		t.Fatalf("default file: %+v", out)
	}
}

const ssoConfig = `[profile sso]
sso_session = corp
sso_account_id = 123456789012
sso_role_name = Operator
region = eu-west-1

[sso-session corp]
sso_region = eu-west-1
sso_start_url = https://example.awsapps.com/start
sso_registration_scopes = sso:account:access
`

// TestExpiredSSOIsAPIRefusal is Review Focus 4: an SSO profile whose cached
// token has expired fails the first describe as api, and nothing reaches
// the group.
func TestExpiredSSOIsAPIRefusal(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	cfgFile := filepath.Join(dir, "config")
	writeFile(t, cfgFile, ssoConfig)
	sum := sha1.Sum([]byte("corp"))
	writeFile(t, filepath.Join(home, ".aws", "sso", "cache", hex.EncodeToString(sum[:])+".json"),
		`{"accessToken":"expired","expiresAt":"2020-01-01T00:00:00Z","region":"eu-west-1","startUrl":"https://example.awsapps.com/start"}`)
	out := runHelperProcess(t, "sso", "sso", "HOME="+home, "AWS_CONFIG_FILE="+cfgFile,
		"AWS_SHARED_CREDENTIALS_FILE="+filepath.Join(dir, "none"))
	if out.NewError != "" {
		t.Fatalf("New: %s", out.NewError)
	}
	for _, call := range []string{"describe", "park", "minimum"} {
		if out.Errors[call] != "uncertain:api" {
			t.Fatalf("%s: %q, want uncertain:api (%+v)", call, out.Errors[call], out)
		}
	}
	// The expired token stops credential retrieval before any request:
	// nothing reaches the SSO portal or the group.
	if len(out.Actions) != 0 {
		t.Fatalf("requests sent with an expired SSO token: %q", out.Actions)
	}
}

func TestProfileIdentityRule(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "config")
	credFile := filepath.Join(dir, "credentials")
	writeFile(t, cfgFile, ssoConfig+`
[profile static]
aws_access_key_id = AKIASTATIC
aws_secret_access_key = s

[profile legacy-sso]
sso_start_url = https://example.awsapps.com/start
sso_region = eu-west-1
sso_account_id = 123456789012
sso_role_name = Operator

[profile role]
role_arn = arn:aws:iam::123456789012:role/op
role_session_name = roll
source_profile = static

[profile role-over-credfile]
role_arn = arn:aws:iam::123456789012:role/op
role_session_name = roll
source_profile = credfile

[profile chain]
role_arn = arn:aws:iam::123456789012:role/second
role_session_name = roll-2
source_profile = role

[profile role-over-sso]
role_arn = arn:aws:iam::123456789012:role/op
role_session_name = roll
source_profile = sso

[profile role-no-name]
role_arn = arn:aws:iam::123456789012:role/op
source_profile = static

[profile chain-inner-no-name]
role_arn = arn:aws:iam::123456789012:role/second
role_session_name = roll-2
source_profile = role-no-name

[profile chain-outer-no-name]
role_arn = arn:aws:iam::123456789012:role/second
source_profile = role

[profile source-env]
role_arn = arn:aws:iam::123456789012:role/op
role_session_name = roll
credential_source = Environment

[profile source-imds]
role_arn = arn:aws:iam::123456789012:role/op
role_session_name = roll
credential_source = Ec2InstanceMetadata

[profile process]
credential_process = /bin/echo {}

[profile static-and-process]
aws_access_key_id = AKIASTATIC
aws_secret_access_key = s
credential_process = /bin/echo {}

[profile role-over-process]
role_arn = arn:aws:iam::123456789012:role/op
role_session_name = roll
source_profile = process

[profile chain-over-source-env]
role_arn = arn:aws:iam::123456789012:role/second
role_session_name = roll-2
source_profile = source-env

[profile web]
role_arn = arn:aws:iam::123456789012:role/op
role_session_name = roll
web_identity_token_file = /tmp/token

[profile nothing]
region = eu-west-1

[profile login]
login_session = arn:aws:iam::123456789012:user/op
`)
	writeFile(t, credFile, "[credfile]\naws_access_key_id = AKIACRED\naws_secret_access_key = s\n")
	files := SharedFiles{Config: []string{cfgFile}, Credentials: []string{credFile}}

	for _, p := range []string{"static", "credfile", "sso", "legacy-sso", "role", "role-over-credfile", "chain", "role-over-sso"} {
		if err := checkProfileIdentity(ctx, p, files); err != nil {
			t.Errorf("%s refused: %v", p, err)
		}
	}
	refused := map[string]string{
		"role-no-name":          "role_session_name",
		"chain-inner-no-name":   "role_session_name",
		"chain-outer-no-name":   "role_session_name",
		"source-env":            "credential_source",
		"source-imds":           "credential_source",
		"chain-over-source-env": "credential_source",
		"process":               "credential_process",
		"static-and-process":    "credential_process",
		"role-over-process":     "credential_process",
		"web":                   "web_identity_token_file",
		"nothing":               "no static keys",
		"login":                 "no static keys",
		"missing":               "not found",
	}
	for p, why := range refused {
		err := checkProfileIdentity(ctx, p, files)
		r, ok := err.(grouproll.Refusal)
		if !ok || r.Key != "profile_identity" || r.Args["profile"] != p || !strings.Contains(r.Args["why"], why) {
			t.Errorf("%s: %#v, want profile_identity naming %q", p, err, why)
			continue
		}
		// The rendered text is the approved string.
		if !strings.HasPrefix(r.Error(), "Profile "+p+" does not provide one caller identity") {
			t.Errorf("%s: text %q", p, r.Error())
		}
		// New refuses before any call.
		rec := newRecorder()
		c := testConfig()
		c.Profile = p
		if _, err := New(ctx, c, WithSharedFiles(files), withHTTPClient(rec)); refusalKey(t, err) != "profile_identity" || len(rec.requests()) != 0 {
			t.Errorf("%s: New = %v, requests %v", p, err, rec.actions())
		}
	}
	// An unreadable config file refuses too.
	if err := checkProfileIdentity(ctx, "static", SharedFiles{Config: []string{filepath.Join(dir, "missing")}, Credentials: []string{credFile}}); err == nil {
		t.Error("missing file accepted")
	}
}

// TestAssumeRoleAnswersAreBounded: the STS client the SDK builds for an
// assume-role profile while loading reads its answers under the same 2 s
// read bound and 4 MiB cap as the service clients.
func TestAssumeRoleAnswersAreBounded(t *testing.T) {
	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "config")
	writeFile(t, cfgFile, `[profile base]
aws_access_key_id = AKIABASE
aws_secret_access_key = s

[profile op]
role_arn = arn:aws:iam::123456789012:role/op
role_session_name = roll
source_profile = base
`)
	env := []string{"HOME=" + filepath.Join(dir, "home"), "AWS_CONFIG_FILE=" + cfgFile,
		"AWS_SHARED_CREDENTIALS_FILE=" + filepath.Join(dir, "none")}
	for name, want := range map[string]string{
		"assume-stall": "uncertain-timeout:api",
		"assume-big":   "uncertain-too-large:api",
	} {
		out := runHelperProcess(t, name, "op", env...)
		if out.NewError != "" {
			t.Fatalf("%s: New %s", name, out.NewError)
		}
		if out.Errors["describe"] != want {
			t.Errorf("%s: describe %q, want %q", name, out.Errors["describe"], want)
		}
		if !reflect.DeepEqual(out.Actions, []string{"AssumeRole"}) || out.Hosts["AssumeRole"] != "sts.eu-west-1.amazonaws.com" {
			t.Errorf("%s: requests %v %v, want only AssumeRole to regional STS", name, out.Actions, out.Hosts)
		}
		if name == "assume-stall" && (out.DescribeMillis < 2000 || out.DescribeMillis > 5000) {
			t.Errorf("stalled AssumeRole gave up after %d ms, want about 2000", out.DescribeMillis)
		}
	}
}

// The Adapter holds no Auto Scaling, ELB, EC2 or SSM client, at any depth
// of its fields: a client reachable from it keeps every operation of that
// service in the release binary (see Adapter), which took it past
// execsandbox.BinaryLimit.
func TestAdapterHoldsNoLargeClient(t *testing.T) {
	banned := map[string]bool{
		"github.com/aws/aws-sdk-go-v2/service/autoscaling":            true,
		"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2": true,
		"github.com/aws/aws-sdk-go-v2/service/ec2":                    true,
		"github.com/aws/aws-sdk-go-v2/service/ssm":                    true,
	}
	seen := map[reflect.Type]bool{}
	var walk func(ty reflect.Type, path string)
	walk = func(ty reflect.Type, path string) {
		if seen[ty] {
			return
		}
		seen[ty] = true
		if ty.Name() == "Client" && banned[ty.PkgPath()] {
			t.Errorf("Adapter%s holds %s.Client", path, ty.PkgPath())
		}
		switch ty.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
			walk(ty.Elem(), path)
		case reflect.Struct:
			if ty.PkgPath() != "github.com/carlosframework/platform/internal/grouprollaws" {
				return
			}
			for i := 0; i < ty.NumField(); i++ {
				f := ty.Field(i)
				walk(f.Type, path+"."+f.Name)
			}
		}
	}
	walk(reflect.TypeOf(Adapter{}), "")
}
