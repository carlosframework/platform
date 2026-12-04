package schedule

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
)

// envReadLimit caps the token read, as the activator caps its reads of the
// same files (instancekey.EnvReadLimit).
const envReadLimit = 1 << 20

var (
	errEnvSymlink    = errors.New("the instance env file is a symlink, refused")
	errEnvNotRegular = errors.New("the instance env file is not a regular file, refused")
	errEnvTooLarge   = errors.New("the instance env file is larger than the limit, refused")
)

// readEnvFile parses a KEY=value EnvironmentFile (blank lines and #comments
// ignored). Copied from internal/activator/backend_exec.go's function of the
// same name — importing activator here would be a cycle (activator is a
// consumer of this package's runner), so the ~20-line parser is duplicated
// rather than shared. Keep the two in sync if either changes.
//
// The file is the instance's own <host>.env, which its tenant can replace:
// a flat tenant runs as the agent's uid, and a nested one owns its
// instance directory. So it is opened as the activator opens it
// (readOwnEnv): a symlink is refused, not followed; a FIFO or a device is
// refused at once, not waited on; and the read is capped. A read that
// waited on a FIFO would hold this host's delivery slot for good, and a
// few such hosts would stop every tick on the box. A missing file is
// still the open's own error.
func readEnvFile(path string) (map[string]string, error) {
	// A refusal carries no path: it becomes the row's status, which the
	// member reads (the production wrapper redacts paths too).
	f, err := openEnvNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, envReadLimit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > envReadLimit {
		return nil, errEnvTooLarge
	}
	m := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), envReadLimit+1)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			m[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return m, sc.Err()
}
