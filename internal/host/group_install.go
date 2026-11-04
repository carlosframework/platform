package host

import (
	"context"
	"crypto/ed25519"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootaws"
	"github.com/carlosframework/platform/internal/s3compat"
	"os"
)

func openGroupInstallStore(ctx context.Context) (release.Store, ed25519.PublicKey, error) {
	cfg, err := rootaws.LoadDefaultConfig(ctx, awsconfig.WithRegion(os.Getenv("AWS_REGION")), awsconfig.WithRetryMaxAttempts(1))
	if err != nil {
		return nil, nil, err
	}
	pub, err := release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		return nil, nil, err
	}
	client := s3.NewFromConfig(cfg, s3compat.Options(), func(o *s3.Options) { o.RetryMaxAttempts = 1 })
	store := &release.S3Store{Client: client, Bucket: os.Getenv("CARLOS_DEPLOYMENT_BUCKET")}
	store.EnableChangeIndex()
	return store, pub, nil
}
