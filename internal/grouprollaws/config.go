// Package grouprollaws is the AWS adapter for carlos system group (spec
// §5.1): Auto Scaling, Elastic Load Balancing, EC2, Systems Manager and STS
// calls behind grouproll.Group. The core (internal/grouproll) names no
// provider; this package is where AWS lives.
package grouprollaws

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/smithy-go/middleware"

	"github.com/carlosframework/platform/internal/grouproll"
)

// allowedNames are the variables IsolateEnvironment keeps (spec §4 item 1),
// besides every LC_* variable.
var allowedNames = map[string]bool{
	"HOME": true, "PATH": true, "TMPDIR": true, "TERM": true, "LANG": true, "USER": true,
	"AWS_CONFIG_FILE": true, "AWS_SHARED_CREDENTIALS_FILE": true, "AWS_CA_BUNDLE": true,
}

// allowedEnvironment is the allow-listed part of environ, in its order.
func allowedEnvironment(environ []string) []string {
	var kept []string
	for _, kv := range environ {
		name, _, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			continue
		}
		if allowedNames[name] || (strings.HasPrefix(name, "LC_") && len(name) > len("LC_")) {
			kept = append(kept, kv)
		}
	}
	return kept
}

// IsolateEnvironment rebuilds the process environment from the spec §4
// allow-list, then sets AWS_IGNORE_CONFIGURED_ENDPOINT_URLS=true,
// AWS_EC2_METADATA_DISABLED=true and AWS_PROFILE to profile. Ambient keys,
// AWS_DEFAULT_PROFILE, container and web-identity variables and endpoint
// overrides are gone for the SDK and for the Session Manager plugin.
//
// The CLI calls it first, before any goroutine starts, after resolving the
// state directory and the shared files (ResolveSharedFiles).
func IsolateEnvironment(profile string) error {
	if profile == "" {
		return grouproll.Refusal{Key: "config_invalid"}
	}
	kept := allowedEnvironment(os.Environ())
	os.Clearenv()
	for _, kv := range kept {
		name, value, _ := strings.Cut(kv, "=")
		if err := os.Setenv(name, value); err != nil {
			return err
		}
	}
	for _, kv := range [][2]string{
		{"AWS_IGNORE_CONFIGURED_ENDPOINT_URLS", "true"},
		{"AWS_EC2_METADATA_DISABLED", "true"},
		{"AWS_PROFILE", profile},
	} {
		if err := os.Setenv(kv[0], kv[1]); err != nil {
			return err
		}
	}
	return nil
}

// SharedFiles are the shared config and credentials files, resolved once.
// Validation and loading both get these lists, so they read the same files.
type SharedFiles struct {
	Config      []string
	Credentials []string
}

// ResolveSharedFiles names the files the SDK would read: AWS_CONFIG_FILE
// and AWS_SHARED_CREDENTIALS_FILE, else the defaults under the home
// directory. The CLI calls it before IsolateEnvironment.
func ResolveSharedFiles() SharedFiles {
	f := SharedFiles{
		Config:      []string{awsconfig.DefaultSharedConfigFilename()},
		Credentials: []string{awsconfig.DefaultSharedCredentialsFilename()},
	}
	if v := os.Getenv("AWS_CONFIG_FILE"); v != "" {
		f.Config = []string{v}
	}
	if v := os.Getenv("AWS_SHARED_CREDENTIALS_FILE"); v != "" {
		f.Credentials = []string{v}
	}
	return f
}

// checkProfileIdentity is spec §4's stable caller identity rule. It walks
// the profile's source_profile chain as the SDK resolves it and accepts
// exactly static keys, an SSO profile, and assume-role links that name
// role_session_name over an accepted source. Everything else is refused
// before any call: credential_source (any value), credential_process, web
// identity, an assume-role link without role_session_name, and a profile
// whose credentials would come from anywhere else.
func checkProfileIdentity(ctx context.Context, profile string, files SharedFiles) error {
	refuse := func(why string) error {
		return grouproll.Refusal{Key: "profile_identity", Args: map[string]string{"profile": profile, "why": why}}
	}
	sc, err := awsconfig.LoadSharedConfigProfile(ctx, profile, func(o *awsconfig.LoadSharedConfigOptions) {
		o.ConfigFiles = files.Config
		o.CredentialsFiles = files.Credentials
	})
	if err != nil {
		var missing awsconfig.SharedConfigProfileNotExistError
		if errors.As(err, &missing) {
			return refuse("profile " + missing.Profile + " not found")
		}
		return refuse("the shared config cannot be read")
	}
	for link := &sc; link != nil; link = link.Source {
		name := link.Profile
		switch {
		case link.CredentialSource != "":
			return refuse("credential_source is set in " + name)
		case link.CredentialProcess != "":
			return refuse("credential_process is set in " + name)
		case link.WebIdentityTokenFile != "":
			return refuse("web_identity_token_file is set in " + name)
		case link.RoleARN != "" && link.RoleSessionName == "":
			return refuse("role_arn without role_session_name in " + name)
		case link.Source != nil:
			continue
		case link.Credentials.HasKeys():
		case link.SSOSessionName != "" || link.SSOStartURL != "" || link.SSORegion != "" ||
			link.SSOAccountID != "" || link.SSORoleName != "":
		default:
			return refuse("no static keys, SSO or source_profile in " + name)
		}
	}
	return nil
}

