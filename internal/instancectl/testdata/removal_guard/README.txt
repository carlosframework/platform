Fixtures for TestRootfsRemovalGuardFixtures (rootfs_removal_guard_test.go):
each file is parsed alone, never built, and must produce the problems the
test lists for it, or none (clean.go). The function names mirror the real
owners so the owner rules apply.
