package lease

import awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

// NewVersionedS3WithClients is the test-only constructor: tests bind
// buckets to clients pointed at leasetest.NewS3Server.
func NewVersionedS3WithClients(clients map[string]*awss3.Client) VersionedStore {
	return &versionedS3{clients: clients}
}