type options struct {
	files      *SharedFiles
	httpClient aws.HTTPClient
}

// Option configures New.
type Option func(*options)

// WithSharedFiles passes the shared files the CLI resolved before isolating
// the environment. Without it New resolves them itself.
func WithSharedFiles(f SharedFiles) Option {
	return func(o *options) { o.files = &f }
}

// withHTTPClient replaces the HTTP client (tests record requests with it).
func withHTTPClient(c aws.HTTPClient) Option {
	return func(o *options) { o.httpClient = c }
}

// Timeouts copied from the script's AWS CLI invocation: --cli-connect-timeout
// 2, --cli-read-timeout 2, AWS_MAX_ATTEMPTS=1, and the 15-second process
// bound (`invoke(timeout=15)`).
const (
	connectTimeout = 2 * time.Second
	readTimeout    = 2 * time.Second
	callTimeout    = 15 * time.Second
)

// timedClient is the HTTP client with the script's connect and read bounds.
// Body reads are bounded by boundedClient (transport.go).
func timedClient() *awshttp.BuildableClient {
	return awshttp.NewBuildableClient().
		WithDialerOptions(func(d *net.Dialer) { d.Timeout = connectTimeout }).
		WithTransportOptions(func(t *http.Transport) {
			t.ResponseHeaderTimeout = readTimeout
			t.TLSHandshakeTimeout = connectTimeout
		})
}

// New checks the profile's identity rule, then loads the SDK configuration
// for the config's profile and region from the same shared files, with IMDS
// disabled, one attempt per call, 2-second connect, header and body-read
// timeouts that no defaults mode can replace, a 4 MiB answer cap, and no
// configured endpoint honoured. It makes no AWS call; the engine calls
// CallerIdentity and journals the UserId.
func New(ctx context.Context, c grouproll.Config, opts ...Option) (*Adapter, error) {
	var o options
	for _, fn := range opts {
		fn(&o)
	}
	files := ResolveSharedFiles()
	if o.files != nil {
		files = *o.files
	}
	if err := checkProfileIdentity(ctx, c.Profile, files); err != nil {
		return nil, err
	}
	// A BuildableClient while loading, so AWS_CA_BUNDLE can still apply;
	// newAdapter freezes it for the service clients, and legacy defaults mode
	// keeps the credential clients' copies at these values.
	var httpClient aws.HTTPClient = timedClient()
	if o.httpClient != nil {
		httpClient = o.httpClient
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithSharedConfigProfile(c.Profile),
		awsconfig.WithRegion(c.Region),
		awsconfig.WithSharedConfigFiles(files.Config),
		awsconfig.WithSharedCredentialsFiles(files.Credentials),
		awsconfig.WithEC2IMDSClientEnableState(imds.ClientDisabled),
		awsconfig.WithRetryMaxAttempts(1),
		awsconfig.WithHTTPClient(httpClient),
		// Legacy mode leaves the explicit timeouts alone, also for the
		// credential clients (SSO, STS) the loader builds over this client.
		awsconfig.WithDefaultsMode(aws.DefaultsModeLegacy),
		// The body bounds reach every client the loader builds, credential
		// clients included (they copy the config's APIOptions).
		awsconfig.WithAPIOptions([]func(*middleware.Stack) error{boundBodyOption}),
		func(lo *awsconfig.LoadOptions) error {
			lo.DefaultsModeOptions.IMDSClient = imds.New(imds.Options{ClientEnableState: imds.ClientDisabled})
			return nil
		})
	if err != nil {
		return nil, grouproll.Refusal{Key: "profile_identity", Args: map[string]string{
			"profile": c.Profile, "why": "the SDK cannot load the profile"}}
	}
	// No configured endpoint applies, whatever the environment or profile
	// says: every client resolves the AWS regional endpoint.
	cfg.BaseEndpoint = nil
	return newAdapter(cfg, c), nil
}
