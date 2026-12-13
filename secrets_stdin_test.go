// Tests for `carlos secrets set`'s stdin form and its variable-name refusal
// (#1056). `secrets set KEY -` reads the value from stdin so it never sits
// in argv, and `secrets set` refuses a value that starts with its own key
// name and "=" unless --literal says it means it. `env set` does not.
package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/mattn/go-isatty"
)

// pipe stands in for secretsStdin: a reader that records whether it was
// read, and whether it is a terminal.
type pipe struct {
	r        io.Reader
	terminal bool
	read     bool
}

func (p *pipe) Read(b []byte) (int, error) { p.read = true; return p.r.Read(b) }

func stdinOf(value string, terminal bool) (*pipe, func() (io.Reader, bool)) {
	p := &pipe{r: strings.NewReader(value), terminal: terminal}
	return p, func() (io.Reader, bool) { return p, p.terminal }
}

func TestParseSecretsArgsReadsOneValueFromStdin(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  []string
		stdin string
		want  map[string]string
	}{
		{"newline stripped", []string{"KEY", "-"}, "s3cret\n", map[string]string{"KEY": "s3cret"}},
		{"crlf stripped", []string{"KEY", "-"}, "s3cret\r\n", map[string]string{"KEY": "s3cret"}},
		{"no newline", []string{"KEY", "-"}, "s3cret", map[string]string{"KEY": "s3cret"}},
		{"only one newline stripped", []string{"KEY", "-"}, "s3cret\n\n", map[string]string{"KEY": "s3cret\n"}},
		{"beside pairs", []string{"A=1", "KEY", "-", "B=2"}, "s3cret\n", map[string]string{"A": "1", "KEY": "s3cret", "B": "2"}},
		{"empty stays empty", []string{"KEY", "-"}, "\n", map[string]string{"KEY": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, stdin := stdinOf(tc.stdin, false)
			got, err := parseSecretsArgs(tc.args, stdin, true)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// An empty stdin value meets the same refusal an empty KEY= does.
func TestSecretsSetEmptyStdinValueIsRefused(t *testing.T) {
	_, stdin := stdinOf("", false)
	kv, err := parseSecretsArgs([]string{"KEY", "-"}, stdin, true)
	if err != nil {
		t.Fatal(err)
	}
	err = checkNoEmptyValues(kv)
	if err == nil || err.Error() != strings.Replace(secretsCopyEmpty, "%s", "KEY", 1) {
		t.Fatalf("err = %v, want the existing empty-value refusal", err)
	}
}

func TestParseSecretsArgsRefusesATerminalWithoutReading(t *testing.T) {
	p, stdin := stdinOf("s3cret\n", true)
	_, err := parseSecretsArgs([]string{"KEY", "-"}, stdin, true)
	if err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Fatalf("err = %v, want the terminal refusal", err)
	}
	if p.read {
		t.Fatal("read from a terminal stdin")
	}
}

func TestParseSecretsArgsTakesOneStdinKey(t *testing.T) {
	_, stdin := stdinOf("s3cret\n", false)
	_, err := parseSecretsArgs([]string{"A", "-", "B", "-"}, stdin, true)
	if err == nil || !strings.Contains(err.Error(), "only one") {
		t.Fatalf("err = %v, want the one-stdin-key refusal", err)
	}
}

// Without its key, or without its "-", the stdin form is the old error.
func TestParseSecretsArgsHalfAStdinFormIsNotAPair(t *testing.T) {
	for _, args := range [][]string{{"-"}, {"KEY"}, {"A=1", "-"}, {"KEY", "-", "-"}} {
		p, stdin := stdinOf("s3cret\n", false)
		_, err := parseSecretsArgs(args, stdin, true)
		if err == nil || !strings.Contains(err.Error(), "is not a KEY=value pair") {
			t.Fatalf("%q: err = %v, want the not-a-pair refusal", args, err)
		}
		if p.read {
			t.Fatalf("%q: read stdin for a malformed form", args)
		}
	}
}

func TestSecretsSetRefusesAValueCarryingItsOwnName(t *testing.T) {
	const secret = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	_, stdin := stdinOf("CARLOS_SERVICE_TOKEN="+secret+"\n", false)
	_, fromStdin := parseSecretsArgs([]string{"CARLOS_SERVICE_TOKEN", "-"}, stdin, true)
	_, fromArg := parseSecretsArgs([]string{"CARLOS_SERVICE_TOKEN=CARLOS_SERVICE_TOKEN=" + secret}, nil, true)
	for name, err := range map[string]error{"stdin": fromStdin, "argument": fromArg} {
		if err == nil || !strings.Contains(err.Error(), "includes the variable name") {
			t.Fatalf("%s: err = %v, want the variable-name refusal", name, err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("%s: refusal echoes the value: %v", name, err)
		}
	}
}

func TestSecretsSetAcceptsValuesThatOnlyLookLikeTheirName(t *testing.T) {
	for _, arg := range []string{"KEY=KEYS=1", "KEY=key=1", "OTHER=KEY=1", "KEY=x KEY=1"} {
		if _, err := parseSecretsArgs([]string{arg}, nil, true); err != nil {
			t.Fatalf("%q refused: %v", arg, err)
		}
	}
}

// env set keeps a value that starts with its own name (FILTER=active under
// FILTER is plausible config), and secrets set --literal (refuseNamed
// false) stores one on purpose, from an argument or from stdin.
func TestNamedValueAllowedForEnvSetAndLiteral(t *testing.T) {
	want := map[string]string{"FILTER": "FILTER=active"}
	if got, err := parseKV([]string{"FILTER=FILTER=active"}); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("env set: %q %v, want %q", got, err, want)
	}
	if got, err := parseSecretsArgs([]string{"FILTER=FILTER=active"}, nil, false); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("--literal argument: %q %v, want %q", got, err, want)
	}
	_, stdin := stdinOf("FILTER=active\n", false)
	if got, err := parseSecretsArgs([]string{"FILTER", "-"}, stdin, false); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("--literal stdin: %q %v, want %q", got, err, want)
	}
}

