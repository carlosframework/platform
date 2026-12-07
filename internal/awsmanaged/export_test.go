package awsmanaged

import (
	"context"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/smithy-go/logging"
)

// ErrDrift and ErrAmbiguous let the contract tests name the adapters'
// two refusals without matching message text.
var (
	ErrDrift     = errDrift
	ErrAmbiguous = errAmbiguous
)

// HTTPClient is the transport a test puts under the real SDK clients.
type HTTPClient interface {
	Do(*http.Request) (*http.Response, error)
}

// NewComputeWith is NewCompute with every request sent through transport,
// static dummy credentials, no shared files and the metadata client off in
// process (as rootaws.LoadStaticConfig does), so no test can reach AWS or
// the metadata service whatever its environment.
func NewComputeWith(ctx context.Context, cfg ComputeConfig, transport HTTPClient) (*Compute, error) {
	return loadCompute(ctx, cfg, testLoadOptions(transport)...)
}

// NewStorageWith is NewStorage with the same isolation as NewComputeWith,
// applied to every S3 client and to the IAM client alike.
func NewStorageWith(ctx context.Context, cfg StorageConfig, transport HTTPClient) (*Storage, error) {
	return loadStorage(ctx, cfg, testLoadOptions(transport)...)
}

// NewComputeLogged and NewStorageLogged are the With constructors with the
// SDK's own logger (stderr by default) sent to logger, so a test sees every
// line the loaded clients could write. The adapter's client log mode is kept
// unless extra is nonzero; extra exists only for a detector control that
// proves the capture would see a logged request body.
func NewComputeLogged(ctx context.Context, cfg ComputeConfig, transport HTTPClient, logger logging.Logger, extra aws.ClientLogMode) (*Compute, error) {
	return loadCompute(ctx, cfg, testLogOptions(transport, logger, extra)...)
}

func NewStorageLogged(ctx context.Context, cfg StorageConfig, transport HTTPClient, logger logging.Logger, extra aws.ClientLogMode) (*Storage, error) {
	return loadStorage(ctx, cfg, testLogOptions(transport, logger, extra)...)
}

// LoadedLogMode is the client log mode the adapters' load path resolves for
// region, through loadRegional as every adapter client is loaded.
func LoadedLogMode(ctx context.Context, region string, transport HTTPClient) (aws.ClientLogMode, error) {
	cfg, err := loadRegional(ctx, region, testLoadOptions(transport)...)
	return cfg.ClientLogMode, err
}

func testLogOptions(transport HTTPClient, logger logging.Logger, extra aws.ClientLogMode) []func(*awsconfig.LoadOptions) error {
	opts := append(testLoadOptions(transport), awsconfig.WithLogger(logger))
	if extra != 0 {
		opts = append(opts, awsconfig.WithClientLogMode(extra))
	}
	return opts
}

func testLoadOptions(transport HTTPClient) []func(*awsconfig.LoadOptions) error {
	return []func(*awsconfig.LoadOptions) error{
		awsconfig.WithHTTPClient(transport),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("AKIDTEST", "test-secret", "")),
		awsconfig.WithSharedConfigFiles([]string{}), awsconfig.WithSharedCredentialsFiles([]string{}),
		awsconfig.WithSharedConfigProfile(""),
		func(o *awsconfig.LoadOptions) error {
			o.UseEC2IMDSRegion = nil
			o.EC2IMDSClientEnableState = imds.ClientDisabled
			o.DefaultsModeOptions.IMDSClient = imds.New(imds.Options{ClientEnableState: imds.ClientDisabled})
			return nil
		},
	}
}
