//go:build linux && rootrunner && realwoodstar

package host

import _ "embed"

//go:embed plan14-woodstar-runner.bin
var plan14EmbeddedWoodstar []byte

func init() { plan14WoodstarExecutable = plan14EmbeddedWoodstar }
