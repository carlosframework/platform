// Package demo defines the anonymous demo admission contract.
package demo

import (
	"errors"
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
	Account, Fleet, Domain                   string
	CreatePerIPDay, CreateGlobalDay, MaxLive int
	BuildWorker                              bool
	BuildConcurrency                         int
	ToolchainDir                             string
}

func LoadConfig(getenv func(string) string) (Config, error) {
	c := Config{CreatePerIPDay: 30, CreateGlobalDay: 100, MaxLive: 20, BuildConcurrency: 1}
	for key, dst := range map[string]*bool{"CARLOS_DEMO_APPS": &c.Enabled, "CARLOS_DEMO_BUILD_WORKER": &c.BuildWorker} {
		switch getenv(key) {
		case "":
		case "1":
			*dst = true
		default:
			return Config{}, ErrConfig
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
				return Config{}, ErrConfig
			}
			*dst = n
		}
	}
	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

func (c Config) Validate() error {
	if c.CreatePerIPDay <= 0 || c.CreateGlobalDay <= 0 || c.MaxLive <= 0 || c.BuildConcurrency < 1 || c.BuildConcurrency > 4 {
		return ErrConfig
	}
	if !c.Enabled && !c.BuildWorker {
		return nil
	}
	if !validLabel(c.Account, 32) || !validLabel(c.Fleet, 32) || !ValidDomain(c.Domain) {
		return ErrConfig
	}
	if c.BuildWorker && !filepath.IsAbs(c.ToolchainDir) {
		return ErrConfig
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
