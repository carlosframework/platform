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

// cliConfig is the whole file. Unknown fields are ignored on read and
// dropped on rewrite: the file is additive, and the CLI is its only parser.
type cliConfig struct {
	Console string `json:"console"`
}

// loadConfigFile reads one .carlos/config. A missing file, or one without a
// console, is ("", nil): "no default at this level", and resolution
// continues. A file that cannot be parsed, or names a console
// normalizeConsole refuses, is an ERROR — silently ignoring a typo'd
// config would ship to the wrong console, the exact mistake this file
// exists to prevent.
func loadConfigFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var cfg cliConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return "", fmt.Errorf("%s is not readable as a carlos config: %w", path, err)
	}
	if strings.TrimSpace(cfg.Console) == "" {
		return "", nil
	}
	n, err := normalizeConsole(cfg.Console)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return n, nil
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
func configDefault() (console, source string, err error) {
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

// globalConfigPath is ~/.carlos/config — the same directory that holds
// credentials, though this file is not a secret and never holds one.
func globalConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("no home directory for ~/.carlos/config: %w", err)
	}
	return filepath.Join(home, ".carlos", "config"), nil
}

// saveConfigFile validates the console and writes {"console": …} at path,
// creating the .carlos directory (dirPerm: 0700 for ~/.carlos, which
// MkdirAll leaves alone if it already exists; 0755 for a project directory
// that is meant to be committed). Temp-file-then-rename like
// credentialFile.save, so a crash cannot leave a truncated config — but
// 0644, not 0600: this file is not a secret.
func saveConfigFile(path, console string, dirPerm os.FileMode) error {
	n, err := normalizeConsole(console)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return err
	}
	body, err := json.MarshalIndent(cliConfig{Console: n}, "", "  ")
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
