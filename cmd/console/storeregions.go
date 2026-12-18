package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/objstore"
)

// storeRegionsFrom reads CARLOS_STORE_REGIONS: the regions, besides
// CARLOS_STORE_REGION, this console may make store buckets in
// (objstore/region.go). Comma-separated cloud region codes; unset or empty
// is none, which is every deployment before regional stores. The deployment's
// own region may be listed too and is simply the default.
//
// Every refusal is fatal at boot, for the reason storeBackend gives for its
// coordinates: a region is where a tenant's data is created, and a console
// that booted ignoring a malformed or meaningless list would answer a grant
// for that region with a refusal nobody can explain, or worse with a bucket
// somewhere else.
func storeRegionsFrom(getenv func(string) string) ([]string, error) {
	raw := strings.TrimSpace(getenv("CARLOS_STORE_REGIONS"))
	if raw == "" {
		return nil, nil
	}
	if strings.TrimSpace(getenv("CARLOS_STORE_BACKEND")) == "" {
		return nil, errors.New("CARLOS_STORE_REGIONS is set: also set CARLOS_STORE_BACKEND (there are no object stores on this deployment to place)")
	}
	// One S3-compatible endpoint is one place, whatever region name a
	// request carries: a store "in" another region there would be delivered
	// a region its data is not in.
	if strings.TrimSpace(getenv("CARLOS_STORE_ENDPOINT")) != "" {
		return nil, errors.New("CARLOS_STORE_REGIONS is set with CARLOS_STORE_ENDPOINT: an S3-compatible endpoint is one place, so its stores cannot be in other regions. Unset one of them")
	}
	home := strings.TrimSpace(getenv("CARLOS_STORE_REGION"))
	var out []string
	for _, r := range strings.Split(raw, ",") {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if !objstore.ValidRegion(r) {
			return nil, fmt.Errorf("CARLOS_STORE_REGIONS names %q, which is not a region code (e.g. eu-west-2)", r)
		}
		if r == home || slices.Contains(out, r) {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}
