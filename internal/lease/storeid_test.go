package lease

import (
	"context"
	"testing"
)

func TestStoreIDAgreesOnTheSameStorage(t *testing.T) {
	type box struct{ endpoint, chain, bucket, prefix, region string }
	base := box{bucket: "b", prefix: "hib", region: "eu-west-1"}
	compat := box{endpoint: "https://s3.example.com", bucket: "b", prefix: "hib", region: "nbg1"}
	for _, tc := range []struct {
		name string
		a, b box
		same bool
	}{
		{"AWS, one box leaves the region to the chain", base, box{chain: "eu-west-1", bucket: "b", prefix: "hib"}, true},
		{"AWS, one box has no region anywhere", base, box{bucket: "b", prefix: "hib"}, true},
		{"AWS, a prefix written with slashes", base, box{bucket: "b", prefix: "/hib/", region: "eu-west-1"}, true},
		{"AWS, a prefix with a doubled slash", box{bucket: "b", prefix: "hib/data"}, box{bucket: "b", prefix: "hib//data/"}, true},
		{"AWS, no prefix written as a dot", box{bucket: "b"}, box{bucket: "b", prefix: "."}, true},
		{"AWS, another bucket", base, box{bucket: "c", prefix: "hib", region: "eu-west-1"}, false},
		{"AWS, another prefix", base, box{bucket: "b", prefix: "other", region: "eu-west-1"}, false},
		{"AWS, another partition", base, box{bucket: "b", prefix: "hib", region: "cn-north-1"}, false},
		{"AWS and a compatible store", base, box{endpoint: "https://s3.example.com", bucket: "b", prefix: "hib", region: "eu-west-1"}, false},
		{"compatible, the region from the chain", compat, box{endpoint: "https://s3.example.com/", chain: "nbg1", bucket: "b", prefix: "hib"}, true},
		{"compatible, the host in capitals and the default port", compat, box{endpoint: "HTTPS://S3.Example.com:443", bucket: "b", prefix: "hib", region: "nbg1"}, true},
		{"compatible, another port", compat, box{endpoint: "https://s3.example.com:9000", bucket: "b", prefix: "hib", region: "nbg1"}, false},
		{"compatible, http on port 443", compat, box{endpoint: "http://s3.example.com:443", bucket: "b", prefix: "hib", region: "nbg1"}, false},
		{"compatible, another path", compat, box{endpoint: "https://s3.example.com/Two", bucket: "b", prefix: "hib", region: "nbg1"}, false},
		{"compatible, no region on either", box{endpoint: "https://s3.example.com", bucket: "b"}, box{endpoint: "https://s3.example.com", bucket: "b"}, true},
		{"compatible, signing for different regions", compat, box{endpoint: "https://s3.example.com", chain: "fsn1", bucket: "b", prefix: "hib"}, false},
		{"another endpoint", compat, box{endpoint: "https://s3.example.net", bucket: "b", prefix: "hib", region: "nbg1"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := func(b box) string {
				t.Helper()
				t.Setenv("CARLOS_S3_ENDPOINT", b.endpoint)
				t.Setenv("AWS_REGION", b.chain)
				t.Setenv("AWS_DEFAULT_REGION", "")
				t.Setenv("AWS_CONFIG_FILE", t.TempDir()+"/none")
				t.Setenv("AWS_SHARED_CREDENTIALS_FILE", t.TempDir()+"/none")
				got, err := StoreID(context.Background(), b.bucket, b.prefix, b.region)
				if err != nil || got == "" {
					t.Fatalf("StoreID(%+v) = %q, %v", b, got, err)
				}
				return got
			}
			if a, b := id(tc.a), id(tc.b); (a == b) != tc.same {
				t.Fatalf("%+v is %s and %+v is %s; want the same: %v", tc.a, a, tc.b, b, tc.same)
			}
		})
	}
	if id, err := StoreID(context.Background(), "", "hib", "eu-west-1"); err == nil {
		t.Fatalf("no bucket has id %q", id)
	}
}
