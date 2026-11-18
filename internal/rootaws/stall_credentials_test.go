package rootaws

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/endpointcreds"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// credentialStallServer is a fake credential endpoint for STS (query
// protocol), SSO's GetRoleCredentials, SSO OIDC's CreateToken and container
// credentials (/container): it sends headers and the start of a well-formed
// answer, then nothing more until the test ends. It counts the requests it
// gets, and sends on ended (buffered) when a request's connection closes
// under it.
func credentialStallServer(t *testing.T) (url string, hits *atomic.Int32, ended <-chan struct{}) {
	t.Helper()
	hits = new(atomic.Int32)
	gone := make(chan struct{}, 16)
	url = stallServer(t, func(w http.ResponseWriter, r *http.Request, done <-chan struct{}) {
		hits.Add(1)
		var head string
		switch r.URL.Path {
		case "/federation/credentials":
			w.Header().Set("Content-Type", "application/json")
			head = `{"roleCredentials":{"accessKeyId":"A`
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			head = `{"accessToken":"A`
		case "/container":
			w.Header().Set("Content-Type", "application/json")
			head = `{"AccessKeyId":"A`
		default:
			if err := r.ParseForm(); err != nil {
				t.Errorf("STS request form: %v", err)
				return
			}
			action := r.PostForm.Get("Action")
			w.Header().Set("Content-Type", "text/xml")
			head = `<` + action + `Response xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><` + action + `Result><Credentials><AccessKeyId>A`
		}
		w.Header().Set("Content-Length", "1048576")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, head)
		w.(http.Flusher).Flush()
		block(r, done)
		if r.Context().Err() != nil {
			select {
			case gone <- struct{}{}:
			default:
			}
		}
	})
	return url, hits, gone
}

