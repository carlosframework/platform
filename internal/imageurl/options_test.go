package imageurl

import (
	"net/http/httptest"
	"testing"
)

// validSig is a signature of the right shape: 8 lowercase base32 characters,
// a dot, 22 base64url characters. Its meaning is Task 2's.
const validSig = "abcdefgh.AAAAAAAAAAAAAAAAAAAAAA"

var acceptedOptions = []string{
	"w=80",
	"h=80",
	"w=80,h=80",
	"w=80,h=80,fit=cover",
	"w=4096,q=100,f=png",
	"w=1,h=1,fit=cover,q=1,f=avif,s=" + validSig,
	"w=80,f=webp",
	"w=80,f=jpeg",
	"w=80,s=" + validSig,
}

func TestParseOptionsTable(t *testing.T) {
	t.Parallel()
	want := map[string]Options{
		"w=80":                {W: 80},
		"h=80":                {H: 80},
		"w=80,h=80":           {W: 80, H: 80},
		"w=80,h=80,fit=cover": {W: 80, H: 80, Fit: "cover"},
		"w=4096,q=100,f=png":  {W: 4096, Q: 100, F: "png"},
		"w=1,h=1,fit=cover,q=1,f=avif,s=" + validSig: {W: 1, H: 1, Fit: "cover", Q: 1, F: "avif", Sig: validSig},
	}
	for seg, w := range want {
		got, err := ParseOptions(seg)
		if err != nil {
			t.Errorf("ParseOptions(%q): %v, want accepted", seg, err)
			continue
		}
		if got != w {
			t.Errorf("ParseOptions(%q) = %+v, want %+v", seg, got, w)
		}
	}
	for _, seg := range acceptedOptions {
		if _, err := ParseOptions(seg); err != nil {
			t.Errorf("ParseOptions(%q): %v, want accepted", seg, err)
		}
	}
	refused := []string{
		"",
		"fit=cover",
		"w=80,fit=cover",
		"h=80,fit=cover",
		"w=80,fit=inside",
		"w=80,f=auto",
		"h=80,w=80",
		"w=80,w=80",
		"w=080",
		"w=0",
		"w=4097",
		"q=0",
		"q=101",
		"w=80,x=1",
		"w=80,",
		",w=80",
		"w=+80",
		"w=8 0",
		"W=80",
		"w=80,f=gif",
		"w=80,s=",
		"w=80,s=x,q=5",
		// Beyond the brief's list: other non-canonical spellings.
		"w=80,q=0",
		"w=80,q=050",
		"w=-1",
		"w=99999999999999999999",
		"w",
		"w=",
		"=80",
		"w==80",
		"w=80,,h=80",
		"q=80",
		"f=png",
		"w=80,fit=cover,h=80",
		"w=80,s=" + validSig + ",q=5",
		"w=80,s=" + validSig + ",s=" + validSig,
		"w=80,s=ABCDEFGH.AAAAAAAAAAAAAAAAAAAAAA", // kid not lowercase base32
		"w=80,s=abcdefg1.AAAAAAAAAAAAAAAAAAAAAA", // 1 is not base32
		"w=80,s=abcdefg.AAAAAAAAAAAAAAAAAAAAAA",  // kid too short
		"w=80,s=abcdefgh.AAAAAAAAAAAAAAAAAAAAA",  // mac too short
		"w=80,s=abcdefgh.AAAAAAAAAAAAAAAAAAAAAAA", // mac too long
		"w=80,s=abcdefgh.AAAAAAAAAAAAAAAAAAAAA=",  // padding
		"w=80,s=abcdefgh.AAAAAAAAAAAAAAAAAAAAA+",  // std alphabet
		"w=80,s=abcdefgh.AAAAAAAAAAAAAAAAAAAAAB",  // non-zero trailing bits
		"w=80,s=abcdefghAAAAAAAAAAAAAAAAAAAAAAA",  // no dot
		"w=80,s=" + validSig + "=",
	}
	for _, seg := range refused {
		if o, err := ParseOptions(seg); err == nil {
			t.Errorf("ParseOptions(%q) = %+v, want refused", seg, o)
		}
	}
}

func TestCanonicalRoundTrips(t *testing.T) {
	t.Parallel()
	for _, seg := range acceptedOptions {
		o, err := ParseOptions(seg)
		if err != nil {
			t.Fatalf("ParseOptions(%q): %v", seg, err)
		}
		if got := o.Canonical(); got != seg {
			t.Errorf("ParseOptions(%q).Canonical() = %q", seg, got)
		}
		again, err := ParseOptions(o.Canonical())
		if err != nil || again != o {
			t.Errorf("ParseOptions(Canonical(%q)) = %+v, %v; want %+v", seg, again, err, o)
		}
	}
}

