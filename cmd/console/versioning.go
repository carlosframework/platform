package main

import (
	"errors"
	"fmt"
	"strings"
)

// storeVersioningOn reads CARLOS_STORE_VERSIONING (store versioning spec
// §8.1). It is the console's half of the region-host module's
// store_versioning grant: set it only where that grant is applied, or every
// versioning call the console makes is refused by IAM.
//
// A value that is neither on nor off is refused, as CARLOS_STORE_CONVERSION
// is: read as off, a typo would leave a deployment refusing versioning its
// operator turned on. On is refused without a store backend (there is
// nothing to version), and with CARLOS_STORE_ENDPOINT set: on an
// S3-compatible backend the store users are still AWS IAM users, so nothing
// on the bucket's own server would keep a store credential from deleting a
// version, and versioning there would promise a protection it cannot give.
func storeVersioningOn(getenv func(string) string) (bool, error) {
	switch v := strings.TrimSpace(getenv("CARLOS_STORE_VERSIONING")); v {
	case "", "0":
		return false, nil
	case "1":
	default:
		return false, fmt.Errorf("CARLOS_STORE_VERSIONING %q is not a value this build knows: set 1 to turn it on, or leave it unset", v)
	}
	if strings.TrimSpace(getenv("CARLOS_STORE_BACKEND")) == "" {
		return false, errors.New("CARLOS_STORE_VERSIONING=1 is set: also set CARLOS_STORE_BACKEND (there are no object stores on this deployment to version)")
	}
	if strings.TrimSpace(getenv("CARLOS_STORE_ENDPOINT")) != "" {
		return false, errors.New("CARLOS_STORE_VERSIONING=1 is set with CARLOS_STORE_ENDPOINT: store versioning works only on AWS S3, where IAM keeps a store's own credential from deleting its versions. Unset one of them")
	}
	return true, nil
}
