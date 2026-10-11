package fixture

// Not compiled: testdata is ignored by the go tool.

import "fmt"

func region(r string) string {
	return fmt.Sprintf("region %q is not one of this app's regions", r)
}

func zone(z string) string {
	return fmt.Sprintf("zone %s is not one of this region's zones", z)
}