// --literal through the verb, against a real console: the value is stored
// as given.
func TestSecretsSetLiteralStoresANamedValue(t *testing.T) {
	fx := fskCLIFixture(t)
	privB64, pub, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	captureStdout(t)
	RunFleets([]string{"secrets-key", "-account", "ops", "home", pub})
	runCapturingRealStdout(t, func() {
		runSecretsSet([]string{"-account", "ops", "-app", "shop", "--literal", "FILTER=FILTER=active"})
	})
	m, err := appconfig.Get(context.Background(), fx.rel, fx.account, "shop")
	if err != nil {
		t.Fatal(err)
	}
	priv, _ := appconfig.ParsePrivateKey(privB64, "test")
	got, err := appconfigtest.Open(t, priv, appconfig.Binding{Account: fx.account, App: "shop"}, m.Vars["FILTER"].Envelope)
	if err != nil || string(got) != "FILTER=active" {
		t.Fatalf("stored value = %q %v, want FILTER=active", got, err)
	}
}

// The terminal answer is go-isatty's console check OR its Cygwin/MSYS2
// check: a Windows Git Bash or MSYS2 terminal is a pipe to the first.
func TestStdinTerminalAsksBothChecks(t *testing.T) {
	yes := func(uintptr) bool { return true }
	no := func(uintptr) bool { return false }
	for _, tc := range []struct {
		console, cygwin func(uintptr) bool
		want            bool
	}{{no, no, false}, {yes, no, true}, {no, yes, true}, {yes, yes, true}} {
		if got := stdinTerminal(0, tc.console, tc.cygwin); got != tc.want {
			t.Fatalf("stdinTerminal = %v, want %v", got, tc.want)
		}
	}
	// And the real checks on a real pipe: not a terminal.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if stdinTerminal(r.Fd(), isatty.IsTerminal, isatty.IsCygwinTerminal) {
		t.Fatal("a pipe reads as a terminal")
	}
}

// endless is a producer that never stops.
type endless struct{ n int }

