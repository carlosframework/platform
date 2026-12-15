package lease

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"path"
	"strings"
)

// StoreID names the storage at s3://bucket/prefix as this process reaches
// it, without saying what it is. Two boxes with the same id read and write
// the same objects; the console compares the ids before it takes one box's
// word for a copy another box would have to restore (#1969).
//
// It is made of what decides where a request lands, so that boxes that only
// spell their settings differently agree:
//
//   - on AWS, the bucket and prefix, and the partition. A bucket name is
//     unique in its partition, so the region adds nothing, and a box that
//     names it agrees with one that leaves it to the default chain. With no
//     region anywhere requests go to the standard partition;
//   - on a compatible store (CARLOS_S3_ENDPOINT), also the endpoint and the
//     region this package signs for, resolved as every client here resolves
//     it. Bucket names are only unique within such a store, and one that
//     checks the region may tell two apart: boxes that really sign for
//     different regions do not agree.
//
// An error means the region could not be resolved: no id.
func StoreID(ctx context.Context, bucket, prefix, region string) (string, error) {
	if bucket == "" {
		return "", errors.New("no bucket")
	}
	region, err := resolveRegion(ctx, region)
	if err != nil {
		return "", err
	}
	where := awsPartition(region)
	if ep := s3Endpoint(); ep != "" {
		where = sameEndpoint(ep) + "\x00" + region
	}
	// The keys are path.Join(prefix, host).
	if prefix = strings.Trim(path.Clean(prefix), "/"); prefix == "." {
		prefix = ""
	}
	sum := sha256.Sum256([]byte(where + "\x00" + bucket + "\x00" + prefix))
	return hex.EncodeToString(sum[:8]), nil
}

// sameEndpoint is ep in one spelling: the scheme and host in lower case,
// without the scheme's own port or a closing slash. One that is not a URL
// stands as it is written.
func sameEndpoint(ep string) string {
	ep = strings.TrimRight(ep, "/")
	u, err := url.Parse(ep)
	if err != nil || u.Host == "" {
		return ep
	}
	u.Host = strings.ToLower(u.Host)
	if p := u.Port(); p == "443" && u.Scheme == "https" || p == "80" && u.Scheme == "http" {
		u.Host = strings.TrimSuffix(u.Host, ":"+p)
	}
	return u.String()
}

// awsPartition is the AWS partition region is in. An isolated region stands
// for itself, so it never agrees with a partition it is not known to be in.
func awsPartition(region string) string {
	switch {
	case strings.HasPrefix(region, "cn-"):
		return "aws-cn"
	case strings.HasPrefix(region, "us-gov-"):
		return "aws-us-gov"
	case strings.Contains(region, "-iso"), strings.HasPrefix(region, "eusc-"):
		return region
	}
	return "aws"
}
