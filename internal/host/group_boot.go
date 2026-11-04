package host

import (
	"context"
	"errors"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/carlosframework/platform/internal/awsregiongroup"
	"github.com/carlosframework/platform/internal/awsterminations"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/rootaws"
	"log"
	"os"
	"strings"
	"time"
)

const groupUnitPath = "/etc/systemd/system/carlos-edge.service.d/50-group.conf"
const groupUnitProtection = "[Unit]\nRequires=nftables.service\nAfter=nftables.service\n\n[Service]\nRestart=no\n"
const groupIdentityPath = "/etc/carlos/group-identity.json"

func validateGroupSwitches(getenv func(string) string) error {
	if !groupReferenced(getenv) {
		return nil
	}
	if getenv("CARLOS_GROUP_ADMISSION") == "1" && (getenv("CARLOS_HIBERNATE_BUCKET") == "" || getenv("CARLOS_HIBERNATE_REGION") == "") {
		return hostenv.ErrGroupConfig
	}
	if getenv("CARLOS_GROUP_ADMISSION") != "1" || getenv("CARLOS_REGION_HA") != "true" || getenv("CARLOS_CHANGE_INDEX") != "read" {
		return hostenv.ErrGroupConfig
	}
	for _, k := range append(append([]string{}, hostenv.Required...), hostenv.Optional...) {
		if strings.HasPrefix(k, "CARLOS_HOST_CLAIM") && getenv(k) != "" {
			return hostenv.ErrGroupConfig
		}
	}
	return nil
}

// Every production group entry proves the immutable marker and its companion
// configuration. A present marker cannot fall back to fixed mode via flags.
func loadGroupConfiguration(getenv func(string) string) (*hostenv.GroupConfig, error) {
	return loadGroupConfigurationAt(getenv, hostenv.GroupConfigPath)
}

func loadGroupConfigurationAt(getenv func(string) string, marker string) (*hostenv.GroupConfig, error) {
	// Detect the leaf before checking protected parents: fixed boxes may have
	// an unrelated unsafe or unreadable /etc/carlos. Any visible marker,
	// including a dangling symlink, still requires strict group validation.
	_, statErr := os.Lstat(marker)
	if statErr != nil {
		if groupReferenced(getenv) {
			return nil, statErr
		}
		if !errors.Is(statErr, os.ErrNotExist) {
			log.Printf("group marker could not be inspected; continuing in fixed mode: %v", statErr)
		}
		return nil, validateGroupSwitches(getenv)
	}
	raw, err := hostenv.ReadGroupFile(marker, 0, 0644)
	if err != nil {
		return nil, err
	}
	c, err := hostenv.ParseGroupConfig(raw)
	if err != nil {
		return nil, err
	}
	if err = validateGroupEnvironment(c, getenv); err != nil {
		return nil, err
	}
	regionRaw, err := hostenv.ReadGroupFile(roleRegionConfigPath, 0, 0644)
	if err != nil {
		return nil, err
	}
	region, err := parseRoleRegionConfig(regionRaw, *c.Placement)
	if err != nil || region.RegionCode != c.Region {
		return nil, errors.Join(hostenv.ErrGroupConfig, err)
	}
	unit, err := hostenv.ReadGroupFile(groupUnitPath, 0, 0644)
	if err != nil || string(unit) != groupUnitProtection {
		return nil, errors.Join(hostenv.ErrGroupConfig, err)
	}
	return &c, nil
}
func groupBootEvidence(c hostenv.GroupConfig) ([]byte, boxid.Verifier, boxid.Expect, error) {
	raw, err := hostenv.ReadGroupFile(groupIdentityPath, 0, 0644)
	if err != nil {
		return nil, boxid.Verifier{}, boxid.Expect{}, err
	}
	certs, err := boxid.EmbeddedCerts()
	if err != nil {
		return nil, boxid.Verifier{}, boxid.Expect{}, err
	}
	v := boxid.Verifier{Account: c.Account, Certs: certs}
	expect := boxid.Expect{Box: groupReferenceOf(c.Account, c.InstanceID), AWSRegion: c.AWSRegion, TofuInstanceID: c.InstanceID}
	if _, err = v.Enroll(raw, expect); err != nil {
		return nil, v, expect, err
	}
	return raw, v, expect, nil
}
func configureGroupAdmission(ctx context.Context, a *fixedAdmission, c *hostenv.GroupConfig) error {
	if c == nil {
		return nil
	}
	if c.BootID != readBootID(bootIDPath) {
		return hostenv.ErrGroupConfig
	}
	if a == nil || !a.group {
		return hostenv.ErrGroupConfig
	}
	raw, v, expect, err := groupBootEvidence(*c)
	if err != nil {
		return err
	}
	cfg, err := rootaws.LoadDefaultConfig(ctx, awsconfig.WithRegion(c.AWSRegion), awsconfig.WithRetryMaxAttempts(1))
	if err != nil {
		return err
	}
	binding := groupReceiptBinding{Account: c.Account, Region: c.AWSRegion, Instance: c.InstanceID, Group: c.Group, Hook: c.Hook, Digest: c.ConfigDigest}
	launch := binding.launch()
	adapter, err := awsregiongroup.New(cfg, raw, v, expect, launch)
	if err != nil {
		return err
	}
	a.launch = &launch
	a.completer = &groupReceiptCompleter{dir: groupReceiptDir, binding: binding, bootID: readBootID(bootIDPath), complete: adapter, now: time.Now, wait: groupLaunchWait, eligible: a.initialHealthy}
	a.readerSelf = expect.Box
	a.knownReaders = append([]string{}, c.KnownReaders...)
	if err := configureGroupHairpin(a); err != nil {
		return err
	}
	a.refusal = ""
	return nil
}

func validateGroupEnvironment(c hostenv.GroupConfig, getenv func(string) string) error {
	if !groupReferenced(getenv) {
		return hostenv.ErrGroupConfig
	}
	if err := validateGroupSwitches(getenv); err != nil {
		return err
	}
	if getenv("CARLOS_TERMINATION_QUEUE_URL") != c.QueueURL {
		return hostenv.ErrGroupConfig
	}
	if err := awsterminations.ValidateURL(c.QueueURL, boxid.Cloud{Provider: "aws", Account: c.Account, Region: c.AWSRegion, InstanceID: c.InstanceID}); err != nil {
		return err
	}
	env := map[string]string{}
	for _, k := range append(append(append([]string{}, hostenv.Required...), hostenv.Optional...), "AWS_REGION", "CARLOS_POOLS") {
		if v := getenv(k); v != "" {
			env[k] = v
		}
	}
	_, err := hostenv.AssembleGroup(nil, env, c, c.QueueURL)
	return err
}
