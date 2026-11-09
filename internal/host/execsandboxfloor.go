package host

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"

	"github.com/carlosframework/platform/internal/execsandbox"
)

var errExecSandboxFloor = fmt.Errorf("%w: exec-sandbox floor", errSystemRefused)

func sandboxHostEnvironment() (func(string) string, error) {
	return sandboxHostEnvironmentAt("/etc/carlos/host.env")
}

func sandboxHostEnvironmentAt(path string) (func(string) string, error) {
	f, err := openSandboxHostEnvironment(path)
	if errors.Is(err, os.ErrNotExist) {
		return func(string) string { return "" }, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > 1<<20 {
		return nil, execsandbox.ErrConfig
	}
	return sandboxEnvironmentValues(raw), nil
}

func RunSystemExecSandboxAllowsPrev(args []string) {
	if len(args) != 1 || args[0] != "/opt/carlos/carlos.prev" {
		log.Fatal(execsandbox.ErrConfig)
	}
	if err := sandboxAllowsPrev(sandboxHostEnvironment, args[0]); err != nil {
		log.Fatal(err)
	}
}

func sandboxAllowsPrev(read func() (func(string) string, error), path string) error {
	a := systemApplier{sandboxEnvironment: read}
	return a.sandboxAllows(path)
}

func verifiedSandboxCandidate(src io.Reader, size int64, wantSHA string, effective execsandbox.Effective) ([]byte, error) {
	if size < 0 || size > systemArtifactLimit {
		return nil, fmt.Errorf("candidate: invalid size %d (limit %d)", size, systemArtifactLimit)
	}
	raw := make([]byte, int(size))
	if _, err := io.ReadFull(src, raw); err != nil {
		return nil, err
	}
	var extra [1]byte
	if n, err := src.Read(extra[:]); n != 0 || err != io.EOF {
		return nil, errors.New("candidate: size changed or EOF check failed")
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(raw)); got != wantSHA {
		return nil, fmt.Errorf("candidate: sha256 %s does not match the signed %s", got, wantSHA)
	}
	if effective == execsandbox.EffectiveSystemd {
		return raw, nil
	}
	if effective != execsandbox.EffectiveGVisor {
		return nil, execsandbox.ErrConfig
	}
	protocol, err := execsandbox.ScanProtocol(bytes.NewReader(raw), int64(len(raw)))
	if err != nil || protocol < execsandbox.Protocol {
		return nil, errExecSandboxFloor
	}
	return raw, nil
}
func (a *systemApplier) sandboxMode() (execsandbox.Effective, error) {
	read := a.sandboxEnvironment
	if read == nil {
		read = sandboxHostEnvironment
	}
	getenv, err := read()
	if err != nil {
		return execsandbox.EffectiveGVisor, fmt.Errorf("%w: %v", errExecSandboxFloor, err)
	}
	_, effective, err := execsandbox.ResolveFromEnv(getenv)
	if err != nil {
		return execsandbox.EffectiveGVisor, fmt.Errorf("%w: %v", errExecSandboxFloor, err)
	}
	return effective, nil
}
func (a *systemApplier) sandboxAllows(path string) error {
	// Configuration uncertainty restricts recovery; it does not disable it.
	effective, _ := a.sandboxMode()
	if err := execsandbox.AllowsBinary(effective, path); err != nil {
		return fmt.Errorf("%w: %v", errExecSandboxFloor, err)
	}
	return nil
}

func checkExecSandboxBaseline(optDir, unitDir string, recovery []byte) error {
	return checkExecSandboxBaselineAt(optDir, unitDir, "/var/lib/carlos-claims/authority/exec/census.json", recovery)
}
func checkExecSandboxBaselineAt(optDir, unitDir, census string, recovery []byte) error {
	for _, path := range []string{filepath.Join(optDir, "system/router/journal.json"), filepath.Join(optDir, "system/guard/carlos"), census, filepath.Join(optDir, "system/guard/moves")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("EXEC-SANDBOX-BASELINE: %s: present or unreadable", path)
		}
	}
	path := filepath.Join(unitDir, systemRecoverUnit)
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("EXEC-SANDBOX-BASELINE: %s", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(raw, recovery) {
		return fmt.Errorf("EXEC-SANDBOX-BASELINE: %s", path)
	}
	return nil
}

func ensureSandboxDirectories(root, optDir string) error {
	if err := bootstrapMakeDir(filepath.Join(root, "var/lib/carlos/oci-rootfs"), 0700); err != nil {
		return err
	}
	return bootstrapMakeDir(filepath.Join(optDir, "runsc"), 0755)
}

// Called by instance-control as root: the agent cannot read root's 0600 host.env.
func sandboxEnvironmentProblem(read func() (func(string) string, error)) error {
	getenv, err := read()
	if err == nil {
		_, _, err = execsandbox.ResolveFromEnv(getenv)
	}
	if err != nil {
		return fmt.Errorf("EXEC-SANDBOX-CONFIG: /etc/carlos/host.env: %v", err)
	}
	return nil
}
