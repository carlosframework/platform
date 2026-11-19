package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/smithy-go"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/media/mediatest"
	"github.com/carlosframework/platform/internal/mediaaws"
	"github.com/carlosframework/platform/internal/perf"
)

const (
	testMediaAccount = "123456789012"
	testMediaRegion  = "eu-west-1"
	testMediaPrefix  = "carlos-test-"
	testMediaDigest  = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

// testMediaConfig is a CARLOS_MEDIA_ENGINE every check accepts.
func testMediaConfig() mediaaws.Config {
	defs := map[string]string{}
	for _, preset := range []string{media.PresetVideo720p, media.PresetAudioAAC} {
		for _, class := range []string{media.ClassShort, media.ClassLong} {
			key := media.ClassKey{Preset: preset, Class: class}
			defs[key.String()] = "arn:aws:ecs:" + testMediaRegion + ":" + testMediaAccount +
				":task-definition/media-" + preset + "-" + class + ":3"
		}
	}
	return mediaaws.Config{
		V:               1,
		Region:          testMediaRegion,
		Cluster:         "media",
		TaskDefinitions: defs,
		Subnets:         []string{"subnet-0123456789abcdef0"},
		SecurityGroup:   "sg-0123456789abcdef0",
		ConversionRole:  "arn:aws:iam::" + testMediaAccount + ":role/media-conversion",
		ResultsBucket:   "carlos-media-results",
		StorePrefix:     testMediaPrefix,
		AccountID:       testMediaAccount,
		Image:           media.ImageInfo{Digest: testMediaDigest, BuiltAt: "2026-11-01T00:00:00Z", FFmpeg: "7.1.5"},
	}
}

// testMediaEngine is testMediaConfig as the variable holds it, after edit.
func testMediaEngine(t *testing.T, edit func(*mediaaws.Config)) string {
	t.Helper()
	c := testMediaConfig()
	if edit != nil {
		edit(&c)
	}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// fakeMediaClients counts what mediaFromEnv asks of the cloud.
type fakeMediaClients struct {
	account     string
	identityErr error
	s3Err       error
	engineErr   error

	identities, s3s, engines int
	s3Region, s3Endpoint     string
	identityRegion           string
	engineConfig             mediaaws.Config
	engine                   media.Engine
	grants                   media.Grants
}

func (f *fakeMediaClients) clients() mediaClients {
	return mediaClients{
		identity: func(_ context.Context, region string) (string, error) {
			f.identities++
			f.identityRegion = region
			return f.account, f.identityErr
		},
		newS3: func(_ context.Context, region, endpoint string) (mediaaws.S3API, error) {
			f.s3s++
			f.s3Region, f.s3Endpoint = region, endpoint
			return nil, f.s3Err
		},
		newEngine: func(_ context.Context, c mediaaws.Config) (media.Engine, media.Grants, error) {
			f.engines++
			f.engineConfig = c
			if f.engineErr != nil {
				return nil, nil, f.engineErr
			}
			return f.engine, f.grants, nil
		},
	}
}

func newFakeMediaClients() *fakeMediaClients {
	return &fakeMediaClients{
		account: testMediaAccount,
		engine:  mediatest.NewFakeEngine(time.Now),
		grants:  mediatest.NewFakeGrants(time.Now),
	}
}

func testStoreEnv() storeEnv {
	return storeEnv{Backend: "aws", Region: testMediaRegion, Prefix: testMediaPrefix}
}

func mediaEnv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestMediaFromEnvUnset(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"nothing set":             nil,
		"blank":                   {"CARLOS_MEDIA_ENGINE": "  ", "CARLOS_STORE_CONVERSION": " "},
		"conversion off":          {"CARLOS_STORE_CONVERSION": "0"},
		"limits alone are unread": {"CARLOS_MEDIA_LIMITS": "not a limit"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeMediaClients()
			got, err := mediaFromEnv(context.Background(), mediaEnv(env), testStoreEnv(), f.clients())
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, console.MediaConfig{}) {
				t.Fatalf("configured %+v, want nothing", got)
			}
			if f.identities+f.s3s+f.engines != 0 {
				t.Fatalf("cloud clients used: identity %d, s3 %d, engine %d", f.identities, f.s3s, f.engines)
			}
		})
	}
}

