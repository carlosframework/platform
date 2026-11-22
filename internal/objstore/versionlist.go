package objstore

import (
	"context"
	"fmt"
	"net/url"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// VersionLister is the one S3 call ListObjectVersionsPage makes.
type VersionLister interface {
	ListObjectVersions(ctx context.Context, in *awss3.ListObjectVersionsInput, optFns ...func(*awss3.Options)) (*awss3.ListObjectVersionsOutput, error)
}

// ListObjectVersionsPage is the ONLY way the store code lists a store
// bucket's versions (store versioning spec §6.4; Paul's ruling on Astra
// round 2's P1, 2026-11-22). TestEveryStoreVersionListingUsesTheHelper fails
// on any other ListObjectVersions call in internal/objstore or
// internal/console.
//
// The invariant: a key S3 accepts never breaks a listing. S3 keys may hold
// characters an XML 1.0 document cannot carry (most control characters),
// and the SDK decodes the response as XML, so a raw listing of a bucket
// holding one fails to parse. That is not only the odd key's problem: any
// listing whose page reaches such a key fails, so an app's credential could
// plant one under an ordinary key's prefix and take that key's history out
// of reach. So every listing asks S3 for URL-encoded keys (EncodingType
// url), and every key and key marker in the answer is decoded here exactly
// once, before any caller compares or reuses it. The SDK does not decode
// them itself. Version ids are never encoded.
//
// A backend that ignores the request and answers raw keys (no EncodingType
// in the answer) is taken as raw. A key that does not decode is an error,
// never a guess.
func ListObjectVersionsPage(ctx context.Context, api VersionLister, in *awss3.ListObjectVersionsInput) (*awss3.ListObjectVersionsOutput, error) {
	req := *in
	req.EncodingType = s3types.EncodingTypeUrl
	out, err := api.ListObjectVersions(ctx, &req)
	if err != nil {
		return nil, err
	}
	if out.EncodingType != s3types.EncodingTypeUrl {
		return out, nil
	}
	dec := func(p *string) error {
		if p == nil {
			return nil
		}
		v, err := url.QueryUnescape(*p)
		if err != nil {
			return fmt.Errorf("objstore: version listing: key %q is not URL-encoded: %w", *p, err)
		}
		*p = v
		return nil
	}
	for _, p := range []*string{out.Prefix, out.KeyMarker, out.NextKeyMarker, out.Delimiter} {
		if err := dec(p); err != nil {
			return nil, err
		}
	}
	for i := range out.Versions {
		if err := dec(out.Versions[i].Key); err != nil {
			return nil, err
		}
	}
	for i := range out.DeleteMarkers {
		if err := dec(out.DeleteMarkers[i].Key); err != nil {
			return nil, err
		}
	}
	for i := range out.CommonPrefixes {
		if err := dec(out.CommonPrefixes[i].Prefix); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// xmlSafeKey reports whether key can travel in an XML 1.0 request body
// unchanged: valid UTF-8 of XML Chars, with no carriage return (an XML
// parser normalises it to a newline). DeleteObjects carries keys in its XML
// body, so a key that fails this is deleted on its own, by URL, instead.
func xmlSafeKey(key string) bool {
	if !utf8.ValidString(key) {
		return false
	}
	for _, r := range key {
		switch {
		case r == '\t' || r == '\n':
		case r < 0x20 || r == 0xFFFE || r == 0xFFFF || (r >= 0xD800 && r <= 0xDFFF):
			return false
		}
	}
	return true
}

// deleteVersionByURL deletes one version of one key with DeleteObject, whose
// key travels in the request path, for a key xmlSafeKey refuses.
func deleteVersionByURL(ctx context.Context, api s3VersionAPI, bucket string, id s3types.ObjectIdentifier) error {
	if _, err := api.DeleteObject(ctx, &awss3.DeleteObjectInput{Bucket: aws.String(bucket), Key: id.Key, VersionId: id.VersionId}); err != nil {
		if isNoSuchBucket(err) {
			return nil
		}
		return fmt.Errorf("objstore: delete %q version %s in %q: %w", aws.ToString(id.Key), aws.ToString(id.VersionId), bucket, err)
	}
	return nil
}
