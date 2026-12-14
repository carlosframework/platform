package imageurl

import (
	"net/http"
	"testing"
)

func acceptHeader(lines ...string) http.Header {
	h := http.Header{}
	for _, l := range lines {
		h.Add("Accept", l)
	}
	return h
}

func TestAcceptableTable(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		lines      []string
		avif, webp bool
	}{
		{"no Accept header", nil, true, true},
		{"avif alone", []string{"image/avif"}, true, false},
		{"image wildcard", []string{"image/*"}, true, true},
		{"any wildcard", []string{"*/*"}, true, true},
		{"avif excluded, image wildcard", []string{"image/avif;q=0, image/*"}, false, true},
		{"image wildcard excluded, avif named", []string{"image/*;q=0, image/avif"}, true, false},
		{"text only", []string{"text/html"}, false, false},
		{"upper case", []string{"IMAGE/AVIF"}, true, false},
		{"q zero with three decimals", []string{"image/avif;q=0.000"}, false, false},
		{"malformed q ignores the range", []string{"image/avif;q=abc"}, false, false},
		{"malformed q exclusion does not hide the wildcard", []string{"image/avif;q=abc, image/*"}, true, true},
		{"q above one is malformed", []string{"image/avif;q=1.5, image/webp"}, false, true},
		{"q with four decimals is malformed", []string{"image/avif;q=0.0001"}, false, false},
		{"two Accept lines", []string{"text/html", "image/webp"}, false, true},
		{"other parameters ignored", []string{"image/avif;level=1;q=0.5"}, true, false},
		{"small positive q", []string{"image/avif;q=0.001"}, true, false},
		{"spaces around q", []string{"image/avif ; q = 0"}, false, false},
		{"other type wildcard does not match", []string{"text/*"}, false, false},
		{"empty Accept line", []string{""}, false, false},
		{"most specific wins over a later wildcard", []string{"*/*, image/webp;q=0"}, true, false},
	}
	for _, c := range cases {
		h := acceptHeader(c.lines...)
		if got := Acceptable(h, "image/avif"); got != c.avif {
			t.Errorf("%s: Acceptable(%q, avif) = %v, want %v", c.name, c.lines, got, c.avif)
		}
		if got := Acceptable(h, "image/webp"); got != c.webp {
			t.Errorf("%s: Acceptable(%q, webp) = %v, want %v", c.name, c.lines, got, c.webp)
		}
	}
}

// TestFormatClassForRealBrowsers is plan 1's Review Focus 1: what real
// clients send, and what a person expects them to get.
func TestFormatClassForRealBrowsers(t *testing.T) {
	t.Parallel()
	const (
		chrome = "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8"
		safari = "image/webp,image/avif,image/jxl,image/heic,image/heic-sequence,video/*;q=0.8,image/png,image/svg+xml,image/*;q=0.8,*/*;q=0.5"
		curl   = "*/*"
	)
	cases := []struct {
		name          string
		lines         []string
		withAVIF, not Class
	}{
		{"chrome", []string{chrome}, ClassAVIF, ClassWebP},
		{"safari 17", []string{safari}, ClassAVIF, ClassWebP},
		{"curl", []string{curl}, ClassAVIF, ClassWebP},
		{"no Accept (crawler)", nil, ClassAVIF, ClassWebP},
		{"webp excluded too", []string{"image/avif;q=0,image/webp"}, ClassWebP, ClassWebP},
		{"neither", []string{"image/avif;q=0,image/webp;q=0,image/jpeg"}, ClassLegacy, ClassLegacy},
	}
	for _, c := range cases {
		h := acceptHeader(c.lines...)
		if got := FormatClass(Options{W: 80}, h, true); got != c.withAVIF {
			t.Errorf("%s, engine has AVIF: class %q, want %q", c.name, got, c.withAVIF)
		}
		if got := FormatClass(Options{W: 80}, h, false); got != c.not {
			t.Errorf("%s, engine without AVIF: class %q, want %q", c.name, got, c.not)
		}
	}
}

func TestExplicitFormatIgnoresAccept(t *testing.T) {
	t.Parallel()
	h := acceptHeader("image/avif;q=0,image/webp;q=0,text/html")
	for _, f := range []string{"avif", "webp", "jpeg", "png"} {
		for _, avifOK := range []bool{true, false} {
			if got := FormatClass(Options{W: 80, F: f}, h, avifOK); got != Class(f) {
				t.Errorf("f=%s avifOK=%v: class %q, want %q", f, avifOK, got, f)
			}
		}
	}
}
