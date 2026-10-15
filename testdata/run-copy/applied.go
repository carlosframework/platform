package fixture

import "fmt"

func say(host, id string) string { return fmt.Sprintf("%s has no run %s", host, id) }

const usage = `usage: x
  run   run one command, somewhere`

// the box's agent stopped: in this comment only, which never counts.
// only in a comment
