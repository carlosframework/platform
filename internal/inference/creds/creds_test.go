package creds

import (
	"errors"
	"regexp"
	"strings"
	"testing"
)

var (
	appKeyShape    = regexp.MustCompile(`^cik1\.[a-z]{3,16}\.[a-z][a-z0-9-]{0,31}\.[0-9a-f]{16}\.[A-Za-z0-9_-]{43}$`)
	taskTokenShape = regexp.MustCompile(`^cit1\.[0-9a-f]{16}\.[A-Za-z0-9_-]{43}$`)
)

const (
	goodGen    = "0123456789abcdef"
	goodSecret = "abcdefghijABCDEFGHIJ0123456789_-abcdefghij" + "k" // 43 chars
)

func TestAppKeyRoundTrip(t *testing.T) {
	token, k, hash, err := NewAppKey("shop", "web-1")
	if err != nil {
		t.Fatalf("NewAppKey: %v", err)
	}
	if k.Account != "shop" || k.App != "web-1" {
		t.Fatalf("minted key = %+v", k)
	}
	got, err := ParseAppKey(token)
	if err != nil {
		t.Fatalf("ParseAppKey(%q): %v", token, err)
	}
	if got != k {
		t.Fatalf("parsed %+v, minted %+v", got, k)
	}
	if hash != Hash(k.Secret) {
		t.Fatalf("hash %q is not Hash(secret) %q", hash, Hash(k.Secret))
	}
	if !Equal(hash, got.Secret) {
		t.Fatal("Equal(hash, parsed secret) = false")
	}
}

func TestAppKeyShape(t *testing.T) {
	for i := 0; i < 50; i++ {
		token, k, _, err := NewAppKey("abc", "a")
		if err != nil {
			t.Fatalf("NewAppKey: %v", err)
		}
		if !appKeyShape.MatchString(token) {
			t.Fatalf("token %q does not match the cik1 shape", token)
		}
		if len(k.Generation) != 16 || len(k.Secret) != 43 {
			t.Fatalf("generation %q / secret %q have the wrong length", k.Generation, k.Secret)
		}
	}
}

func TestParseAppKeyRefuses(t *testing.T) {
	good := "cik1.shop.web." + goodGen + "." + goodSecret
	if _, err := ParseAppKey(good); err != nil {
		t.Fatalf("control token refused: %v", err)
	}
	cases := map[string]string{
		"empty":              "",
		"wrong scheme":       "cik2.shop.web." + goodGen + "." + goodSecret,
		"doorkey scheme":     "cdk1.shop.web." + goodGen + "." + goodSecret,
		"task token":         "cit1." + goodGen + "." + goodSecret,
		"four parts":         "cik1.shop." + goodGen + "." + goodSecret,
		"six parts":          "cik1.shop.web.extra." + goodGen + "." + goodSecret,
		"six parts trailing": good + ".x",
		"upper-case scheme":  "CIK1.shop.web." + goodGen + "." + goodSecret,
		"upper-case account": "cik1.Shop.web." + goodGen + "." + goodSecret,
		"upper-case app":     "cik1.shop.Web." + goodGen + "." + goodSecret,
		"upper-case gen":     "cik1.shop.web." + strings.ToUpper(goodGen) + "." + goodSecret,
		"bad account":        "cik1.sh.web." + goodGen + "." + goodSecret,
		"bad app":            "cik1.shop.1web." + goodGen + "." + goodSecret,
		"15-hex generation":  "cik1.shop.web." + goodGen[:15] + "." + goodSecret,
		"17-hex generation":  "cik1.shop.web." + goodGen + "0." + goodSecret,
		"42-char secret":     "cik1.shop.web." + goodGen + "." + goodSecret[:42],
		"44-char secret":     "cik1.shop.web." + goodGen + "." + goodSecret + "A",
		"secret bad char":    "cik1.shop.web." + goodGen + "." + goodSecret[:42] + "+",
		"trailing newline":   good + "\n",
		"leading space":      " " + good,
		"empty part":         "cik1.shop..web." + goodGen,
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			k, err := ParseAppKey(token)
			if !errors.Is(err, ErrMalformed) {
				t.Fatalf("ParseAppKey(%q) = %+v, %v; want ErrMalformed", token, k, err)
			}
			if k != (AppKey{}) {
				t.Fatalf("refused token still returned %+v", k)
			}
		})
	}
}

func TestTaskTokenRoundTrip(t *testing.T) {
	grant, err := NewGrantID()
	if err != nil {
		t.Fatalf("NewGrantID: %v", err)
	}
	token, hash, err := NewTaskToken(grant)
	if err != nil {
		t.Fatalf("NewTaskToken: %v", err)
	}
	if !taskTokenShape.MatchString(token) {
		t.Fatalf("token %q does not match the cit1 shape", token)
	}
	got, err := ParseTaskToken(token)
	if err != nil {
		t.Fatalf("ParseTaskToken(%q): %v", token, err)
	}
	if got.Grant != grant {
		t.Fatalf("grant %q, want %q", got.Grant, grant)
	}
	if hash != Hash(got.Secret) || !Equal(hash, got.Secret) {
		t.Fatal("hash does not match the parsed secret")
	}
}