// credentialEnv points every credential service at endpoint, makes sure the
// SDK honours that (AWS_IGNORE_CONFIGURED_ENDPOINT_URLS would otherwise send
// it to AWS), and gives the loader a home and shared files of its own
// (absent unless a case writes them). It returns the home. The loads'
// clients dial only loopback (localStallLoad), which is the barrier; the
// endpoints are what make the fixtures the place they dial.
func credentialEnv(t *testing.T, endpoint string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(home, "config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(home, "credentials"))
	t.Setenv("AWS_IGNORE_CONFIGURED_ENDPOINT_URLS", "false")
	t.Setenv("AWS_DEFAULTS_MODE", "")
	t.Setenv("AWS_CA_BUNDLE", "")
	for _, svc := range []string{"STS", "SSO", "SSO_OIDC"} {
		t.Setenv("AWS_ENDPOINT_URL_"+svc, endpoint)
	}
	return home
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func webIdentityEnv(t *testing.T, home, _ string) {
	t.Helper()
	token := filepath.Join(home, "token")
	writeFile(t, token, "header.payload.signature")
	t.Setenv("AWS_WEB_IDENTITY_TOKEN_FILE", token)
	t.Setenv("AWS_ROLE_ARN", "arn:aws:iam::123456789012:role/r")
	t.Setenv("AWS_ROLE_SESSION_NAME", "s")
}

func containerEnv(t *testing.T, _, url string) {
	t.Helper()
	t.Setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", url+"/container")
}

// ssoCachedToken writes the SSO token cache entry the SDK reads for key (a
// start URL, or an sso-session name).
func ssoCachedToken(t *testing.T, home, key, body string) {
	t.Helper()
	sum := sha1.Sum([]byte(key))
	writeFile(t, filepath.Join(home, ".aws", "sso", "cache", hex.EncodeToString(sum[:])+".json"), body)
}

// withoutWriterTo hides the request stream's WriterTo from net/http. It
// works around a race in the SDK and net/http that a loopback fixture
// answering at once can hit (it is not in the code under test): smithy
// closes a request body as soon as the response headers arrive, a closed
// body's WriteTo returns io.EOF, and net/http, still finishing the request
// write with a WriteTo-based copy, takes that io.EOF for a write error and
// closes the connection under the response. A plain Read returns the same
// io.EOF, which the copy treats as the end of the body. Without this, about
// one STS fixture run in five fails at once with "use of closed network
// connection" instead of at the bound.
func withoutWriterTo(stack *middleware.Stack) error {
	return stack.Finalize.Add(middleware.FinalizeMiddlewareFunc("rootawsTestWithoutWriterTo",
		func(ctx context.Context, in middleware.FinalizeInput, next middleware.FinalizeHandler) (middleware.FinalizeOutput, middleware.Metadata, error) {
			if req, ok := in.Request.(*smithyhttp.Request); ok {
				if rs, ok := req.GetStream().(io.ReadSeeker); ok {
					r, err := req.SetStream(struct{ io.ReadSeeker }{rs})
					if err != nil {
						return middleware.FinalizeOutput{}, middleware.Metadata{}, err
					}
					in.Request = r
				}
			}
			return next.HandleFinalize(ctx, in)
		}), middleware.After)
}

// testLoadOptions are the options every fixture load takes: one attempt
// per call, the container provider included, and withoutWriterTo.
var testLoadOptions = []func(*awsconfig.LoadOptions) error{
	awsconfig.WithRetryMaxAttempts(1),
	awsconfig.WithAPIOptions([]func(*middleware.Stack) error{withoutWriterTo}),
	awsconfig.WithEndpointCredentialOptions(func(o *endpointcreds.Options) {
		o.Retryer = retry.AddWithMaxAttempts(retry.NewStandard(), 1)
	}),
}

type credentialLoader func(l *stallLoad, opts ...func(*awsconfig.LoadOptions) error) (aws.Config, error)

// The non-root branch of LoadDefaultConfig, and its root branch with the
// bounds around it as LoadDefaultConfig puts them.
var (
	loadThroughDefault credentialLoader = func(l *stallLoad, opts ...func(*awsconfig.LoadOptions) error) (aws.Config, error) {
		return loadDefaultConfig(context.Background(), l, opts...)
	}
	loadThroughRoot credentialLoader = func(l *stallLoad, opts ...func(*awsconfig.LoadOptions) error) (aws.Config, error) {
		cfg, err := loadRootConfig(context.Background(), filepath.Join(os.Getenv("HOME"), "absent"), l.options(opts)...)
		if err != nil {
			return cfg, err
		}
		return boundConfig(cfg, l)
	}
)

var profileTarget = []func(*awsconfig.LoadOptions) error{awsconfig.WithSharedConfigProfile("target")}

// A credential response that stalls mid-body fails at the body bound,
// through the real loader, for each client the SDK builds while loading
// (#1143): STS for web identity and assume-role, SSO, SSO OIDC's token
// refresh, and container credentials. Before, the first four had the
// header bound only and container credentials no bound at all, so a
// stalled body held the credential refresh for good.
func TestStallCredentialBodyFails(t *testing.T) {
	cases := []struct {
		name     string
		nonRoot  bool // the case reads shared files, which root's branch refuses
		load     credentialLoader
		setup    func(t *testing.T, home, url string)
		loadOpts []func(*awsconfig.LoadOptions) error
	}{
		{name: "web identity", load: loadThroughDefault, setup: webIdentityEnv},
		{name: "web identity, root branch", load: loadThroughRoot, setup: webIdentityEnv},
		{name: "container", load: loadThroughDefault, setup: containerEnv},
		{name: "container, root branch", load: loadThroughRoot, setup: containerEnv},
		{name: "assume role", nonRoot: true, load: loadThroughDefault, loadOpts: profileTarget,
			setup: func(t *testing.T, home, _ string) {
				writeFile(t, os.Getenv("AWS_CONFIG_FILE"), "[profile target]\nrole_arn = arn:aws:iam::123456789012:role/r\nsource_profile = source\n"+
					"[profile source]\naws_access_key_id = ACCESS\naws_secret_access_key = SECRET\n")
			}},
		{name: "sso", nonRoot: true, load: loadThroughDefault, loadOpts: profileTarget,
			setup: func(t *testing.T, home, _ string) {
				writeFile(t, os.Getenv("AWS_CONFIG_FILE"), "[profile target]\nsso_start_url = https://start.example.com/start\nsso_region = eu-west-1\n"+
					"sso_account_id = 123456789012\nsso_role_name = r\n")
				ssoCachedToken(t, home, "https://start.example.com/start", `{"accessToken":"T","expiresAt":"2999-01-01T00:00:00Z"}`)
			}},
		{name: "sso session token refresh", nonRoot: true, load: loadThroughDefault, loadOpts: profileTarget,
			setup: func(t *testing.T, home, _ string) {
				writeFile(t, os.Getenv("AWS_CONFIG_FILE"), "[profile target]\nsso_session = s\nsso_account_id = 123456789012\nsso_role_name = r\n"+
					"[sso-session s]\nsso_start_url = https://start.example.com/start\nsso_region = eu-west-1\n")
				ssoCachedToken(t, home, "s", `{"accessToken":"T","expiresAt":"2000-01-01T00:00:00Z","refreshToken":"R",`+
					`"clientId":"C","clientSecret":"S","registrationExpiresAt":"2999-01-01T00:00:00Z"}`)
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.nonRoot && os.Geteuid() == 0 {
				t.Skip("reads shared config, which LoadDefaultConfig's root branch refuses")
			}
			url, hits, _ := credentialStallServer(t)
			home := credentialEnv(t, url)
			c.setup(t, home, url)
			l := localStallLoad(testHeaderTimeout, testIdleTimeout)
			cfg, err := c.load(l, append(append([]func(*awsconfig.LoadOptions) error{}, c.loadOpts...), testLoadOptions...)...)
			if err != nil {
				t.Fatal(err)
			}
			wantBodyStall(t, stalls(t, func() error {
				_, err := cfg.Credentials.Retrieve(context.Background())
				return err
			}))
			if hits.Load() == 0 {
				t.Fatal("the fake credential endpoint was never asked")
			}
		})
	}
}

// Login-session credentials, whose sign-in client the SDK gives no way to
// bound, are refused at load, before any request. As an assumed role's
// source this SDK refuses the profile itself; rootaws's check on the
// role's source credentials (boundCredentialClients) is there for an SDK
// that accepts it.
func TestLoginSessionCredentialsRefused(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("reads shared config, which LoadDefaultConfig's root branch refuses")
	}
	cases := map[string]struct {
		profile string
		ours    bool // refused by rootaws, not by the SDK
	}{
		"login session": {"[profile target]\nlogin_session = arn:aws:iam::123456789012:user/u\n", true},
		"assumed from a login session": {"[profile target]\nrole_arn = arn:aws:iam::123456789012:role/r\nsource_profile = source\n" +
			"[profile source]\nlogin_session = arn:aws:iam::123456789012:user/u\n", false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			url, hits, _ := credentialStallServer(t)
			credentialEnv(t, url)
			t.Setenv("AWS_ENDPOINT_URL_SIGNIN", url)
			writeFile(t, os.Getenv("AWS_CONFIG_FILE"), c.profile)
			_, err := loadDefaultConfig(context.Background(), localStallLoad(testHeaderTimeout, testIdleTimeout),
				append(append([]func(*awsconfig.LoadOptions) error{}, profileTarget...), testLoadOptions...)...)
			if err == nil || (c.ours && !errors.Is(err, errLoginSession)) {
				t.Fatalf("loaded login-session credentials: %v", err)
			}
			if hits.Load() != 0 {
				t.Fatal("the refusal came after a request")
			}
		})
	}
}

