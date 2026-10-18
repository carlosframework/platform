//go:build linux && rootrunner && activationconsole

package host

import _ "embed"

//go:embed activation-console-runner.bin
var activationConsoleBinary []byte

//go:embed activation-carlos-runner.bin
var activationCarlosBinary []byte

//go:embed activation-carlos-old-runner.bin
var activationCarlosOldBinary []byte

func init() {
	activationConsoleImage = activationConsoleBinary
	activationCarlosImage = activationCarlosBinary
	activationCarlosOldImage = activationCarlosOldBinary
}
