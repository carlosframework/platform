package console

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
)

// The Environments section is the first console surface for the config
// bundles themselves. Until it existed the ladder showed which environment a
// route was wired to, and nothing showed what the environments WERE.

func TestSettingsPageShowsEnvironments(t *testing.T) {
	ctx := context.Background()
	fx := newConsoleFixture(t)
	freshApp(t, fx, "sprout")

	// A bundle with one plain var and one sealed one. The envelope is opaque
	// to appconfig at set time, so it needs no real key here.
	if _, err := appconfig.ApplyEnvironment(ctx, fx.rel, release.OpsAccount, "sprout", "acme",
		map[string]appconfig.Var{
			"APP_ORIGIN":   {Kind: "env", Value: "https://acme.example.com"},
			"ACME_API_KEY": {Kind: "secret", Envelope: "sealed-envelope-bytes"},
		}, nil); err != nil {
		t.Fatal(err)
	}
	// ...and a store of its own, provisioned, which nothing reads.
	rec := &objstore.Record{
		Declared:    &objstore.Declared{EnvPrefix: "CARLOS_STORE", At: time.Now(), By: "member@example.com"},
		Grant:       &objstore.GrantBlock{Backend: "mem", Bucket: "carlos-bab-sprout-acme", Source: objstore.GrantSourceOperator, At: time.Now(), By: "op"},
		Provisioned: &objstore.Provisioned{Bucket: "carlos-bab-sprout-acme", Region: "eu-west-1", IAMUser: "u", KeyID: "K", At: time.Now()},
	}
	if _, err := objstore.PutIn(ctx, fx.rel, release.OpsAccount, "sprout", "acme", rec, ""); err != nil {
		t.Fatal(err)
	}

	c := signInPaul(t, fx)
	status, _, body := get(t, c, fx.u("/apps/sprout/settings/environments"))
	if status != http.StatusOK {
		t.Fatalf("environments page = %d:\n%s", status, body)
	}
	for _, want := range []string{
		"acme",                     // the bundle
		"APP_ORIGIN",               // a name it sets
		"https://acme.example.com", // and an ordinary setting's value (spec "What")
		"ACME_API_KEY",             // including the sealed one, by name
		"carlos-bab-sprout-acme",   // the store that belongs to it
		"No host is listed for this environment.", // nothing is bound to it
		"no instance reads it",                    // ...so the bucket is billing for nobody
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("the environments section is missing %q:\n%s", want, body)
		}
	}
	// A secret is its name and "Sealed", never its envelope: no page
	// renders a stored envelope.
	if strings.Contains(body, "sealed-envelope-bytes") {
		t.Fatalf("the environments section printed a sealed envelope:\n%s", body)
	}
}

// An app with no config at all still gets its All environments card, with
// the add row, so the first setting can be added here.
func TestSettingsPageEnvironmentsEmptyState(t *testing.T) {
	fx := newConsoleFixture(t)
	freshApp(t, fx, "bare")
	c := signInPaul(t, fx)

	status, _, body := get(t, c, fx.u("/apps/bare/settings/environments"))
	if status != http.StatusOK {
		t.Fatalf("environments page = %d:\n%s", status, body)
	}
	for _, want := range []string{`<h3 class="envhead">All environments</h3>`, `name="add.default.name"`, `name="ver.default" value="absent"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("empty state missing %q:\n%s", want, body)
		}
	}
}
