// Package demo defines the anonymous demo admission contract.
package demo

import (
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	SourceMaxBytes    = 5_000_000
	MaxUpdateAttempts = 60
	NameAttempts      = 16
	AppPrefix         = "tmp-demo-"
)

var ErrConfig = errors.New("DEMO-CONFIG")

type Config struct {
	Enabled                                  bool
	ClaimEnabled                             bool
	EdgeProtections                          bool
	RequestCap, BandwidthCapBytes            int64
	Account, Fleet, Domain                   string
	CreatePerIPDay, CreateGlobalDay, MaxLive int
	BuildWorker                              bool
	BuildConcurrency                         int
	ToolchainDir                             string
}

func LoadConfig(getenv func(string) string) (Config, error) {
	c := Config{CreatePerIPDay: 30, CreateGlobalDay: 100, MaxLive: 20, BuildConcurrency: 1, RequestCap: DefaultRequestCap, BandwidthCapBytes: DefaultBandwidthCapBytes}
	for key, dst := range map[string]*bool{"CARLOS_DEMO_CLAIM": &c.ClaimEnabled, "CARLOS_DEMO_EDGE_PROTECTIONS": &c.EdgeProtections, "CARLOS_DEMO_APPS": &c.Enabled, "CARLOS_DEMO_BUILD_WORKER": &c.BuildWorker} {
		switch getenv(key) {
		case "":
		case "1":
			*dst = true
		default:
			return Config{}, fmt.Errorf("%w: %s must be unset or 1", ErrConfig, key)
		}
	}
	c.Account = getenv("CARLOS_DEMO_ACCOUNT")
	c.Fleet = getenv("CARLOS_DEMO_FLEET")
	c.Domain = getenv("CARLOS_DEMO_DOMAIN")
	c.ToolchainDir = getenv("CARLOS_DEMO_TOOLCHAIN_DIR")
	for key, dst := range map[string]*int{"CARLOS_DEMO_CREATE_PER_IP_DAY": &c.CreatePerIPDay, "CARLOS_DEMO_CREATE_GLOBAL_DAY": &c.CreateGlobalDay, "CARLOS_DEMO_MAX_LIVE": &c.MaxLive, "CARLOS_DEMO_BUILD_CONCURRENCY": &c.BuildConcurrency} {
		if raw := getenv(key); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n <= 0 {
				return Config{}, fmt.Errorf("%w: %s must be a positive integer", ErrConfig, key)
			}
			*dst = n
		}
	}
	for key, setting := range map[string]struct {
		dst *int64
		max int64
	}{
		"CARLOS_DEMO_REQUEST_CAP":         {&c.RequestCap, MaxRequestCap},
		"CARLOS_DEMO_BANDWIDTH_CAP_BYTES": {&c.BandwidthCapBytes, MaxBandwidthCapBytes},
	} {
		if raw := getenv(key); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || n < 1 || n > setting.max {
				return Config{}, fmt.Errorf("%w: %s", ErrConfig, key)
			}
			*setting.dst = n
		}
	}
	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

func (c Config) Validate() error {
	for _, setting := range []struct {
		key   string
		value int
	}{
		{"CARLOS_DEMO_CREATE_PER_IP_DAY", c.CreatePerIPDay},
		{"CARLOS_DEMO_CREATE_GLOBAL_DAY", c.CreateGlobalDay},
		{"CARLOS_DEMO_MAX_LIVE", c.MaxLive},
	} {
		if setting.value <= 0 {
			return fmt.Errorf("%w: %s must be positive", ErrConfig, setting.key)
		}
	}
	if c.BuildConcurrency < 1 || c.BuildConcurrency > 4 {
		return fmt.Errorf("%w: CARLOS_DEMO_BUILD_CONCURRENCY must be between 1 and 4", ErrConfig)
	}
	if !c.Enabled && !c.BuildWorker {
		return nil
	}
	for _, setting := range []struct {
		key   string
		valid bool
	}{
		{"CARLOS_DEMO_ACCOUNT", validLabel(c.Account, 32)},
		{"CARLOS_DEMO_FLEET", validLabel(c.Fleet, 32)},
		{"CARLOS_DEMO_DOMAIN", ValidDomain(c.Domain)},
	} {
		if !setting.valid {
			return fmt.Errorf("%w: %s is missing or invalid", ErrConfig, setting.key)
		}
	}
	if c.BuildWorker && !filepath.IsAbs(c.ToolchainDir) {
		return fmt.Errorf("%w: CARLOS_DEMO_TOOLCHAIN_DIR must be absolute", ErrConfig)
	}
	return nil
}

func validLabel(s string, max int) bool {
	if len(s) == 0 || len(s) > max || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for _, b := range []byte(s) {
		if (b < 'a' || b > 'z') && (b < '0' || b > '9') && b != '-' {
			return false
		}
	}
	return true
}

func ValidDomain(s string) bool {
	if len(s) > 253 || !strings.Contains(s, ".") {
		return false
	}
	if _, err := netip.ParseAddr(s); err == nil {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if !validLabel(label, 63) {
			return false
		}
	}
	return true
}

func CanonicalIP(s string) (string, error) {
	addr, err := netip.ParseAddr(s)
	if err != nil || addr.Zone() != "" {
		return "", errors.New("demo: invalid IP")
	}
	return addr.Unmap().String(), nil
}

// BudgetIP shares one budget across an IPv6 /64 while preserving IPv4 address
// budgets. Keep CanonicalIP for the full creating address in abuse metadata.
func BudgetIP(s string) (string, error) {
	ip, err := CanonicalIP(s)
	if err != nil {
		return "", err
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return "", err
	}
	if addr.Is6() {
		return netip.PrefixFrom(addr, 64).Masked().String(), nil
	}
	return addr.String(), nil
}
