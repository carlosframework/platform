//go:build !linux

package cgroup

import "os"

// No cgroup is ever killed off linux (Cleanup is unsupported there), so no
// start has a killed cgroup to make fresh (recreate_linux.go).
func (m *Manager) freshen(string, string) error { return nil }

func removeEmptyDir(path string) error { return os.Remove(path) }

func (m *Manager) seedKilled() {}
