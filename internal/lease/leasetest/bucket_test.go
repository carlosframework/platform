package leasetest

import (
	"testing"

	"github.com/carlosframework/platform/internal/lease"
)

func TestVersionedBucketContract(t *testing.T) {
	RunVersionedStoreContract(t, func(t *testing.T) (lease.VersionedStore, *VersionedBucket, string, func() int) {
		m := NewVersionedBucket()
		m.AddBucket("data")
		return m, m, "data", nil
	})
}
