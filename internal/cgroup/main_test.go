package cgroup

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	RunShimIfRequested()
	os.Exit(m.Run())
}
