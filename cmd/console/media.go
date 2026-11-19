package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/mediaaws"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/perf"
	"github.com/carlosframework/platform/internal/rootaws"
)

// mediaBootTimeout bounds the cloud calls media wiring makes at boot: one
// sts:GetCallerIdentity and loading the AWS configuration.
const mediaBootTimeout = 30 * time.Second

// mediaOffAtBoot is the deck's console.media.off_at_boot, logged once when
// the cloud does not answer at boot. The console then retries the wiring
// in the background (console.MediaConfig.MediaRetry).
const mediaOffAtBoot = "console: media conversion is off until the cloud answers; trying again in the background: %v"

// errMediaCloud marks a media wiring failure that is the cloud's and not the
// operator's: the settings are fine, but the account could not be read or a
// client could not be built. mediaConfig boots past it with media off.
var errMediaCloud = errors.New("the cloud account could not be reached")

// mediaCloudFailure is errMediaCloud for one step. The cause is
// mediaaws.SafeCause and never err's own text: an SDK error can quote a
// request URL or the service's response, and this line goes to the boot log.
func mediaCloudFailure(step string, err error) error {
	return fmt.Errorf("%w: %s: %s", errMediaCloud, step, mediaaws.SafeCause(err))
}

// storeEnv is the part of CARLOS_STORE_* media wiring compares the engine
// with: storeBackend's checked values, Backend "" on a deployment with no
// object storage.
type storeEnv struct {
	Backend, Region, Prefix, Endpoint string
}

// mediaClients are the cloud half of mediaFromEnv, so a test reaches every
// branch with no network and no credential. realMediaClients is production's.
type mediaClients struct {
	// identity answers the account the console's own credentials are in.
	identity func(ctx context.Context, region string) (string, error)
	// newS3 builds the client that reads and writes store bucket settings.
	newS3 func(ctx context.Context, region, endpoint string) (mediaaws.S3API, error)
	// newEngine builds the engine and the grants.
	newEngine func(ctx context.Context, c mediaaws.Config) (media.Engine, media.Grants, error)
}

// realMediaClients builds the AWS adapters. Every S3 request they send is
// timed and counted on rec like the console's other S3 calls. engineOpts are
// added to the engine's options: a test's stub endpoint, and nothing in
// production.
func realMediaClients(rec *perf.Recorder, engineOpts ...mediaaws.GrantsOption) mediaClients {
	return mediaClients{
		identity: callerAccount,
		newS3: func(ctx context.Context, region, endpoint string) (mediaaws.S3API, error) {
			client, err := objstore.S3ClientFor(ctx, region, endpoint)
			if err != nil {
				return nil, err
			}
			wrap := console.TimeS3HTTP(rec)
			return awss3.New(client.Options(), func(o *awss3.Options) { o.HTTPClient = wrap(o.HTTPClient) }), nil
		},
		newEngine: func(ctx context.Context, c mediaaws.Config) (media.Engine, media.Grants, error) {
			opts := append([]mediaaws.GrantsOption{mediaaws.WithS3HTTP(console.TimeS3HTTP(rec))}, engineOpts...)
			return mediaaws.New(ctx, c, opts...)
		},
	}
}

// callerAccount is sts:GetCallerIdentity's account.
func callerAccount(ctx context.Context, region string) (string, error) {
	cfg, err := rootaws.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return "", fmt.Errorf("load AWS configuration: %w", err)
	}
	out, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return "", fmt.Errorf("sts GetCallerIdentity: %w", err)
	}
	return aws.ToString(out.Account), nil
}

// storeConversionOn reads CARLOS_STORE_CONVERSION. A value that is neither on
// nor off is refused: read as off, a typo would leave uploads and conversion
// refusing on a deployment whose operator turned them on.
func storeConversionOn(getenv func(string) string) (bool, error) {
	switch v := strings.TrimSpace(getenv("CARLOS_STORE_CONVERSION")); v {
	case "", "0":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, fmt.Errorf("CARLOS_STORE_CONVERSION %q is not a value this build knows: set 1 to turn it on, or leave it unset", v)
	}
}

// mediaEngineConfig parses CARLOS_MEDIA_ENGINE and CARLOS_MEDIA_LIMITS and
// holds the engine to the deployment's stores. Its errors never quote the
// engine setting: mediaaws.ParseConfig's name the field at fault, not its
// value.
func mediaEngineConfig(getenv func(string) string, raw string, store storeEnv) (mediaaws.Config, media.Limits, error) {
	c, err := mediaaws.ParseConfig(raw)
	if err != nil {
		return mediaaws.Config{}, media.Limits{}, fmt.Errorf("CARLOS_MEDIA_ENGINE: %w", err)
	}
	// The value is not quoted: an endpoint URL can carry credentials.
	if store.Endpoint != "" {
		return mediaaws.Config{}, media.Limits{}, errors.New("CARLOS_MEDIA_ENGINE: CARLOS_STORE_ENDPOINT is also set, and the engine's transfers go to AWS S3, not to that store; unset one of them")
	}
	if c.Region != store.Region {
		return mediaaws.Config{}, media.Limits{}, fmt.Errorf("CARLOS_MEDIA_ENGINE: the engine is in region %s but CARLOS_STORE_REGION is %s; an engine converts only from stores in its own region", c.Region, store.Region)
	}
	if c.StorePrefix != store.Prefix {
		return mediaaws.Config{}, media.Limits{}, fmt.Errorf("CARLOS_MEDIA_ENGINE: the engine's store_prefix is %q but CARLOS_STORE_BUCKET_PREFIX is %q; the conversion role can reach only buckets under its own prefix", c.StorePrefix, store.Prefix)
	}
	limits, err := media.ParseLimits(getenv("CARLOS_MEDIA_LIMITS"))
	if err != nil {
		return mediaaws.Config{}, media.Limits{}, fmt.Errorf("CARLOS_MEDIA_LIMITS: %w", err)
	}
	return c, limits, nil
}

