//go:build !linux

package host

func consumeGroupAction(string, string, int) error { return errGroupMaintenance }

func checkGroupMaintenanceDirectory(string, int) error { return errGroupMaintenance }