// CARLOS_STORE_CONVERSION=1 alone is browser uploads with no engine: the
// bucket settings and the account, and nothing that converts.
func TestMediaFromEnvConversionOnly(t *testing.T) {
	f := newFakeMediaClients()
	store := testStoreEnv()
	store.Endpoint = "http://127.0.0.1:9000"
	got, err := mediaFromEnv(context.Background(), mediaEnv(map[string]string{
		"CARLOS_STORE_CONVERSION": "1",
		"CARLOS_MEDIA_LIMITS":     "not a limit",
	}), store, f.clients())
	if err != nil {
		t.Fatal(err)
	}
	if !got.StoreConversion || got.StoreBuckets == nil || got.StoreAccountID != testMediaAccount {
		t.Fatalf("conversion = %v, buckets = %v, account = %q", got.StoreConversion, got.StoreBuckets, got.StoreAccountID)
	}
	if got.MediaEngine != nil || got.MediaGrants != nil || got.MediaRegion != "" || got.MediaImage != (media.ImageInfo{}) {
		t.Fatalf("an engine is configured: %+v", got)
	}
	if f.identities != 1 || f.identityRegion != testMediaRegion {
		t.Fatalf("identity called %d times in %q, want once in %s", f.identities, f.identityRegion, testMediaRegion)
	}
	if f.s3s != 1 || f.s3Region != testMediaRegion || f.s3Endpoint != store.Endpoint {
		t.Fatalf("s3 client %d times for %q at %q", f.s3s, f.s3Region, f.s3Endpoint)
	}
	if f.engines != 0 {
		t.Fatalf("engine built %d times", f.engines)
	}
}

func TestMediaFromEnvEngine(t *testing.T) {
	f := newFakeMediaClients()
	got, err := mediaFromEnv(context.Background(), mediaEnv(map[string]string{
		"CARLOS_STORE_CONVERSION": "1",
		"CARLOS_MEDIA_ENGINE":     testMediaEngine(t, nil),
		"CARLOS_MEDIA_LIMITS":     "short=3",
	}), testStoreEnv(), f.clients())
	if err != nil {
		t.Fatal(err)
	}
	want := media.DefaultLimits()
	want.Short = 3
	if got.MediaLimits != want {
		t.Fatalf("limits = %+v, want %+v", got.MediaLimits, want)
	}
	if got.MediaEngine != f.engine || got.MediaGrants != f.grants {
		t.Fatalf("engine %v grants %v are not the adapters built", got.MediaEngine, got.MediaGrants)
	}
	if got.MediaRegion != testMediaRegion || got.MediaImage != testMediaConfig().Image {
		t.Fatalf("region %q image %+v", got.MediaRegion, got.MediaImage)
	}
	if !got.StoreConversion || got.StoreBuckets == nil || got.StoreAccountID != testMediaAccount {
		t.Fatalf("conversion = %v, buckets = %v, account = %q", got.StoreConversion, got.StoreBuckets, got.StoreAccountID)
	}
	if f.identities != 1 || f.engines != 1 || f.engineConfig.Cluster != "media" {
		t.Fatalf("identity %d, engine %d, config %+v", f.identities, f.engines, f.engineConfig)
	}
}

