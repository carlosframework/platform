package main

import (
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/carlosframework/platform/internal/release"
)

// storeWriteCredentialsOn reads CARLOS_STORE_WRITE_CREDENTIALS (store write
// credential spec, 2026-11-25, §8). It is the console's half of the
// region-host module's store_write_credentials grant: set it only where that
// grant is applied, or every mint fails at STS.
//
// Refused, as CARLOS_STORE_VERSIONING is, for a value that is neither on nor
// off, without a store backend, and with CARLOS_STORE_ENDPOINT: the store
// users are AWS IAM users even then, and an AWS STS session would mean
// nothing to another S3 server.
func storeWriteCredentialsOn(getenv func(string) string) (bool, error) {
	switch v := strings.TrimSpace(getenv("CARLOS_STORE_WRITE_CREDENTIALS")); v {
	case "", "0":
		return false, nil
	case "1":
	default:
		return false, fmt.Errorf("CARLOS_STORE_WRITE_CREDENTIALS %q is not a value this build knows: set 1 to turn it on, or leave it unset", v)
	}
	if strings.TrimSpace(getenv("CARLOS_STORE_BACKEND")) == "" {
		return false, errors.New("CARLOS_STORE_WRITE_CREDENTIALS=1 is set: also set CARLOS_STORE_BACKEND (there are no object stores on this deployment to write to)")
	}
	if strings.TrimSpace(getenv("CARLOS_STORE_ENDPOINT")) != "" {
		return false, errors.New("CARLOS_STORE_WRITE_CREDENTIALS=1 is set with CARLOS_STORE_ENDPOINT: write credentials need AWS S3 and STS. Unset one of them")
	}
	return true, nil
}

// logConsoleCapabilities names what this console build knows, at boot. It
// is also what keeps release.ConsoleStoreWritersCapability and
// release.ConsoleProcessSizesCapability in the binary's bytes, which is how
// an adopting box tells this build from one that predates store writers or
// process sizes (release/consolefloor.go).
func logConsoleCapabilities() {
	log.Printf("console: capabilities: %s %s", release.ConsoleStoreWritersCapability, release.ConsoleProcessSizesCapability)
}
