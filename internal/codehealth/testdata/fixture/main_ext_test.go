package main_test

import (
	"testing"
	"time"
)

// An external test package's sleeps count under "._test".
func TestExternal(t *testing.T) {
	time.Sleep(time.Millisecond)
}
