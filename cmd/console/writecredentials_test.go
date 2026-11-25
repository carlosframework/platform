package main

import (
	"strings"
	"testing"
)

func TestStoreWriteCredentialsOn(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		on   bool
		err  string
	}{
		{"unset", map[string]string{}, false, ""},
		{"zero", map[string]string{"CARLOS_STORE_WRITE_CREDENTIALS": "0"}, false, ""},
		{"on", map[string]string{"CARLOS_STORE_WRITE_CREDENTIALS": "1", "CARLOS_STORE_BACKEND": "aws"}, true, ""},
		{"typo", map[string]string{"CARLOS_STORE_WRITE_CREDENTIALS": "yes", "CARLOS_STORE_BACKEND": "aws"}, false, "not a value this build knows"},
		{"no backend", map[string]string{"CARLOS_STORE_WRITE_CREDENTIALS": "1"}, false, "CARLOS_STORE_BACKEND"},
		{"endpoint", map[string]string{"CARLOS_STORE_WRITE_CREDENTIALS": "1", "CARLOS_STORE_BACKEND": "aws", "CARLOS_STORE_ENDPOINT": "https://s3.example.com"}, false, "need AWS S3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			on, err := storeWriteCredentialsOn(func(k string) string { return tc.env[k] })
			if on != tc.on {
				t.Fatalf("on = %v, want %v", on, tc.on)
			}
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Fatalf("err = %v, want one naming %q", err, tc.err)
			}
		})
	}
}
