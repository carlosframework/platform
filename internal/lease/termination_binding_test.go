package lease

import (
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/hafresh"
)

func TestTerminationAcquireBinding(t *testing.T) {
	self := hafresh.Self{Ref: "survivor", IID: "i-0123456789abcdef0", Account: "111122223333", Region: "eu-west-1"}
	e := boxid.Evidence{Box: "dead", Cloud: boxid.Cloud{InstanceID: "i-1123456789abcdef0", Account: self.Account, Region: self.Region}}
	v := hafresh.View{ETag: "lock", Lock: hafresh.Lock{Owner: hafresh.OwnerFor(hafresh.Self{Ref: e.Box, IID: e.Cloud.InstanceID}, 1, true), ExpiresAt: time.Unix(1, 0)}}
	for _, tc := range []struct {
		name, bucket, region, current string
		absent                        bool
		want                          bool
	}{
		{"bound", "data", self.Region, "life", false, true},
		{"recreated", "data", self.Region, "new-life", false, false},
		{"bucket", "deployment", self.Region, "life", false, false},
		{"region", "data", "us-east-1", "life", false, false},
		{"absent", "data", self.Region, "life", true, false},
	} {
		v.Absent = tc.absent
		if got := TerminationAcquireBindingValid(v, self, e, tc.bucket, "data", tc.region, "life", tc.current); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}
