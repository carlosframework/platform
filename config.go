// The .carlos/config file: a settable default console.
//
// Two levels, one shape. ~/.carlos/config is the machine's default;
// .carlos/config at a project root — committed to the repo — pins that
// project to a deployment (the titogo checkout says the Tito stack; a
// checkout with no opinion falls to the global). The nearest .carlos/config
// walking up from the working directory wins.
//
// A resolved default is authoritative: resolution never falls past it to
// "the only credential on this machine". Holding only a flagship credential
// inside a checkout pinned to another stack is an error naming that stack —
// never a quiet ship to the flagship. The single-credential convenience
// exists only for the no-default world.
//
// The file is deliberately not a secret and never holds one: nothing from
// ~/.carlos/credentials moves here, ever. It IS repo-controlled input when
// committed, which a malicious PR could repoint — accepted in the spec
// (docs/superpowers/specs/2026-08-04-console-default-resolution-design.md)
// because per-origin credentials mean no token ever crosses consoles, and
// every verb prints the console it is talking to.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// defaultConsole is where `carlos auth login` lands when nothing — flag,
// env, project config, global config — names a console: the flagship. Login
// only; no other verb ever assumes it.
const defaultConsole = "https://platform.carlosframework.com"

// cliConfig is the whole file. Unknown fields are ignored on read and — since
// the account key landed — PRESERVED on rewrite (writeConfigKeys): the file
// is additive, other tools may learn to read it, and a rewrite that drops
// what it doesn't understand makes every future key lossy against the binary
// that predates it.
type cliConfig struct {
	Console string `json:"console"`
	Account string `json:"account"`
	// The project-defaults block (2026-08-13 spec): what this checkout
	// deploys as. App is honored by every app-scoped verb; Kind/Artifact/
	// Target answer zero-arg `carlos deploy`. All console-paired like
	// Account: a file's defaults mean THIS stack.
	App      string `json:"app"`
	Kind     string `json:"kind"`
	Artifact string `json:"artifact"`
	Target   string `json:"target"`
	// UpdateCheck: "off" disables the once-a-day newer-release hint
	// (update.go). Any other value — including absent — leaves it on.
	UpdateCheck string `json:"update_check"`
	// MessagePrompt: "off" suppresses the optional mutation-description
	// question. Any other value, including absent, leaves it enabled.
	MessagePrompt string `json:"message_prompt"`
}

func configMessagePrompt() (string, error) {
	cfg, _, err := walkConfig(func(c cliConfig) bool { return c.MessagePrompt != "" })
	return cfg.MessagePrompt, err
}

