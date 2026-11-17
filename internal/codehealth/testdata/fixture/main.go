// The root package's production code: what the fatal metric counts.
package main

import (
	"log"
	lg "log"
	"os"
	"time"
)

// exit is a seam. The reference to os.Exit counts, at package level.
var exit = os.Exit

type logger struct{}

// Fatal is not log's, so it is not counted.
func (logger) Fatal(string) {}

func main() {
	log.Fatal("counted")
	lg.Fatalf("counted through the alias %d", 1)
	log.New(os.Stderr, "", 0).Fatalln("(*log.Logger).Fatalln, counted")
	os.Exit(2)
	logger{}.Fatal("not log's")
	_ = "log.Fatal in a string is not a call"
	// log.Fatal in a comment is not a call.
	log.Print("not fatal")
	run()
}

func run() {
	log.Fatal("one")
	log.Fatal("two")
	time.Sleep(time.Millisecond) // a sleep in production code: not counted
}