// The credentials cache retrieves with the caller's deadline removed, so a
// caller that gives up does not end a stalled exchange; the bounded client
// does. This is the fence writer's shape (hostfence.OpenRootFenceStore): a
// literal config over the bounded client, an assume-role provider over STS
// built from it, cached. The caller's short deadline returns at once, and
// the STS request itself still ends at the body bound; a retrieval with no
// deadline at all fails there too.
func TestStallCredentialCacheEndsWithoutCallerContext(t *testing.T) {
	url, hits, ended := credentialStallServer(t)
	credentialEnv(t, url)
	cfg := aws.Config{Region: "eu-west-1", HTTPClient: mustBoundedClient(localStallLoad(testHeaderTimeout, testIdleTimeout).loading, testIdleTimeout),
		RetryMaxAttempts: 1, APIOptions: []func(*middleware.Stack) error{withoutWriterTo},
		Credentials: aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider("ACCESS", "SECRET", ""))}
	client := sts.NewFromConfig(cfg, func(o *sts.Options) { o.BaseEndpoint = aws.String(url) })
	cache := aws.NewCredentialsCache(stscreds.NewAssumeRoleProvider(client, "arn:aws:iam::123456789012:role/r"))

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := cache.Retrieve(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the caller's deadline did not return it: %v", err)
	}
	select {
	case <-ended:
	case <-time.After(stallDeadline):
		t.Fatalf("the STS request the caller gave up on was still open after %s", stallDeadline)
	}
	wantBodyStall(t, stalls(t, func() error {
		_, err := cache.Retrieve(context.Background())
		return err
	}))
	if hits.Load() == 0 {
		t.Fatal("the fake STS endpoint was never asked")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A caller's explicit client carries the credential calls too: the loader
// bounds only the clients it built over its own.
func TestCallerClientCarriesCredentialCalls(t *testing.T) {
	url, hits, _ := credentialStallServer(t)
	home := credentialEnv(t, url)
	webIdentityEnv(t, home, url)
	var seen atomic.Int32
	own := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		seen.Add(1)
		return nil, errors.New("the caller's transport")
	})}
	l := localStallLoad(testHeaderTimeout, testIdleTimeout)
	cfg, err := loadDefaultConfig(context.Background(), l, append([]func(*awsconfig.LoadOptions) error{awsconfig.WithHTTPClient(own)}, testLoadOptions...)...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Credentials.Retrieve(context.Background()); err == nil {
		t.Fatal("retrieval through a failing transport succeeded")
	}
	if seen.Load() == 0 || hits.Load() != 0 {
		t.Fatalf("the STS call went %d times through the caller's client and %d times past it", seen.Load(), hits.Load())
	}
}