func TestParseTaskTokenRefuses(t *testing.T) {
	good := "cit1." + goodGen + "." + goodSecret
	if _, err := ParseTaskToken(good); err != nil {
		t.Fatalf("control token refused: %v", err)
	}
	cases := map[string]string{
		"empty":            "",
		"wrong scheme":     "cit2." + goodGen + "." + goodSecret,
		"app key":          "cik1.shop.web." + goodGen + "." + goodSecret,
		"two parts":        "cit1." + goodSecret,
		"four parts":       "cit1." + goodGen + ".extra." + goodSecret,
		"four trailing":    good + ".x",
		"upper-case":       "CIT1." + goodGen + "." + goodSecret,
		"upper-case grant": "cit1." + strings.ToUpper(goodGen) + "." + goodSecret,
		"15-hex grant":     "cit1." + goodGen[:15] + "." + goodSecret,
		"17-hex grant":     "cit1." + goodGen + "0." + goodSecret,
		"42-char secret":   "cit1." + goodGen + "." + goodSecret[:42],
		"44-char secret":   "cit1." + goodGen + "." + goodSecret + "A",
		"trailing newline": good + "\n",
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			tt, err := ParseTaskToken(token)
			if !errors.Is(err, ErrMalformed) {
				t.Fatalf("ParseTaskToken(%q) = %+v, %v; want ErrMalformed", token, tt, err)
			}
			if tt != (TaskToken{}) {
				t.Fatalf("refused token still returned %+v", tt)
			}
		})
	}
}

func TestNewTaskTokenRefusesBadGrant(t *testing.T) {
	for _, grant := range []string{"", goodGen[:15], goodGen + "0", strings.ToUpper(goodGen), "0123456789abcdeg", goodGen + "\n"} {
		token, hash, err := NewTaskToken(grant)
		if !errors.Is(err, ErrMalformed) || token != "" || hash != "" {
			t.Errorf("NewTaskToken(%q) = %q, %q, %v; want ErrMalformed", grant, token, hash, err)
		}
	}
}

func TestHashVector(t *testing.T) {
	const want = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if got := Hash("abc"); got != want {
		t.Fatalf(`Hash("abc") = %q, want %q`, got, want)
	}
}

func TestEqual(t *testing.T) {
	secret := goodSecret
	h := Hash(secret)
	if !Equal(h, secret) {
		t.Fatal("Equal(Hash(s), s) = false")
	}
	flipped := []byte(h)
	if flipped[10] == '0' {
		flipped[10] = '1'
	} else {
		flipped[10] = '0'
	}
	upper := strings.ToUpper(h)
	if upper == h {
		t.Fatal("test hash has no letters to upper-case")
	}
	cases := map[string]struct{ hash, secret string }{
		"one byte changed": {string(flipped), secret},
		"hash one short":   {h[:63], secret},
		"hash half":        {h[:32], secret},
		"hash one long":    {h + "0", secret},
		"upper-case hex":   {upper, secret},
		"empty hash":       {"", secret},
		"empty secret":     {h, ""},
		"both empty":       {"", ""},
		"other secret":     {h, secret[:42] + "x"},
	}
	for name, c := range cases {
		if Equal(c.hash, c.secret) {
			t.Errorf("%s: Equal(%q, %q) = true", name, c.hash, c.secret)
		}
	}
}

func TestMintsDiffer(t *testing.T) {
	const n = 1000
	seenApp := make(map[string]bool, 2*n)
	seenTask := make(map[string]bool, n)
	seenGrant := make(map[string]bool, n)
	for i := 0; i < n; i++ {
		_, k, _, err := NewAppKey("shop", "web")
		if err != nil {
			t.Fatalf("NewAppKey: %v", err)
		}
		if seenApp["g"+k.Generation] || seenApp["s"+k.Secret] {
			t.Fatalf("app key repeated at mint %d: %+v", i, k)
		}
		seenApp["g"+k.Generation], seenApp["s"+k.Secret] = true, true

		g, err := NewGrantID()
		if err != nil {
			t.Fatalf("NewGrantID: %v", err)
		}
		if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(g) {
			t.Fatalf("grant id %q is not 16 lower-case hex", g)
		}
		if seenGrant[g] {
			t.Fatalf("grant id repeated at mint %d: %q", i, g)
		}
		seenGrant[g] = true

		token, _, err := NewTaskToken(g)
		if err != nil {
			t.Fatalf("NewTaskToken: %v", err)
		}
		tt, err := ParseTaskToken(token)
		if err != nil {
			t.Fatalf("ParseTaskToken: %v", err)
		}
		if seenTask[tt.Secret] {
			t.Fatalf("task secret repeated at mint %d", i)
		}
		seenTask[tt.Secret] = true
	}
}

func TestNewAppKeyRefusesBadNames(t *testing.T) {
	cases := [][2]string{
		{"", "web"},
		{"sh", "web"},
		{"Shop", "web"},
		{"shop1", "web"},
		{"abcdefghijklmnopq", "web"},
		{"shop", ""},
		{"shop", "Web"},
		{"shop", "1web"},
		{"shop", "web.app"},
		{"shop", "a" + strings.Repeat("b", 32)},
		{"sh.op", "web"},
	}
	for _, c := range cases {
		token, k, hash, err := NewAppKey(c[0], c[1])
		if !errors.Is(err, ErrMalformed) {
			t.Errorf("NewAppKey(%q, %q) err = %v; want ErrMalformed", c[0], c[1], err)
		}
		if token != "" || k != (AppKey{}) || hash != "" {
			t.Errorf("NewAppKey(%q, %q) refused but returned %q, %+v, %q", c[0], c[1], token, k, hash)
		}
	}
}