func TestWithoutSigDropsOnlyS(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"w=1,h=1,fit=cover,q=1,f=avif,s=" + validSig: "w=1,h=1,fit=cover,q=1,f=avif",
		"w=80,s=" + validSig:                         "w=80",
		"w=80,h=80,fit=cover":                        "w=80,h=80,fit=cover",
		"w=4096,q=100,f=png":                         "w=4096,q=100,f=png",
	}
	for seg, want := range cases {
		o, err := ParseOptions(seg)
		if err != nil {
			t.Fatalf("ParseOptions(%q): %v", seg, err)
		}
		if got := o.WithoutSig(); got != want {
			t.Errorf("ParseOptions(%q).WithoutSig() = %q, want %q", seg, got, want)
		}
		if o.Sig == "" && o.WithoutSig() != o.Canonical() {
			t.Errorf("%q: WithoutSig %q != Canonical %q with no s", seg, o.WithoutSig(), o.Canonical())
		}
	}
}

func TestSplitURL(t *testing.T) {
	t.Parallel()
	ok := []struct{ target, opts, source string }{
		{"/.carlos/img/w=80/media/a.jpg", "w=80", "/media/a.jpg"},
		{"/.carlos/img/w=80,h=80,fit=cover/media/3f9c2a?mime=image/jpeg", "w=80,h=80,fit=cover", "/media/3f9c2a"},
		{"/.carlos/img/w=80/", "w=80", "/"},
	}
	for _, c := range ok {
		r := httptest.NewRequest("GET", c.target, nil)
		opts, source, good := SplitURL(r.URL)
		if !good || opts != c.opts || source != c.source {
			t.Errorf("SplitURL(%q) = %q, %q, %v; want %q, %q, true", c.target, opts, source, good, c.opts, c.source)
		}
	}
	notOK := []string{
		"/.carlos/img/w=80",
		"/.carlos/img//media/a",
		"/.carlos/img/w=80/media/%61.jpg",
		"/.carlos/img/w%3D80/media/a.jpg",
		"/.carlos/img/",
		"/.carlos/img",
		"/.carlos/imgw=80/media/a.jpg",
		"/media/a.jpg",
		"/.carlos/IMG/w=80/media/a.jpg",
		"/x/.carlos/img/w=80/media/a.jpg",
	}
	for _, target := range notOK {
		r := httptest.NewRequest("GET", target, nil)
		if opts, source, good := SplitURL(r.URL); good {
			t.Errorf("SplitURL(%q) = %q, %q, true; want not ok", target, opts, source)
		}
	}
	if _, _, good := SplitURL(nil); good {
		t.Error("SplitURL(nil) ok, want not ok")
	}
}

func TestCanonicalSource(t *testing.T) {
	t.Parallel()
	yes := []string{"/media/a.jpg", "/media/", "/media/a/b.png", "/a"}
	for _, p := range yes {
		if !CanonicalSource(p) {
			t.Errorf("CanonicalSource(%q) = false, want true", p)
		}
	}
	no := []string{
		"//media/a",
		"/media/./a",
		"/media/../a",
		"/media/%61",
		"",
		"/",
		"media/a.jpg",
		"/media//a",
		"/media/a/.",
		"/media/a/..",
		"/media/%",
	}
	for _, p := range no {
		if CanonicalSource(p) {
			t.Errorf("CanonicalSource(%q) = true, want false", p)
		}
	}
}

func TestUnsignedAllowedTable(t *testing.T) {
	t.Parallel()
	sizes := []int{48, 80}
	cases := []struct {
		seg  string
		want bool
	}{
		{"w=80", true},
		{"h=80", true},
		{"w=80,h=80", true},
		{"w=80,h=80,fit=cover", true},
		{"w=48", true},
		{"h=48", true},
		{"w=48,h=48,fit=cover", true},
		{"w=80,h=48", false},
		{"w=48,h=80", false},
		{"w=81", false},
		{"h=81", false},
		{"w=81,h=81", false},
		{"w=80,q=50", false},
		{"w=80,f=webp", false},
		{"w=80,f=avif", false},
		{"h=80,q=50", false},
	}
	for _, c := range cases {
		o, err := ParseOptions(c.seg)
		if err != nil {
			t.Fatalf("ParseOptions(%q): %v", c.seg, err)
		}
		if got := UnsignedAllowed(o, sizes); got != c.want {
			t.Errorf("UnsignedAllowed(%q, %v) = %v, want %v", c.seg, sizes, got, c.want)
		}
		if UnsignedAllowed(o, nil) {
			t.Errorf("UnsignedAllowed(%q, nil) = true, want false", c.seg)
		}
		if UnsignedAllowed(o, []int{}) {
			t.Errorf("UnsignedAllowed(%q, []) = true, want false", c.seg)
		}
	}
	if UnsignedAllowed(Options{}, sizes) {
		t.Error("UnsignedAllowed(no w or h) = true, want false")
	}
}