// Every refusal stops the boot, names the variable to fix, and is decided
// before an engine is built.
func TestMediaFromEnvRefusals(t *testing.T) {
	const secret = "hunter2-do-not-print"
	engine := func(edit func(*mediaaws.Config)) string { return testMediaEngine(t, edit) }
	for _, tc := range []struct {
		name  string
		env   map[string]string
		store func(*storeEnv)
		want  string
	}{
		{
			name: "conversion is neither on nor off",
			env:  map[string]string{"CARLOS_STORE_CONVERSION": "true"},
			want: "CARLOS_STORE_CONVERSION",
		},
		{
			name:  "conversion without a store backend",
			env:   map[string]string{"CARLOS_STORE_CONVERSION": "1"},
			store: func(s *storeEnv) { *s = storeEnv{} },
			want:  "CARLOS_STORE_BACKEND",
		},
		{
			name: "engine without conversion",
			env:  map[string]string{"CARLOS_MEDIA_ENGINE": engine(nil)},
			want: "CARLOS_STORE_CONVERSION=1",
		},
		{
			name: "malformed engine",
			env:  map[string]string{"CARLOS_STORE_CONVERSION": "1", "CARLOS_MEDIA_ENGINE": `{"v":1,"token":"` + secret + `"}`},
			want: "CARLOS_MEDIA_ENGINE",
		},
		{
			name: "engine that is not JSON",
			env:  map[string]string{"CARLOS_STORE_CONVERSION": "1", "CARLOS_MEDIA_ENGINE": secret},
			want: "CARLOS_MEDIA_ENGINE",
		},
		{
			name: "engine in another region",
			env: map[string]string{"CARLOS_STORE_CONVERSION": "1", "CARLOS_MEDIA_ENGINE": engine(func(c *mediaaws.Config) {
				c.Region = "us-east-1"
				for k, v := range c.TaskDefinitions {
					c.TaskDefinitions[k] = strings.Replace(v, testMediaRegion, "us-east-1", 1)
				}
			})},
			want: "CARLOS_STORE_REGION",
		},
		{
			name: "engine for another store prefix",
			env: map[string]string{"CARLOS_STORE_CONVERSION": "1", "CARLOS_MEDIA_ENGINE": engine(func(c *mediaaws.Config) {
				c.StorePrefix = "other-"
			})},
			want: "CARLOS_STORE_BUCKET_PREFIX",
		},
		{
			name: "engine in another account",
			env: map[string]string{"CARLOS_STORE_CONVERSION": "1", "CARLOS_MEDIA_ENGINE": engine(func(c *mediaaws.Config) {
				c.AccountID = "210987654321"
				c.ConversionRole = "arn:aws:iam::210987654321:role/media-conversion"
				for k, v := range c.TaskDefinitions {
					c.TaskDefinitions[k] = strings.Replace(v, testMediaAccount, "210987654321", 1)
				}
			})},
			want: "account",
		},
		{
			name:  "engine with a custom store endpoint",
			env:   map[string]string{"CARLOS_STORE_CONVERSION": "1", "CARLOS_MEDIA_ENGINE": engine(nil)},
			store: func(s *storeEnv) { s.Endpoint = "http://" + secret + "@127.0.0.1:9000" },
			want:  "CARLOS_STORE_ENDPOINT",
		},
		{
			name: "malformed limits",
			env:  map[string]string{"CARLOS_STORE_CONVERSION": "1", "CARLOS_MEDIA_ENGINE": engine(nil), "CARLOS_MEDIA_LIMITS": "short=none"},
			want: "CARLOS_MEDIA_LIMITS",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeMediaClients()
			store := testStoreEnv()
			if tc.store != nil {
				tc.store(&store)
			}
			got, err := mediaFromEnv(context.Background(), mediaEnv(tc.env), store, f.clients())
			if err == nil {
				t.Fatalf("accepted: %+v", got)
			}
			if errors.Is(err, errMediaCloud) {
				t.Fatalf("a bad setting reads as a cloud failure, so the console would boot past it: %v", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not name %q", err, tc.want)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error prints the setting's value: %q", err)
			}
			if f.engines != 0 {
				t.Fatal("an engine was built for a refused setting")
			}
			if !reflect.DeepEqual(got, console.MediaConfig{}) {
				t.Fatalf("a refusal also configured %+v", got)
			}
		})
	}
}

// A bad setting is reported whether or not the cloud answers: only the
// account comparison needs STS.
func TestMediaFromEnvChecksSettingsBeforeTheCloud(t *testing.T) {
	f := newFakeMediaClients()
	_, err := mediaFromEnv(context.Background(), mediaEnv(map[string]string{
		"CARLOS_STORE_CONVERSION": "1",
		"CARLOS_MEDIA_ENGINE":     "{",
	}), testStoreEnv(), f.clients())
	if err == nil {
		t.Fatal("accepted")
	}
	if f.identities != 0 {
		t.Fatalf("STS called %d times before the setting was checked", f.identities)
	}
}

