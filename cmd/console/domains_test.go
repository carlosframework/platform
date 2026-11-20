package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/registrar/openprovider"
	"github.com/carlosframework/platform/internal/registrar/registrartest"
	"github.com/carlosframework/platform/internal/zonehost/route53zones"
)

func domainTestEnv() map[string]string {
	return map[string]string{
		"CARLOS_OPENPROVIDER_URL":             "https://registrar.example/v1",
		"CARLOS_OPENPROVIDER_USERNAME":        "operator-test-user",
		"CARLOS_OPENPROVIDER_PASSWORD":        " secret-test-password ",
		"CARLOS_DOMAIN_DELEGATION_SET_ID":     "NTEST123",
		"CARLOS_DOMAIN_AWS_ACCESS_KEY_ID":     "ZONE_TEST_ACCESS",
		"CARLOS_DOMAIN_AWS_SECRET_ACCESS_KEY": " zone-test-secret/+== ",
		"CARLOS_DOMAIN_NAMESERVERS":           "ns1.dns.example, ns2.dns.example,ns3.dns.example,ns4.dns.example",
		"CARLOS_DOMAIN_CATALOG":               "../../internal/domainreg/testdata/catalog.json",
	}
}

func domainTestLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	output, flags, prefix := log.Writer(), log.Flags(), log.Prefix()
	log.SetOutput(&buf)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(output)
		log.SetFlags(flags)
		log.SetPrefix(prefix)
	})
	return &buf
}

func TestDomainBackendsAllOrNothing(t *testing.T) {
	for name := range domainTestEnv() {
		for _, missing := range []string{"", " \t\n"} {
			t.Run(name+fmt.Sprintf("/%q", missing), func(t *testing.T) {
				env := domainTestEnv()
				env[name] = missing
				logs := domainTestLog(t)
				r, z, a, c, err := domainBackends(func(k string) string { return env[k] },
					func(openprovider.Config) (registrar.Registrar, error) {
						t.Fatal("registrar constructor called with incomplete configuration")
						return nil, nil
					}, func(context.Context, route53zones.Config) (*route53zones.Host, error) {
						t.Fatal("zone constructor called with incomplete configuration")
						return nil, nil
					})
				if r != nil || z != nil || a != nil || c != nil || err != nil {
					t.Fatal("incomplete configuration must return only nils")
				}
				if strings.Count(logs.String(), "\n") != 1 || !strings.Contains(logs.String(), name) {
					t.Fatalf("want one line naming %s, got %q", name, logs.String())
				}
				for _, value := range domainTestEnv() {
					if strings.Contains(logs.String(), strings.TrimSpace(value)) {
						t.Fatal("missing-setting log contains a configuration value")
					}
				}
			})
		}
	}
	t.Run("all missing", func(t *testing.T) {
		logs := domainTestLog(t)
		r, z, a, c, err := domainBackends(func(string) string { return "" }, nil, nil)
		if r != nil || z != nil || a != nil || c != nil || err != nil {
			t.Fatal("unset configuration must return only nils")
		}
		if strings.Count(logs.String(), "\n") != 1 {
			t.Fatalf("want one log line, got %q", logs.String())
		}
		for name := range domainTestEnv() {
			if !strings.Contains(logs.String(), name) {
				t.Errorf("missing variable %s absent from log", name)
			}
		}
	})
}

func TestDomainBackendsSteeredWhenSteeringOn(t *testing.T) {
	for _, tc := range []struct {
		name, zone, apps, wantHost, wantZone string
	}{
		{name: "off", apps: "apps.example"},
		{name: "on", zone: " ZTEST123 ", apps: " Apps.Example ", wantHost: "edge.apps.example", wantZone: "ZTEST123"},
		{name: "invalid zone", zone: "not-a-zone", apps: "apps.example"},
		{name: "missing apps domain", zone: "ZTEST123"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CARLOS_STEERING_ZONE_ID", tc.zone)
			t.Setenv("PLATFORM_APPS_DOMAIN", tc.apps)
			env := domainTestEnv()
			wantR := registrartest.New()
			wantZ := &route53zones.Host{}
			registrarCalls, zoneCalls := 0, 0
			r, z, a, c, err := domainBackends(func(k string) string { return env[k] },
				func(cfg openprovider.Config) (registrar.Registrar, error) {
					registrarCalls++
					if cfg.BaseURL != env["CARLOS_OPENPROVIDER_URL"] || cfg.Username != env["CARLOS_OPENPROVIDER_USERNAME"] || cfg.Password != env["CARLOS_OPENPROVIDER_PASSWORD"] {
						t.Fatal("registrar configuration changed, including password whitespace")
					}
					return wantR, nil
				}, func(ctx context.Context, cfg route53zones.Config) (*route53zones.Host, error) {
					zoneCalls++
					if cfg.AccessKeyID != env["CARLOS_DOMAIN_AWS_ACCESS_KEY_ID"] || cfg.SecretAccessKey != env["CARLOS_DOMAIN_AWS_SECRET_ACCESS_KEY"] {
						t.Fatal("zone credentials changed, including secret whitespace")
					}
					if ctx == nil || ctx.Err() != nil {
						t.Fatal("zone constructor requires a live context")
					}
					if cfg.DelegationSetID != env["CARLOS_DOMAIN_DELEGATION_SET_ID"] || !reflect.DeepEqual(cfg.Nameservers, []string{"ns1.dns.example", "ns2.dns.example", "ns3.dns.example", "ns4.dns.example"}) {
						t.Fatalf("unexpected zone configuration: %+v", cfg)
					}
					if cfg.SteeringHost != tc.wantHost || cfg.SteeringZoneID != tc.wantZone {
						t.Fatalf("steering configuration: %+v", cfg)
					}
					return wantZ, nil
				})
			if err != nil || r != wantR || z != wantZ || c == nil || c.Version != "test-v1" || c.DailyCap != 10 || registrarCalls != 1 || zoneCalls != 1 {
				t.Fatalf("configured backends or catalog missing: %v", err)
			}
			if tc.wantHost == "" {
				if a != nil {
					t.Fatal("steering off must leave the static fallback available")
				}
			} else if a != wantZ.Steered() {
				t.Fatal("apex source must come from the constructed zone host")
			}
		})
	}
}

