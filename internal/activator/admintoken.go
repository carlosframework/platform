package activator

// The instance secret. CARLOS_ADMIN_TOKEN is what the agent presents to an
// instance for the things only the platform may ask (GET /api/next-due, and
// now the scheduled-work tick — spec 2026-08-23-scheduled-work-design.md
// §6.4) and what the instance presents back on its control socket, where it
// is the bearer on the schedule verbs. That bearer keeps out other UNIX users
// on the box and any unauthenticated dialer; it does NOT close the same-uid
// sibling gap internal/edge/purge.go documents, because 0600 on this file is
// owner-only and every exec child shares the agent's uid — a sibling can read
// this file and present the token. Read purge.go for why that residual is
// bounded (no privilege a sibling lacked already) and why per-instance uids
// are the actual fix. Until this file nothing on the platform minted it: Eleven's own
// tooling wrote it by hand, console-created instances never had one at all,
// and the next-due probe failed silently for every one of them. Minted here,
// once, on the first spawn (or seed) that finds it missing; never rotated by
// the platform, because the running instance already holds the value and a
// rotation behind its back would lock the agent out of its own instance.

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
)

// ensureAdminToken makes sure path (an instance's own <host>.env) carries a
// CARLOS_ADMIN_TOKEN, minting one if it does not. The file is the instance's,
// not the agent's: every other line in it is preserved untouched and an
// existing token is never rewritten. An absent file is created 0600 — the
// same mode the env file carries everywhere else, and the only thing standing
// between another UNIX user on the box and the instance's secret.
func ensureAdminToken(path string) error {
	// Read the raw bytes once: they answer both questions this needs — is a
	// token already there, and does the file end on a line boundary.
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if parseEnvBytes(raw)["CARLOS_ADMIN_TOKEN"] != "" {
		return nil
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return fmt.Errorf("mint admin token for %s: %w", path, err)
	}
	// Append rather than rewrite: the instance owns this file, and a
	// read-modify-write would race anything else editing it.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	// Land on a fresh line: a file whose last line has no trailing newline
	// would otherwise swallow our variable into it.
	prefix := ""
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		prefix = "\n"
	}
	if _, err := fmt.Fprintf(f, "%sCARLOS_ADMIN_TOKEN=%s\n", prefix, hex.EncodeToString(secret)); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// parseEnvBytes parses an EnvironmentFile already in hand: KEY=VALUE lines,
// blank lines and # comments skipped. It is readEnvFile's whole body (that
// one adds the read), split out so ensureAdminToken can answer "is the token
// set" and "does the file end in a newline" from ONE read of the file — two
// reads could disagree, and the second one decides where the token lands.
func parseEnvBytes(raw []byte) map[string]string {
	m := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			m[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return m
}
