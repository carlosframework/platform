package demobuild

import (
	"archive/tar"
	"bytes"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestDemoDiagnostics(t *testing.T) {
	t.Run("source-refusal-filename", func(t *testing.T) {
		name := strings.Repeat("Ab3_", 11) + ".go"
		b := archive(t, append(starter(t), archiveEntry{name, "invalid Go", tar.TypeReg}))
		_, ds, err := ValidateSource(bytes.NewReader(b), testLock(t))
		if err == nil || len(ds) != 1 || ds[0].File != "" {
			t.Fatalf("unsafe refusal: %v %+v", err, ds)
		}
	})
	t.Run("filename-and-quoted-path-leaks", func(t *testing.T) {
		for _, raw := range []string{
			strings.Repeat("Ab3_", 11) + ".go:1: undefined: item\n",
			"claimToken=short.go:1: undefined: item\n",
			"main.go:1: open `/home/operator/private`: denied\n",
			"main.go:1: open [/home/operator/private]: denied\n",
		} {
			if got := TrimDiagnostics([]byte(raw)); len(got) != 0 {
				t.Fatalf("leaked: %+v", got)
			}
		}
	})
	t.Run("preserve", func(t *testing.T) {
		got := TrimDiagnostics([]byte("# demo.local/app\n./shop/main.go:12:7: undefined: item\n"))
		if len(got) != 1 || got[0].File != "shop/main.go" || got[0].Line != 12 || got[0].Message != "undefined: item" {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("entries", func(t *testing.T) {
		got := TrimDiagnostics([]byte(strings.Repeat("main.go:1:2: bad\n", 51)))
		if len(got) != 50 {
			t.Fatal(len(got))
		}
	})
	t.Run("utf8-budget", func(t *testing.T) {
		got := TrimDiagnostics([]byte(strings.Repeat("main.go:1:2: "+strings.Repeat("é", 1000)+"\n", 40)))
		n := 0
		for _, d := range got {
			n += len(d.File) + len(d.Message)
			if !utf8.ValidString(d.Message) {
				t.Fatal("invalid UTF8")
			}
		}
		if n > 16384 || len(got) == 0 {
			t.Fatal(n)
		}
	})
	t.Run("raw-budget", func(t *testing.T) {
		got := TrimDiagnostics([]byte(strings.Repeat("#", 65536) + "\nmain.go:1:2: secret\n"))
		if len(got) != 0 {
			t.Fatal(got)
		}
	})
	t.Run("sanitise", func(t *testing.T) {
		token := strings.Repeat("Ab3_", 11)
		raw := fmt.Sprintf("go: downloading host-secret\n/host/private.go:1:2: secret\n../secret.go:2: bad\nmain.go:3:2: \x1b[31mundefined: item\x1b[0m\nmain.go:4:2: open /home/operator/private: denied\nmain.go:5:2: token=%s\nmain.go:6:2: Bearer short-secret\nmain.go:7:2: HOME=/home/operator\nmain.go:8:2: C:\\host\\secret\nmain.go:9:2: claimToken=short\n", token)
		got := TrimDiagnostics([]byte(raw))
		s := fmt.Sprint(got)
		for _, secret := range []string{"\x1b", "/host", "../", "/home", "short-secret", token, "HOME=", "C:\\host", "claimToken=short"} {
			if strings.Contains(s, secret) {
				t.Fatalf("leaked %q: %s", secret, s)
			}
		}
		found := false
		for _, d := range got {
			if d.Line == 3 && d.Message == "undefined: item" {
				found = true
			}
		}
		if !found {
			t.Fatal(got)
		}
	})
}
