package main

import "testing"

func TestPDFEngineWiring(t *testing.T) {
	for _, tc := range []struct {
		value, want string
		invalid     bool
	}{
		{"", "", false}, {"  ", "", false}, {" http://127.0.0.1:3000 ", "http://127.0.0.1:3000", false},
		{"https://example.com", "", true}, {"http:///missing", "", true}, {"127.0.0.1:3000", "", true}, {"http://:3000", "", true},
	} {
		t.Run(tc.value, func(t *testing.T) {
			got, err := pdfEngine(func(key string) string {
				if key != "CARLOS_PDF_ADDR" {
					t.Fatalf("unexpected env key %q", key)
				}
				return tc.value
			})
			if (err != nil) != tc.invalid || got != tc.want {
				t.Fatalf("pdfEngine(%q) = %q, %v", tc.value, got, err)
			}
		})
	}
}
