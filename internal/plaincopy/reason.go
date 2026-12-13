// Package plaincopy holds the pure rules of the restore drill's daily
// plain-SQLite copy (plain-backup spec
// docs/superpowers/specs/2026-12-12-plain-backup-design.md, slice 1):
// what one attempt came to, and, in later tasks, the key, the date
// cursor, eligibility, the plan-file and verdict readers, and the
// object's metadata. The drill, the console and the box's alert rules
// share one vocabulary through it. dbverify imports it, so it must import
// nothing that reaches dbverify (dbreads, metrics and host all do).
package plaincopy

// Reason is what one plain-copy attempt came to, as the drill records it
// in a verdict's plain outcome (dbverify.PlainOutcome.LastAttempt) and
// prints it on the host's plain line (spec §4.8). OK and Exists are a
// copy; every other value is a reason none was made.
type Reason string

const (
	// OK: the drill uploaded today's copy.
	OK Reason = "ok"
	// Exists: today's copy was already there (the create-only PUT got
	// 412), which is success.
	Exists Reason = "exists"
	// Off: the box does not have daily copies switched on
	// (CARLOS_PLAIN_COPIES unset).
	Off Reason = "off"
	// Scope: the host is outside slice 1 (spec §2): its route or record
	// is not one this slice copies.
	Scope Reason = "scope"
	// HA: a high-availability instance, which slice 1 does not copy.
	HA Reason = "ha"
	// Claims: the box runs with host claims on, where the copy's lifetime
	// check cannot run.
	Claims Reason = "claims"
	// Trashed: the app has a trash marker.
	Trashed Reason = "trashed"
	// Plan: the account's plan decision gives no copy, or could not be
	// read freshly.
	Plan Reason = "plan"
	// BucketUnverified: the box's data bucket has no current operator
	// verdict.
	BucketUnverified Reason = "bucket_unverified"
	// TooLarge: the restored file is over the 4 GiB cap.
	TooLarge Reason = "too_large"
	// RecordChanged: the final check found the instance moved, recreated
	// or deleted since the drill's bracket, so nothing was uploaded.
	RecordChanged Reason = "record_changed"
	// PutFailed: the upload failed. The only reason that counts toward
	// the failure streak (dbverify.PlainOutcome.FailedDays).
	PutFailed Reason = "put_failed"
	// NotSafe: the restored file was not in a state safe to upload (it
	// still had a non-empty WAL beside it). Not a failed day, and it does
	// not raise plain_behind.
	NotSafe Reason = "not_safe"
)