// mediaFromEnv is the media half of the console's config, from
// CARLOS_STORE_CONVERSION, CARLOS_MEDIA_ENGINE and CARLOS_MEDIA_LIMITS. With
// the first two unset it reads nothing else and calls nothing: the console
// has no engine and its doors answer not_configured.
//
// CARLOS_STORE_CONVERSION=1 alone is browser uploads, which need the store
// bucket settings and no engine. CARLOS_MEDIA_LIMITS is read only with an
// engine, the one thing it limits.
//
// A setting that is wrong is an error, decided before any cloud call where it
// can be. A cloud that does not answer is errMediaCloud. Either way nothing is
// half configured. A host-claim console is not refused here: both doors and
// the pass already refuse there (spec A1).
func mediaFromEnv(ctx context.Context, getenv func(string) string, store storeEnv, clients mediaClients) (console.MediaConfig, error) {
	conversion, err := storeConversionOn(getenv)
	if err != nil {
		return console.MediaConfig{}, err
	}
	rawEngine := strings.TrimSpace(getenv("CARLOS_MEDIA_ENGINE"))
	if !conversion && rawEngine == "" {
		return console.MediaConfig{}, nil
	}
	if !conversion {
		return console.MediaConfig{}, errors.New("CARLOS_MEDIA_ENGINE is set: also set CARLOS_STORE_CONVERSION=1 (conversion reads and sets store bucket settings)")
	}
	if store.Backend == "" {
		return console.MediaConfig{}, errors.New("CARLOS_STORE_CONVERSION=1 is set: also set CARLOS_STORE_BACKEND (there are no object stores on this deployment)")
	}
	var engine mediaaws.Config
	var limits media.Limits
	if rawEngine != "" {
		if engine, limits, err = mediaEngineConfig(getenv, rawEngine, store); err != nil {
			return console.MediaConfig{}, err
		}
	}

	account, err := clients.identity(ctx, store.Region)
	if err != nil {
		return console.MediaConfig{}, mediaCloudFailure("sts GetCallerIdentity", err)
	}
	if account == "" {
		return console.MediaConfig{}, fmt.Errorf("%w: sts GetCallerIdentity answered no account", errMediaCloud)
	}
	if rawEngine != "" && engine.AccountID != account {
		return console.MediaConfig{}, fmt.Errorf("CARLOS_MEDIA_ENGINE: the engine is in account %s but this console's credentials are in account %s", engine.AccountID, account)
	}
	s3Client, err := clients.newS3(ctx, store.Region, store.Endpoint)
	if err != nil {
		return console.MediaConfig{}, mediaCloudFailure("build the S3 client", err)
	}
	cfg := console.MediaConfig{
		StoreConversion: true,
		StoreBuckets:    mediaaws.NewBuckets(account, s3Client),
		StoreAccountID:  account,
	}
	if rawEngine == "" {
		return cfg, nil
	}
	cfg.MediaEngine, cfg.MediaGrants, err = clients.newEngine(ctx, engine)
	if err != nil {
		return console.MediaConfig{}, mediaCloudFailure("build the conversion engine", err)
	}
	cfg.MediaLimits = limits
	cfg.MediaRegion = engine.Region
	cfg.MediaImage = engine.Image
	return cfg, nil
}

// mediaConfig is serve's media wiring. A wrong setting stops the boot, as
// storeBackend's do. A cloud that does not answer does not: as with
// mailBackends, one feature's dependency being briefly unreachable must not
// take down every other door, so the console boots with media off, says
// so, and `carlos system media status` shows the engine as not configured.
// Rows already running must still be tracked, so the wiring is retried in
// the background (MediaRetry, run by StartMediaPass) until the cloud
// answers, and then installed as a successful boot would install it
// (branch review round 1, P2-2).
func mediaConfig(store objstore.Deployment, rec *perf.Recorder) console.MediaConfig {
	env := storeEnv{
		Backend:  store.Backend,
		Region:   store.Region,
		Prefix:   store.BucketPrefix,
		Endpoint: store.Endpoint,
	}
	wire := mediaWiring(os.Getenv, env, realMediaClients(rec))
	// Detached: serve has no context of its own this early in the boot.
	cfg, again, err := wire(context.Background())
	if again {
		log.Printf(mediaOffAtBoot, err)
		return console.MediaConfig{MediaRetry: wire}
	}
	if err != nil {
		log.Fatalf("console: %v", err)
	}
	return cfg
}

// mediaWiring is one attempt at mediaFromEnv, bounded by mediaBootTimeout:
// again is true when the cloud did not answer (errMediaCloud), so the
// attempt is worth making later; any other error is a setting.
func mediaWiring(getenv func(string) string, store storeEnv, clients mediaClients) func(context.Context) (console.MediaConfig, bool, error) {
	return func(ctx context.Context) (console.MediaConfig, bool, error) {
		ctx, cancel := context.WithTimeout(ctx, mediaBootTimeout)
		defer cancel()
		cfg, err := mediaFromEnv(ctx, getenv, store, clients)
		if errors.Is(err, errMediaCloud) {
			return console.MediaConfig{}, true, err
		}
		return cfg, false, err
	}
}
