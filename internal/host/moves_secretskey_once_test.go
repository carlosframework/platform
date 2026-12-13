package host

import (
	"bytes"
	"crypto/ecdh"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/moves"
)

// The move paths read CARLOS_SECRETS_KEY once per operation: the raw value
// they check and keep is the one their keys are parsed from. A second read
// of the environment could find the key gone (a nil P-256 key behind a check
// that passed, and a panic on its PublicKey) or changed (a parsed key that is
// not the raw one kept for the env report).

// secretsKeyFlips is an environment whose CARLOS_SECRETS_KEY is first on its
// first read and then on every later read.
func secretsKeyFlips(first, then string) func(string) string {
	reads := 0
	return func(name string) string {
		if name != "CARLOS_SECRETS_KEY" {
			return ""
		}
		reads++
		if reads == 1 {
			return first
		}
		return then
	}
}

func twoSecretsKeys(t *testing.T) (string, *ecdh.PrivateKey, string) {
	t.Helper()
	a, _, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := appconfig.ParsePrivateKey(a, "test")
	if err != nil {
		t.Fatal(err)
	}
	return a, priv, b
}

func TestMoveArmingReadsTheSecretsKeyOnce(t *testing.T) {
	a, privA, b := twoSecretsKeys(t)
	for _, later := range []struct{ name, value string }{{"key changed", b}, {"key gone", ""}} {
		t.Run("offline, "+later.name, func(t *testing.T) {
			cfg := moveCfg{Region: "uk", Box: "uk-box"}
			armOffline(&cfg, t.TempDir(), nil, nil, nil, hostwrite.Config{}, secretsKeyFlips(a, later.value))
			if cfg.SecretsKey != a {
				t.Fatalf("SecretsKey = %q, want the first value", cfg.SecretsKey)
			}
			if !cfg.ConfigKeys.P256().Equal(privA) || !cfg.ConfigPub.Equal(privA.PublicKey()) {
				t.Fatal("ConfigKeys/ConfigPub are not the key SecretsKey holds")
			}
		})
		t.Run("phase 1, "+later.name, func(t *testing.T) {
			cfg := moveCfg{}
			w := &movesWorker{mirrors: map[string]lease.MirrorStore{}}
			armPhase1(&cfg, w, activator.Config{}, t.TempDir(), nil, &activator.Service{}, nil, hostwrite.Config{}, secretsKeyFlips(a, later.value))
			if cfg.SecretsKey != a {
				t.Fatalf("SecretsKey = %q, want the first value", cfg.SecretsKey)
			}
			if !cfg.SecretsKeys.P256().Equal(privA) || !cfg.SecretsPub.Equal(privA.PublicKey()) {
				t.Fatal("SecretsKeys/SecretsPub are not the key SecretsKey holds")
			}
		})
	}
}

func TestMovesWakeKeysReadTheSecretsKeyOnce(t *testing.T) {
	a, privA, b := twoSecretsKeys(t)
	wantEnvKey, err := moves.ReportKeyFromSecrets(a)
	if err != nil {
		t.Fatal(err)
	}
	for _, later := range []string{b, ""} {
		envKey, keys, err := movesWakeKeys(secretsKeyFlips(a, later))
		if err != nil {
			t.Fatalf("later %q: %v", later, err)
		}
		if !bytes.Equal(envKey, wantEnvKey) || !keys.P256().Equal(privA) {
			t.Fatalf("later %q: the env report key and the render keys come from different reads", later)
		}
	}
}
