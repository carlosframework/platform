package main

import (
	"strings"
	"testing"
)

func TestStoreRegionsFrom(t *testing.T) {
	env := func(kv ...string) func(string) string {
		m := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) string { return m[k] }
	}
	base := []string{"CARLOS_STORE_BACKEND", "aws", "CARLOS_STORE_REGION", "eu-west-1"}

	got, err := storeRegionsFrom(env(base...))
	if err != nil || got != nil {
		t.Fatalf("unset = %v, %v; want none", got, err)
	}
	got, err = storeRegionsFrom(env(append(base, "CARLOS_STORE_REGIONS", " eu-west-2, eu-west-1,,eu-west-2 ,us-east-1")...))
	if err != nil || strings.Join(got, ",") != "eu-west-2,us-east-1" {
		t.Fatalf("list = %v, %v; want eu-west-2,us-east-1 (home and repeats dropped)", got, err)
	}
	for name, e := range map[string]func(string) string{
		"no backend": env("CARLOS_STORE_REGIONS", "eu-west-2"),
		"endpoint":   env(append(base, "CARLOS_STORE_REGIONS", "eu-west-2", "CARLOS_STORE_ENDPOINT", "https://s3.example.net")...),
		"malformed":  env(append(base, "CARLOS_STORE_REGIONS", "eu-west-2,London")...),
	} {
		if _, err := storeRegionsFrom(e); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
