package main

import (
	"log"
	"os"

	"github.com/carlosframework/platform/internal/console"
)

// shareSettings reads the public shares settings (console.ParseShareSettings)
// and stops the boot on a value it cannot read, as reservePlatformDomains
// does: a typo in a setting that limits abuse must not run the console with
// the default instead.
func shareSettings() console.ShareSettings {
	c, err := console.ParseShareSettings(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	return c
}
