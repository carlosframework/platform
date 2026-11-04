package hairpin

import (
	"crypto/sha256"
	"fmt"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/hostenv"
)

// Load is inert without a group marker. A present but invalid marker refuses;
// flags cannot select the fixed path. Every reader verifies boot and ownership.
func loadGroupIdentity() (*hostenv.GroupConfig, error) {
	if !GroupPresent() {
		return nil, nil
	}
	marker, err := hostenv.ReadGroupFile(hostenv.GroupConfigPath, 0, 0644)
	if err != nil {
		return nil, err
	}
	g, err := hostenv.ParseGroupConfig(marker)
	if err != nil {
		return nil, err
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil || g.BootID != strings.TrimSpace(string(boot)) {
		return nil, fmt.Errorf("%w: group marker boot identity unavailable or mismatched", ErrConfig)
	}
	identity, err := hostenv.ReadGroupFile("/etc/carlos/group-identity.json", 0, 0644)
	if err != nil {
		return nil, err
	}
	certs, err := boxid.EmbeddedCerts()
	if err != nil {
		return nil, err
	}
	verifier := boxid.Verifier{Account: g.Account, Certs: certs}
	// Enroll checks the record's derived box reference as well as the document.
	sum := sha256.Sum256([]byte("carlos-box-ref-v1|" + g.Account + "|" + g.InstanceID))
	ref := fmt.Sprintf("g-%x", sum[:10])
	if _, err = verifier.Enroll(identity, boxid.Expect{Box: ref, AWSRegion: g.AWSRegion, TofuInstanceID: g.InstanceID}); err != nil {
		return nil, err
	}
	return &g, nil
}

func VerifyIdentity() error { _, err := loadGroupIdentity(); return err }

func loadSnapshot() (*Config, error) {
	g, err := loadGroupIdentity()
	if err != nil || g == nil {
		return nil, err
	}
	raw, err := hostenv.ReadGroupFile(ConfigPath, 0, 0644)
	if err != nil {
		return nil, err
	}
	c, err := Parse(raw, g.Region, g.BootID, g.Account, g.InstanceID)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// Match Task 3's fixed/group selection: a visible marker (even a dangling
// symlink) cannot be disabled by an environment flag. An inaccessible parent
// on an otherwise fixed box retains the existing fixed behavior.
func GroupPresent() bool {
	return groupPresentAt(hostenv.GroupConfigPath, os.Getenv("CARLOS_BOX_REFERENCE"))
}
func groupPresentAt(path, reference string) bool {
	_, err := os.Lstat(path)
	return err == nil || reference == "group"
}
