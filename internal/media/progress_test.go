package media

import (
	"strings"
	"testing"
)

func TestParseProgress(t *testing.T) {
	for in, want := range map[string]int{`{"percent":0}`: 0, `{"percent":42}`: 42, " {\"percent\":99}\n": 99} {
		if p, err := ParseProgress([]byte(in)); err != nil || p.Percent != want {
			t.Errorf("%q: %d, %v; want %d", in, p.Percent, err, want)
		}
	}
	for _, in := range []string{"", "null", "42", `{"percent":100}`, `{"percent":-1}`, `{"percent":4.5}`, `{"percent":"4"}`,
		`{"percent":4,"note":"x"}`, `{"percent":4}{}`, `{"percent":4}` + strings.Repeat(" ", MaxProgressBytes)} {
		if p, err := ParseProgress([]byte(in)); err == nil {
			t.Errorf("%q: accepted as %d", in, p.Percent)
		}
	}
}

// TestProgressTransfer: the progress object's URL is its key's, beside the
// result's, whatever the bucket's addressing style.
func TestProgressTransfer(t *testing.T) {
	const execution = "0123456789abcdef0123456789abcdef"
	for _, base := range []string{"https://bucket.s3.test/", "https://s3.test/a.bucket/"} {
		tr := Transfers{Shared: "s=1", Result: Transfer{URL: base + ResultKey(execution)}}
		if got, want := tr.URL(tr.ProgressTransfer("q=2")), base+ProgressKey(execution)+"?q=2&s=1"; got != want {
			t.Errorf("URL = %q, want %q", got, want)
		}
	}
}