func TestDomainBackendsErrorNeverLeaksPassword(t *testing.T) {
	for _, stage := range []string{"registrar", "zones", "catalog"} {
		t.Run(stage, func(t *testing.T) {
			t.Setenv("CARLOS_STEERING_ZONE_ID", "")
			env := domainTestEnv()
			secret := env["CARLOS_OPENPROVIDER_PASSWORD"] + env["CARLOS_DOMAIN_AWS_ACCESS_KEY_ID"] + env["CARLOS_DOMAIN_AWS_SECRET_ACCESS_KEY"]
			logs := domainTestLog(t)
			if stage == "catalog" {
				env["CARLOS_DOMAIN_CATALOG"] = filepath.Join(t.TempDir(), secret)
			}
			r, z, a, c, err := domainBackends(func(k string) string { return env[k] },
				func(cfg openprovider.Config) (registrar.Registrar, error) {
					if stage == "registrar" {
						return nil, fmt.Errorf("constructor failed: %+v %s", cfg, secret)
					}
					return registrartest.New(), nil
				}, func(context.Context, route53zones.Config) (*route53zones.Host, error) {
					if stage == "zones" {
						return nil, fmt.Errorf("constructor failed: %s", secret)
					}
					return &route53zones.Host{}, nil
				})
			if r != nil || z != nil || a != nil || c != nil || (err != nil) != (stage == "catalog") {
				t.Fatal("only catalog errors are fatal; adapters leave buying off")
			}
			if stage != "catalog" && strings.Count(logs.String(), "\n") != 1 {
				t.Fatal("adapter failure must log one line")
			}
			for _, name := range []string{"CARLOS_OPENPROVIDER_PASSWORD", "CARLOS_DOMAIN_AWS_ACCESS_KEY_ID", "CARLOS_DOMAIN_AWS_SECRET_ACCESS_KEY"} {
				if strings.Contains(fmt.Sprintf("%+v", err)+logs.String(), strings.TrimSpace(env[name])) {
					t.Fatal("startup error leaked credentials")
				}
			}
		})
	}
}

func TestDomainBackendsInvalidCatalog(t *testing.T) {
	for _, contents := range []string{"{", `{"version":"bad"}`, `{"version":"v1","daily_cap":1,"tlds":{},"unknown":true}`} {
		t.Run(contents, func(t *testing.T) {
			env := domainTestEnv()
			path := filepath.Join(t.TempDir(), "catalog.json")
			if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
			env["CARLOS_DOMAIN_CATALOG"] = path
			// A bad catalog must fail before either constructor is called.
			r, z, a, c, err := domainBackends(func(k string) string { return env[k] }, nil, nil)
			if r != nil || z != nil || a != nil || c != nil || err == nil || !strings.Contains(err.Error(), "CARLOS_DOMAIN_CATALOG") {
				t.Fatalf("bad catalog must return a named startup error: %v", err)
			}
		})
	}
}

func TestDomainBackendsRejectsInvalidNameservers(t *testing.T) {
	t.Setenv("CARLOS_STEERING_ZONE_ID", "")
	for _, names := range []string{
		"ns1.dns.example,ns2.dns.example,ns3.dns.example",
		"ns1.dns.example,ns2.dns.example,ns3.dns.example,ns4.dns.example,ns5.dns.example",
		"ns1.dns.example,NS1.DNS.EXAMPLE.,ns3.dns.example,ns4.dns.example",
		"ns1.dns.example,,ns3.dns.example,ns4.dns.example",
		"ns1.dns.example,ns 2.dns.example,ns3.dns.example,ns4.dns.example",
	} {
		t.Run(names, func(t *testing.T) {
			env := domainTestEnv()
			logs := domainTestLog(t)
			env["CARLOS_DOMAIN_NAMESERVERS"] = names
			r, z, a, c, err := domainBackends(func(k string) string { return env[k] },
				func(openprovider.Config) (registrar.Registrar, error) { return registrartest.New(), nil },
				route53zones.New)
			if r != nil || z != nil || a != nil || c != nil || err != nil || !strings.Contains(logs.String(), "CARLOS_DOMAIN_NAMESERVERS") {
				t.Fatalf("invalid nameservers must fail without partial backends: %v", err)
			}
			if strings.Contains(logs.String(), names) {
				t.Fatal("startup error contains the invalid nameserver value")
			}
		})
	}
}

func TestDomainBuyingOffNoticeNamesHostClaim(t *testing.T) {
	if msg, off := domainBuyingHostClaimNotice(true); !off || !strings.Contains(msg, "CARLOS_HOST_CLAIM") {
		t.Errorf("host claims on: %q %v", msg, off)
	}
	if msg, off := domainBuyingHostClaimNotice(false); off {
		t.Errorf("host claims off: %q", msg)
	}
}