// A cloud that does not answer is not a bad setting: errMediaCloud is how
// mediaConfig tells the two apart, and nothing is half configured.
func TestMediaFromEnvCloudFailures(t *testing.T) {
	boom := errors.New("boom")
	for name, breakIt := range map[string]func(*fakeMediaClients){
		"identity": func(f *fakeMediaClients) { f.identityErr = boom },
		"no account in the answer": func(f *fakeMediaClients) {
			f.account = ""
		},
		"s3 client": func(f *fakeMediaClients) { f.s3Err = boom },
		"engine":    func(f *fakeMediaClients) { f.engineErr = boom },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeMediaClients()
			breakIt(f)
			got, err := mediaFromEnv(context.Background(), mediaEnv(map[string]string{
				"CARLOS_STORE_CONVERSION": "1",
				"CARLOS_MEDIA_ENGINE":     testMediaEngine(t, nil),
			}), testStoreEnv(), f.clients())
			if !errors.Is(err, errMediaCloud) {
				t.Fatalf("err = %v, want errMediaCloud", err)
			}
			if !reflect.DeepEqual(got, console.MediaConfig{}) {
				t.Fatalf("half configured: %+v", got)
			}
		})
	}
}

// mediaInheritedAWSEnv are the variables through which the environment running
// a test could send an AWS client somewhere other than its stub, or hand it
// another identity.
var mediaInheritedAWSEnv = []string{
	"AWS_ENDPOINT_URL_STS",
	"AWS_ENDPOINT_URL_S3",
	"AWS_ENDPOINT_URL_ECS",
	"AWS_IGNORE_CONFIGURED_ENDPOINT_URLS",
	"AWS_PROFILE",
	"AWS_DEFAULT_PROFILE",
	"AWS_SESSION_TOKEN",
	"AWS_ROLE_ARN",
	"AWS_WEB_IDENTITY_TOKEN_FILE",
}

// isolateMediaAWSEnv holds this process's AWS clients to endpoint, whatever
// the environment running the test has set: a service-specific endpoint
// variable outranks AWS_ENDPOINT_URL.
func isolateMediaAWSEnv(t *testing.T, endpoint string) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"config", "credentials"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range mediaInheritedAWSEnv {
		t.Setenv(key, "")
	}
	t.Setenv("HOME", dir)
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "credentials"))
	t.Setenv("AWS_ENDPOINT_URL", endpoint)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIASTUBSTUBSTUBSTUB")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "stub")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
}

// Whatever the environment holds, isolateMediaAWSEnv leaves none of it for a
// client to read.
func TestIsolateMediaAWSEnv(t *testing.T) {
	for _, key := range mediaInheritedAWSEnv {
		t.Setenv(key, "inherited")
	}
	t.Setenv("AWS_CONFIG_FILE", "/inherited/config")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/inherited/credentials")
	isolateMediaAWSEnv(t, "http://127.0.0.1:1")
	for _, key := range mediaInheritedAWSEnv {
		if v := os.Getenv(key); v != "" {
			t.Errorf("%s = %q survives", key, v)
		}
	}
	for _, key := range []string{"AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"} {
		b, err := os.ReadFile(os.Getenv(key))
		if err != nil || len(b) != 0 {
			t.Errorf("%s = %q: %d bytes, %v; want an empty file", key, os.Getenv(key), len(b), err)
		}
	}
	if got := os.Getenv("AWS_ENDPOINT_URL"); got != "http://127.0.0.1:1" {
		t.Errorf("AWS_ENDPOINT_URL = %q", got)
	}
}

