package host

import (
	"strings"
	"testing"
)

func TestHostClaimParkedTmpfiles(t *testing.T) {
	line := "d /data/.parked 2770 " + serviceUser + " " + serviceUser + " -\n"
	if strings.Count(tmpfilesConf, line) != 1 {
		t.Fatal("parked directory missing or duplicated")
	}
}
