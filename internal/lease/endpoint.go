package lease

// CARLOS_S3_ENDPOINT support for the hibernation lease.
//
// release.NewS3Store has honoured CARLOS_S3_ENDPOINT since the first
// S3-compatible deployment; this package did not, and every S3 client it
// builds dialled real AWS regardless. That gap is not cosmetic: an activator
// route is minted with Hibernate:true, the activator only arms when
// CARLOS_HIBERNATE_BUCKET is set, and arming means acquiring the lease here.
// On a non-AWS store (Hetzner Object Storage, R2, MinIO) the acquire could
// never succeed, so the activator stayed nil and an exec-backed route with
// nothing to spawn it 502'd forever — which took `carlos instances create`,
// the whole console-driven provisioning path, down with it. The same clients
// back the agent's status-publisher election (internal/host/agent.go), so the
// override has to reach all three construction sites, not just the one.

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	lss3 "github.com/benbjohnson/litestream/s3"
)

// s3Endpoint reports the CARLOS_S3_ENDPOINT override, or "" for stock AWS.
// Read per call rather than cached at init so a test (and a process that
// re-execs its config) sees the value it just set.
func s3Endpoint() string {
	return strings.TrimSpace(os.Getenv("CARLOS_S3_ENDPOINT"))
}

// effectiveRegion resolves the region every client in this package signs for.
// With no override it stays exactly what the caller passed — empty means "let
// the AWS default chain decide", the flagship's behaviour, untouched. Under an
// override an empty region has no chain to fall back to for the leaser (its
// client is handed over ready-made, so nothing downstream can fill it in
// later), and an unsigned-for-any-region client fails every request. Falling
// back to the same constant litestream's replica client picks for non-AWS
// stores keeps the two halves of one lease — lock.json and the LTX files it
// guards, beside it under the same prefix — signing identically by
// construction.
func effectiveRegion(region string) string {
	if region == "" && s3Endpoint() != "" {
		return lss3.DefaultRegion
	}
	return region
}

// newLeaserClient builds the S3 client the litestream leaser writes lock.json
// with. Unlike the replica client, which builds its own from its Endpoint
// field, the leaser takes a ready-made client (lss3.Leaser.SetClient) — so the
// override has to be applied right here or the lock lands on AWS while the
// data it guards lands on the compatible store.
//
// An endpoint implies path-style addressing and when-required checksums, for
// the reason release.NewS3Store gives: default-on flexible checksums wrap
// bodies in aws-chunked framing that some compatibles reject. Both are applied
// ONLY under an override, matching what litestream's own replica client does
// (replica_client.go Init: the checksum knobs are gated on Endpoint != ""), so
// the pure-AWS path stays byte-identical to before this file existed.
func newLeaserClient(ctx context.Context, region string) (*awss3.Client, error) {
	var opts []func(*awsconfig.LoadOptions) error
	if region != "" {
		opts = append(opts, awsconfig.WithRegion(region))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("load aws config: %w", err)
	}
	return awss3.NewFromConfig(cfg, func(o *awss3.Options) {
		if ep := s3Endpoint(); ep != "" {
			o.BaseEndpoint = &ep
			o.UsePathStyle = true
			o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
			o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
		}
	}), nil
}

// newReplicaClient builds litestream's replica client for the LTX files at
// s3://bucket/prefix. litestream reads its OWN env var (LITESTREAM_S3_ENDPOINT)
// only on the URL-parsing path, which this package never takes — it sets the
// fields directly — so the override is applied here too. Endpoint/ForcePathStyle
// is all it takes: litestream's Init derives the rest (the checksum knobs and
// the non-AWS default region) from a non-empty Endpoint on its own, and the
// signed-payload and content-MD5 defaults NewReplicaClient already ships are
// the ones every compatible in litestream's provider table wants.
func newReplicaClient(bucket, prefix, region string) *lss3.ReplicaClient {
	c := lss3.NewReplicaClient()
	c.Bucket = bucket
	c.Path = prefix
	c.Region = region
	if ep := s3Endpoint(); ep != "" {
		c.Endpoint = ep
		c.ForcePathStyle = true
	}
	return c
}
