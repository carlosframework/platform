//go:build !linux

package host

import "errors"

// agentSubtreeOthers reads cgroupfs, which only linux has; root's control
// service runs on linux alone, so elsewhere the rail fails closed.
func agentSubtreeOthers(string, string) (string, error) {
	return "", errors.New("the agent's cgroup is a linux cgroup feature")
}
