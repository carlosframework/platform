package lease_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
)

func wireClient(t *testing.T, url string) *awss3.Client {
	t.Helper()
	return awss3.New(awss3.Options{
		Region: "eu-west-1", BaseEndpoint: aws.String(url), UsePathStyle: true,
		Credentials:      credentials.NewStaticCredentialsProvider("k", "s", ""),
		RetryMaxAttempts: 1,
	})
}

// wireStore is a versionedS3 whose buckets "data" and "other" are served
// by two separate servers over one model, so a wrong-region routing is a
// visible failure.
func wireStore(t *testing.T) (lease.VersionedStore, *leasetest.VersionedBucket, func() int) {
	t.Helper()
	m := leasetest.NewVersionedBucket()
	m.AddBucket("data")
	m.AddBucket("other")
	h1, n1 := leasetest.NewS3Server(m, "data", "nobucket")
	h2, n2 := leasetest.NewS3Server(m, "other")
	s1, s2 := httptest.NewServer(h1), httptest.NewServer(h2)
	t.Cleanup(s1.Close)
	t.Cleanup(s2.Close)
	// "nobucket" is bound but absent from the model: the server answers
	// NoSuchBucket, for the missing-bucket contract case.
	st := lease.NewVersionedS3WithClients(map[string]*awss3.Client{
		"data": wireClient(t, s1.URL), "other": wireClient(t, s2.URL),
		"nobucket": wireClient(t, s1.URL),
	})
	return st, m, func() int { return n1() + n2() }
}

func TestVersionedS3Contract(t *testing.T) {
	leasetest.RunVersionedStoreContract(t, func(t *testing.T) (lease.VersionedStore, *leasetest.VersionedBucket, string, func() int) {
		st, m, served := wireStore(t)
		return st, m, "data", served
	})
}

// Each bucket reaches only its own endpoint: a client bound to the wrong
// endpoint gets 301 and the operation fails.
func TestVersionedS3RoutesEachBucketToItsEndpoint(t *testing.T) {
	ctx := context.Background()
	st, m, _ := wireStore(t)
	for _, b := range []string{"data", "other"} {
		v := m.Put(b, "k", []byte(b))
		if vs, err := st.ListVersions(ctx, b, ""); err != nil || len(vs) != 1 {
			t.Fatalf("list %s = %v, %v", b, vs, err)
		}
		if err := st.DeleteVersion(ctx, b, "k", v); err != nil {
			t.Fatalf("delete %s = %v", b, err)
		}
	}
	m2 := leasetest.NewVersionedBucket()
	m2.AddBucket("data")
	h, _ := leasetest.NewS3Server(m2, "other")
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	wrong := lease.NewVersionedS3WithClients(map[string]*awss3.Client{"data": wireClient(t, srv.URL)})
	if _, err := wrong.ListVersions(ctx, "data", ""); err == nil {
		t.Fatal("a wrong-region endpoint answered")
	}
}

func TestVersionedS3RefusesUnboundBucket(t *testing.T) {
	st, _, _ := wireStore(t)
	if _, err := st.ListVersions(context.Background(), "unbound", ""); err == nil {
		t.Fatal("listing an unbound bucket did not fail")
	}
}

func TestVersionedS3CopyEscapesLikeAWS(t *testing.T) {
	st, m, _ := wireStore(t)
	key := "src/a b+c%?d"
	v1 := m.Put("data", key, []byte("old"))
	m.Put("data", key, []byte("new"))
	if _, _, err := st.CopyVersion(context.Background(), "data", key, v1, "other", "dst/k", true); err != nil {
		t.Fatal(err)
	}
	if cur, ok := m.Current("other", "dst/k"); !ok || string(cur) != "old" {
		t.Fatalf("copied %q, want the pinned old version", cur)
	}
}
