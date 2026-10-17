//go:build linux && rootrunner && realconsole

package host

import _ "embed"

// Built from cmd/console by scripts/plan14-console-root-runner.sh.
//
//go:embed plan14-console-runner.bin
var plan14EmbeddedConsole []byte

func init() { plan14ConsoleExecutable = plan14EmbeddedConsole }
