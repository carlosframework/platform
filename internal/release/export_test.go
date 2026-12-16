package release

import "context"

// PutRaw and DeleteRaw expose S3Store's unhooked writes (no change-index
// bump) to the external test package, which holds the S3 contract body so
// it can run against internal/s3fake without an import cycle. They exist
// only in test builds.
func PutRaw(s *S3Store, ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	return s.putRaw(ctx, key, body, ifMatch)
}

func DeleteRaw(s *S3Store, ctx context.Context, key string) error {
	return s.deleteRaw(ctx, key)
}

// ContentHashedReads exposes how many reads getLimited hashed.
func ContentHashedReads() int64 { return contentHashedReads.Load() }