// walkConfig finds the nearest .carlos/config (cwd upward, then global)
// that pick() accepts, returning it with its path. The zero config and ""
// mean "no file said anything". Every per-key default walk (account, app,
// update_check) is this walk with a different pick.
//
// CARLOS_CONFIG, when set, skips this discovery entirely: the named file is
// the only one consulted, whether or not pick() accepts it. This is the
// override configDefault documents in the same terms as CARLOS_CREDENTIALS
// (auth.go credentialsPath) — for tests, and for anyone keeping their
// config somewhere other than $HOME's discovery path.
func walkConfig(pick func(cliConfig) bool) (cliConfig, string, error) {
	if p := os.Getenv("CARLOS_CONFIG"); p != "" {
		cfg, err := loadConfig(p)
		if err != nil {
			return cliConfig{}, "", err
		}
		if !pick(cfg) {
			return cliConfig{}, "", nil
		}
		return cfg, p, nil
	}
	if dir, werr := os.Getwd(); werr == nil {
		for {
			path := filepath.Join(dir, ".carlos", "config")
			cfg, err := loadConfig(path)
			if err != nil {
				return cliConfig{}, "", err
			}
			if pick(cfg) {
				return cfg, path, nil
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	path, perr := globalConfigPath()
	if perr != nil {
		return cliConfig{}, "", nil
	}
	cfg, err := loadConfig(path)
	if err != nil {
		return cliConfig{}, "", err
	}
	if !pick(cfg) {
		return cliConfig{}, "", nil
	}
	return cfg, path, nil
}

// configApp resolves the configured default APP: the nearest file whose
// app key is set, with that same file's console for the pairing rule —
// exactly configAccount's contract, for the sibling key.
func configApp() (app, source, fileConsole string, err error) {
	cfg, src, err := walkConfig(func(c cliConfig) bool { return c.App != "" })
	if err != nil || src == "" {
		return "", "", "", err
	}
	return cfg.App, src, cfg.Console, nil
}

// configDeploy resolves the project's deploy block: the nearest file that
// names an artifact, whole — kind/artifact/target travel together, and
// mixing halves of two files would ship one project's bytes with
// another's shape.
func configDeploy() (cfg cliConfig, source string, err error) {
	return walkConfig(func(c cliConfig) bool { return c.Artifact != "" })
}

// loadConfig reads one .carlos/config whole. A missing file is a zero
// config, not an error. A file that cannot be parsed, or names a console
// normalizeConsole refuses, is an ERROR — silently ignoring a typo'd
// config would ship to the wrong console, the exact mistake this file
// exists to prevent. The console comes back normalized ("" when unset);
// the account comes back trimmed.
func loadConfig(path string) (cliConfig, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cliConfig{}, nil
	}
	if err != nil {
		return cliConfig{}, err
	}
	var cfg cliConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cliConfig{}, fmt.Errorf("%s is not readable as a carlos config: %w", path, err)
	}
	if strings.TrimSpace(cfg.Console) == "" {
		cfg.Console = ""
	} else {
		n, err := normalizeConsole(cfg.Console)
		if err != nil {
			return cliConfig{}, fmt.Errorf("%s: %w", path, err)
		}
		cfg.Console = n
	}
	cfg.Account = strings.TrimSpace(cfg.Account)
	// Same trim for every defaults key: {"app": "shop "} would otherwise
	// travel as shop%20 and 404 confusingly.
	cfg.App = strings.TrimSpace(cfg.App)
	cfg.Kind = strings.TrimSpace(cfg.Kind)
	cfg.Artifact = strings.TrimSpace(cfg.Artifact)
	cfg.Target = strings.TrimSpace(cfg.Target)
	return cfg, nil
}

// loadConfigFile is loadConfig's console-only view — the shape every
// console-default caller predating the account key still reads.
func loadConfigFile(path string) (string, error) {
	cfg, err := loadConfig(path)
	return cfg.Console, err
}

// configDefault resolves the configured default console: the nearest
// .carlos/config walking up from the working directory, else
// ~/.carlos/config. Returns the normalized console and the file it came
// from — the source goes into error messages, because "not logged in to X"
// is only actionable if you know WHICH file said X.
//
// If the walk passes through $HOME it finds ~/.carlos/config by the same
// rule — the global default arriving one step early, same answer. The
// explicit global check after the walk is for working directories outside
// $HOME entirely.
//
// CARLOS_CONFIG, when set, names the one file consulted and skips discovery
// entirely — see walkConfig's identical override, which every other
// per-key default (account, app, update_check) already goes through. An
// unset CARLOS_CONFIG leaves this walk exactly as it was.
func configDefault() (console, source string, err error) {
	if p := os.Getenv("CARLOS_CONFIG"); p != "" {
		c, err := loadConfigFile(p)
		if err != nil {
			return "", "", err
		}
		if c == "" {
			return "", "", nil
		}
		return c, p, nil
	}
	if dir, werr := os.Getwd(); werr == nil {
		for {
			path := filepath.Join(dir, ".carlos", "config")
			c, err := loadConfigFile(path)
			if err != nil {
				return "", "", err
			}
			if c != "" {
				return c, path, nil
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	path, perr := globalConfigPath()
	if perr != nil {
		// No home directory means no global config — a state, not an error.
		return "", "", nil
	}
	c, err := loadConfigFile(path)
	if err != nil {
		return "", "", err
	}
	if c == "" {
		return "", "", nil
	}
	return c, path, nil
}

// configAccount resolves the configured default ACCOUNT: the nearest
// .carlos/config walking up from the working directory whose account key is
// set, else ~/.carlos/config. A level that names only a console does not
// stop this walk — console and account are separate defaults that happen to
// share a file. Returns the account, the file it came from, and that SAME
// file's console ("" when it names none): the pairing rule lives at the
// caller (apimode.go defaultAccount), which honors a file's account only
// for the console the file itself names — a config pair points at one
// stack, and --console to a different stack must not drag the other stack's
// account along.
func configAccount() (account, source, fileConsole string, err error) {
	cfg, src, err := walkConfig(func(c cliConfig) bool { return c.Account != "" })
	if err != nil || src == "" {
		return "", "", "", err
	}
	return cfg.Account, src, cfg.Console, nil
}

// globalConfigPath is ~/.carlos/config — the same directory that holds
// credentials, though this file is not a secret and never holds one.
func globalConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("no home directory for ~/.carlos/config: %w", err)
	}
	return filepath.Join(home, ".carlos", "config"), nil
}

// saveConfigFile validates the console and writes the "console" key at
// path, preserving everything else the file holds (writeConfigKeys).
// dirPerm: 0700 for ~/.carlos, which MkdirAll leaves alone if it already
// exists; 0755 for a project directory that is meant to be committed.
func saveConfigFile(path, console string, dirPerm os.FileMode) error {
	n, err := normalizeConsole(console)
	if err != nil {
		return err
	}
	return writeConfigKeys(path, map[string]any{"console": n}, dirPerm)
}

// saveConfigAccount writes a console+account pair — the chooser's "save as
// this project's default" answer. The two keys land together deliberately:
// configAccount's pairing rule reads them as one fact ("this checkout means
// this account on this console"), so saving the account without pinning the
// console would leave a default that silently stops applying the day the
// directory's console default changes.
func saveConfigAccount(path, console, account string, dirPerm os.FileMode) error {
	n, err := normalizeConsole(console)
	if err != nil {
		return err
	}
	return writeConfigKeys(path, map[string]any{"console": n, "account": account}, dirPerm)
}

// writeConfigKeys rewrites path with the given keys set, keeping every
// field it does not understand — a rewrite that drops unknown keys makes
// every future config key lossy against the binary that predates it.
// Temp-file-then-rename like credentialFile.save, so a crash cannot leave
// a truncated config — but 0644, not 0600: this file is not a secret.
func writeConfigKeys(path string, set map[string]any, dirPerm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return err
	}
	all := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &all); err != nil {
			return fmt.Errorf("%s is not readable as a carlos config: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for k, v := range set {
		all[k] = v
	}
	body, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	tmp, err := os.CreateTemp(dir, ".config-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
