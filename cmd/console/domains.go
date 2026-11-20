package main

import (
	"context"
	"errors"
	"log"
	"strings"

	"github.com/carlosframework/platform/internal/domainreg"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/registrar/openprovider"
	"github.com/carlosframework/platform/internal/steering"
	"github.com/carlosframework/platform/internal/zonehost"
	"github.com/carlosframework/platform/internal/zonehost/route53zones"
)

// domainBuyingHostClaimNotice is the one boot line saying why domain
// buying is off on a console whose domain backends are configured (the
// only caller is domainBackends' success path): the console runs no
// purchase path with host claims on.
func domainBuyingHostClaimNotice(hostClaim bool) (string, bool) {
	if !hostClaim {
		return "", false
	}
	return "console: domain buying is off; CARLOS_HOST_CLAIM is on", true
}

// domainBackends leaves buying off until every required setting is present.
// Catalog errors stop startup; adapter errors leave buying off.
// Errors name the setting or adapter, never configuration values
// or wrapped provider errors, which may contain credentials.
func domainBackends(
	getenv func(string) string,
	newRegistrar func(openprovider.Config) (registrar.Registrar, error),
	newZones func(context.Context, route53zones.Config) (*route53zones.Host, error),
) (registrar.Registrar, zonehost.Host, zonehost.ApexSource, *domainreg.Catalog, error) {
	values := make(map[string]string)
	var missing []string
	for _, name := range []string{
		"CARLOS_OPENPROVIDER_URL",
		"CARLOS_OPENPROVIDER_USERNAME",
		"CARLOS_OPENPROVIDER_PASSWORD",
		"CARLOS_DOMAIN_DELEGATION_SET_ID",
		"CARLOS_DOMAIN_AWS_ACCESS_KEY_ID",
		"CARLOS_DOMAIN_AWS_SECRET_ACCESS_KEY",
		"CARLOS_DOMAIN_NAMESERVERS",
		"CARLOS_DOMAIN_CATALOG",
	} {
		value := getenv(name)
		if strings.TrimSpace(value) == "" {
			missing = append(missing, name)
		}
		if name != "CARLOS_OPENPROVIDER_PASSWORD" && name != "CARLOS_DOMAIN_AWS_SECRET_ACCESS_KEY" {
			value = strings.TrimSpace(value)
		}
		values[name] = value
	}
	if len(missing) != 0 {
		log.Printf("console: domain buying is off; missing %s", strings.Join(missing, ", "))
		return nil, nil, nil, nil, nil
	}
	catalog, err := domainreg.LoadCatalog(values["CARLOS_DOMAIN_CATALOG"])
	if err != nil {
		return nil, nil, nil, nil, errors.New("console: cannot load CARLOS_DOMAIN_CATALOG; check the file and catalog format")
	}
	r, err := newRegistrar(openprovider.Config{
		BaseURL:  values["CARLOS_OPENPROVIDER_URL"],
		Username: values["CARLOS_OPENPROVIDER_USERNAME"],
		Password: values["CARLOS_OPENPROVIDER_PASSWORD"],
	})
	if err != nil || r == nil {
		log.Print("console: cannot construct domain registrar; check CARLOS_OPENPROVIDER_URL, CARLOS_OPENPROVIDER_USERNAME and CARLOS_OPENPROVIDER_PASSWORD")
		return nil, nil, nil, nil, nil
	}
	nameservers := strings.Split(values["CARLOS_DOMAIN_NAMESERVERS"], ",")
	for i := range nameservers {
		nameservers[i] = strings.TrimSpace(nameservers[i])
	}
	cfg := route53zones.Config{
		AccessKeyID:     values["CARLOS_DOMAIN_AWS_ACCESS_KEY_ID"],
		SecretAccessKey: values["CARLOS_DOMAIN_AWS_SECRET_ACCESS_KEY"],
		DelegationSetID: values["CARLOS_DOMAIN_DELEGATION_SET_ID"],
		Nameservers:     nameservers,
		SteeringHost:    steeringHost(),
	}
	if cfg.SteeringHost != "" {
		cfg.SteeringZoneID = steering.SteeringZoneID()
	}
	z, err := newZones(context.Background(), cfg)
	if err != nil || z == nil {
		log.Print("console: cannot construct domain zone host; check CARLOS_DOMAIN_DELEGATION_SET_ID, CARLOS_DOMAIN_NAMESERVERS, CARLOS_DOMAIN_AWS_ACCESS_KEY_ID, CARLOS_DOMAIN_AWS_SECRET_ACCESS_KEY and AWS configuration")
		return nil, nil, nil, nil, nil
	}
	var apex zonehost.ApexSource
	if cfg.SteeringHost != "" {
		apex = z.Steered()
	}
	if msg, off := domainBuyingHostClaimNotice(hostClaimEnabled(getenv)); off {
		log.Print(msg)
	}
	return r, z, apex, catalog, nil
}
