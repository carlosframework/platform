// Package fileacl reports whether an open file carries an extended access
// control list: entries beyond its owner, group and other mode bits that can
// grant another account access the mode does not show. On macOS an ACL is
// evaluated before the mode bits, so a 0600 file can still be readable by
// someone else (devbox mode's env file, #488).
//
// Linux is not covered and needs no cover for a mode check: with a POSIX
// ACL, the group bits of st_mode are the ACL's mask, which bounds every
// named user and group entry, so a mode with no group or other bits leaves
// those entries no access. Elsewhere Extended reports none.
//
// There is no cgo. On darwin the package calls acl_get_fd(3),
// acl_get_entry(3) and acl_free(3) in libSystem the way golang.org/x/sys/unix
// calls libc, as internal/launchd does.
package fileacl
