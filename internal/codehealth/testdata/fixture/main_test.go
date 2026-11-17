package main

import (
	"log"
	"testing"
	"time"
	tm "time"
)

func sleep(time.Duration) {}

func TestSleeps(t *testing.T) {
	time.Sleep(time.Millisecond) // counted
	tm.Sleep(time.Millisecond)   // counted, through the alias
	sleep(time.Millisecond)      // not time's
	if false {
		log.Fatal("a test file: not counted as fatal")
	}
}