func (e *endless) Read(b []byte) (int, error) {
	for i := range b {
		b[i] = 'a'
	}
	e.n += len(b)
	return len(b), nil
}

// Stdin is capped at secretsStdinMaxBytes: exactly the cap is a value, one
// byte more is refused without echoing it, and an endless producer is read
// no further than the cap and one byte.
func TestSecretsStdinIsCapped(t *testing.T) {
	at := strings.Repeat("a", secretsStdinMaxBytes)
	_, stdin := stdinOf(at, false)
	got, err := parseSecretsArgs([]string{"KEY", "-"}, stdin, true)
	if err != nil || got["KEY"] != at {
		t.Fatalf("exactly %d bytes: len %d, %v", secretsStdinMaxBytes, len(got["KEY"]), err)
	}
	_, stdin = stdinOf(at+"b", false)
	_, err = parseSecretsArgs([]string{"KEY", "-"}, stdin, true)
	if err == nil || !strings.Contains(err.Error(), "larger than 64 KiB") || strings.Contains(err.Error(), "aaaa") {
		t.Fatalf("one byte over: err = %v, want the size refusal without the value", err)
	}
	e := &endless{}
	_, err = parseSecretsArgs([]string{"KEY", "-"}, func() (io.Reader, bool) { return e, false }, true)
	if err == nil || !strings.Contains(err.Error(), "larger than 64 KiB") {
		t.Fatalf("endless: err = %v, want the size refusal", err)
	}
	if e.n > 2*secretsStdinMaxBytes {
		t.Fatalf("endless producer read %d bytes, want about the cap", e.n)
	}
}

// End to end against a real console: the piped value is what gets sealed
// and stored, without its trailing newline.
func TestSecretsSetStoresTheStdinValue(t *testing.T) {
	fx := fskCLIFixture(t)
	privB64, pub, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	captureStdout(t)
	RunFleets([]string{"secrets-key", "-account", "ops", "home", pub})

	_, stdin := stdinOf("hunter2\n", false)
	orig := secretsStdin
	secretsStdin = stdin
	t.Cleanup(func() { secretsStdin = orig })
	runCapturingRealStdout(t, func() {
		runSecretsSet([]string{"-account", "ops", "-app", "shop", "API_KEY", "-"})
	})
	m, err := appconfig.Get(context.Background(), fx.rel, fx.account, "shop")
	if err != nil {
		t.Fatal(err)
	}
	priv, _ := appconfig.ParsePrivateKey(privB64, "test")
	got, err := appconfigtest.Open(t, priv, appconfig.Binding{Account: fx.account, App: "shop"}, m.Vars["API_KEY"].Envelope)
	if err != nil || string(got) != "hunter2" {
		t.Fatalf("stored value = %q %v, want hunter2", got, err)
	}
}

// Through the built binary, with no console anywhere: stdin is parsed
// before any session. /dev/null is a char device but not a terminal, so it
// gets the empty-value refusal; a pipe carrying KEY=... gets the
// variable-name refusal, and neither echoes what was piped.
func TestSecretsSetStdinThroughTheBinary(t *testing.T) {
	bin := buildCarlos(t)
	scratch := t.TempDir()
	run := func(stdin io.Reader) string {
		cmd := exec.Command(bin, "secrets", "set", "--app", "shop", "API_KEY", "-")
		cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+filepath.Join(scratch, "none"), "CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR=")
		cmd.Dir = scratch
		cmd.Stdin = stdin
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("exited 0, want a refusal:\n%s", out)
		}
		return string(out)
	}
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	if out := run(devNull); !strings.Contains(out, "API_KEY: empty value: nothing stored") {
		t.Fatalf("stdin from %s: want the empty-value refusal, got:\n%s", os.DevNull, out)
	}
	out := run(strings.NewReader("API_KEY=hunter2\n"))
	if !strings.Contains(out, "includes the variable name") || strings.Contains(out, "hunter2") {
		t.Fatalf("piped API_KEY=...: want the variable-name refusal without the value, got:\n%s", out)
	}
}