// What a cloud failure says is the step and a safe cause, never the error's
// own text: an SDK error can quote a request URL or the service's answer.
func TestMediaFromEnvCloudFailuresPrintNoRawError(t *testing.T) {
	const secret = "hunter2-do-not-print"
	env := func(t *testing.T) func(string) string {
		return mediaEnv(map[string]string{"CARLOS_STORE_CONVERSION": "1", "CARLOS_MEDIA_ENGINE": testMediaEngine(t, nil)})
	}
	transport := errors.New(`Post "https://sts.example.com/` + secret + `": dial tcp: refused`)
	for _, tc := range []struct {
		name    string
		breakIt func(*fakeMediaClients)
		want    string
	}{
		{"identity, transport", func(f *fakeMediaClients) { f.identityErr = transport }, "sts GetCallerIdentity: the request failed before an answer came back"},
		{"identity, service", func(f *fakeMediaClients) {
			f.identityErr = &smithy.GenericAPIError{Code: "AccessDenied", Message: secret}
		}, "sts GetCallerIdentity: AccessDenied"},
		{"identity, a code that is not a code", func(f *fakeMediaClients) {
			f.identityErr = &smithy.GenericAPIError{Code: "https://example.com/" + secret, Message: secret}
		}, "sts GetCallerIdentity: the request failed before an answer came back"},
		{"s3 client", func(f *fakeMediaClients) { f.s3Err = transport }, "build the S3 client: "},
		{"engine", func(f *fakeMediaClients) { f.engineErr = transport }, "build the conversion engine: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeMediaClients()
			tc.breakIt(f)
			_, err := mediaFromEnv(context.Background(), env(t), testStoreEnv(), f.clients())
			if !errors.Is(err, errMediaCloud) {
				t.Fatalf("err = %v, want errMediaCloud", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("the error repeats the raw failure: %q", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not say %q", err, tc.want)
			}
		})
	}
}

// The boot's one log line is the deck's row.
func TestMediaOffAtBootIsTheDecksWording(t *testing.T) {
	deck, err := os.ReadFile("../../docs/superpowers/notes/media-conversion-copy-deck.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(deck), "| `console.media.off_at_boot` | `"+mediaOffAtBoot+"`") {
		t.Fatalf("the deck has no console.media.off_at_boot row reading %q", mediaOffAtBoot)
	}
}

// Every S3 request the engine's adapters send lands on the console's request
// meter, through the clients production builds: the console's own listing and
// the conversion role's HEAD. STS is not S3 and is not counted.
func TestEngineS3RequestsAreCounted(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the stub endpoint is scrubbed from a console running as root")
	}
	var mu sync.Mutex
	seen := map[string]int{}
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodHead:
			seen["head"]++
			w.Header().Set("ETag", `"0123456789abcdef0123456789abcdef"`)
			w.Header().Set("Content-Length", "5")
		case r.URL.Query().Get("list-type") == "2":
			seen["list"]++
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprint(w, `<ListBucketResult><KeyCount>1</KeyCount><Contents><Key>uploads/clip.mov</Key></Contents></ListBucketResult>`)
		case strings.Contains(string(body), "Action=AssumeRole"):
			seen["assume"]++
			w.Header().Set("Content-Type", "text/xml")
			fmt.Fprintf(w, `<AssumeRoleResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><AssumeRoleResult><Credentials><AccessKeyId>ASIASTUB</AccessKeyId><SecretAccessKey>stub</SecretAccessKey><SessionToken>stub</SessionToken><Expiration>%s</Expiration></Credentials></AssumeRoleResult></AssumeRoleResponse>`,
				time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		default:
			seen["other"]++
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer stub.Close()
	isolateMediaAWSEnv(t, stub.URL)

	rec := new(perf.Recorder)
	_, grants, err := realMediaClients(rec, mediaaws.WithS3Endpoint(stub.URL)).newEngine(context.Background(), testMediaConfig())
	if err != nil {
		t.Fatal(err)
	}
	head, err := grants.Head(context.Background(), testMediaPrefix+"shop", "uploads/clip.mov")
	if err != nil {
		t.Fatal(err)
	}
	if head.Size != 5 {
		t.Fatalf("head = %+v", head)
	}
	mu.Lock()
	defer mu.Unlock()
	if seen["list"] != 1 || seen["head"] != 1 || seen["assume"] != 1 || seen["other"] != 0 {
		t.Fatalf("the stub saw %v", seen)
	}
	if got := rec.Background()["s3"]; got != 2 {
		t.Fatalf("the meter counted %d S3 requests, want the listing and the HEAD", got)
	}
}
