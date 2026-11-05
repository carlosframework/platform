package main

import (
	"context"
	"errors"
	"testing"

	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/perf"
	"github.com/carlosframework/platform/internal/release"
)

func TestBuildHADataStores(t *testing.T) {
	for _, mode := range []string{"remote", "home", "failure", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			ieScope, usScope := "", `,"ha_pools":["ha"]`
			if mode == "home" {
				ieScope, usScope = usScope, ""
			}
			cfg := console.Config{HomeRegion: "ie", HARegions: []string{"ie", "us"}, HACapacityConfig: `{"v":1,"regions":{"ie":{"aws_region":"eu-west-1","data_bucket":"ie-data","data_bucket_region":"eu-west-1"` + ieScope + `},"us":{"aws_region":"us-east-1","data_bucket":"us-data","data_bucket_region":"us-east-2"` + usScope + `}},"fixed_boxes":{}}`}
			if mode == "invalid" {
				cfg.HACapacityConfig = "invalid"
			}
			calls := 0
			stores := buildHADataStores(context.Background(), cfg, new(perf.Recorder), func(_ context.Context, bucket, region string) (*release.S3Store, error) {
				calls++
				wantBucket, wantRegion := "us-data", "us-east-2"
				if mode == "home" {
					wantBucket, wantRegion = "ie-data", "eu-west-1"
				}
				if bucket != wantBucket || region != wantRegion {
					t.Fatalf("opened %s %s", bucket, region)
				}
				if mode == "failure" {
					return nil, errors.New("unavailable")
				}
				return &release.S3Store{Bucket: bucket, Client: awss3.New(awss3.Options{Region: region})}, nil
			})
			if mode == "invalid" {
				if calls != 0 || len(stores) != 0 {
					t.Fatal("invalid config opened stores")
				}
				return
			}
			if calls != 1 {
				t.Fatalf("opens=%d", calls)
			}
			if mode == "failure" {
				if len(stores) != 0 {
					t.Fatal("failed store retained")
				}
				return
			}
			code, other := "us", "ie"
			if mode == "home" {
				code, other = other, code
			}
			if len(stores) != 1 || stores[code] == nil || stores[other] != nil {
				t.Fatalf("stores=%v", stores)
			}
			if _, ok := stores[code].(release.PageLister); !ok {
				t.Fatal("wrapper lost bounded listing")
			}
		})
	}
}
