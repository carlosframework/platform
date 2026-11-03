package demo

import (
	"encoding/base64"
	"errors"
	"strings"
)

var ErrPolicy = errors.New("DEMO-POLICY")

// Descriptor carries public identity only. The console's apps row owns expiry.
type Descriptor struct {
	ID        string `json:"id"`
	Host      string `json:"host"`
	Lifetime  string `json:"lifetime"`
	ExpiresAt int64  `json:"expires_at"`
}

// ValidateBinding checks structure, not placement authority. Callers must also
// compare account, fleet and the host suffix with their configured demo values;
// Config.ValidateBinding does both. A name alone never grants demo authority.
func ValidateBinding(d Descriptor, account, app, host, lifetime, fleet string) error {
	name, domain, ok := strings.Cut(host, ".")
	id, err := base64.RawURLEncoding.DecodeString(d.ID)
	if err != nil || len(id) != 16 || base64.RawURLEncoding.EncodeToString(id) != d.ID || !ok || !ValidPublicName(name) || !ValidDomain(domain) || app != AppPrefix+name || d.Host != host || lifetime == "" || d.Lifetime != lifetime || d.ExpiresAt <= 0 || !validLabel(account, 32) || !validLabel(fleet, 32) {
		return ErrPolicy
	}
	return nil
}

func (c Config) ValidateBinding(d Descriptor, account, app, host, lifetime, fleet string) error {
	if err := ValidateBinding(d, account, app, host, lifetime, fleet); err != nil {
		return err
	}
	_, domain, _ := strings.Cut(host, ".")
	if account != c.Account || fleet != c.Fleet || domain != c.Domain {
		return ErrPolicy
	}
	return nil
}

// BoxConfig requires the explicit root-owned box switch. Console admission
// settings alone never change a box. Once enabled, the whole tuple is required.
func BoxConfig(getenv func(string) string) (Config, error) {
	switch getenv("CARLOS_DEMO_BOX") {
	case "":
		return Config{}, nil
	case "1":
	default:
		return Config{}, ErrConfig
	}
	c := Config{Account: getenv("CARLOS_DEMO_ACCOUNT"), Fleet: getenv("CARLOS_DEMO_FLEET"), Domain: getenv("CARLOS_DEMO_DOMAIN")}
	if !validLabel(c.Account, 32) || !validLabel(c.Fleet, 32) || !ValidDomain(c.Domain) {
		return Config{}, ErrConfig
	}
	return c, nil
}

func (c Config) BoxMode() bool { return c.Account != "" || c.Fleet != "" || c.Domain != "" }
