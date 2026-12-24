package media

import (
	"context"
	"errors"
	"time"
)

// RunRequest is one execution to start: one task, its payload and its
// overrides.
type RunRequest struct {
	Execution    string
	Class        ClassKey
	Payload      []byte // JSON of Payload
	Progress     string // Transfers.Progress, for ProgressEnv; "" for none
	DeadlineS    int64
	GrantExpiry  time.Time
	EphemeralGiB int
}

// Task is what ECS reports about one task.
type Task struct {
	ARN, StartedBy, StopCode string
	Stopped                  bool
	StartedAt, StoppedAt     time.Time // zero when ECS has none
	CodecExit, DeadlineExit  *int
}

// Rejected is a definitive launch refusal: no task was created.
type Rejected struct {
	Retryable bool
	Reason    string
}

func (r *Rejected) Error() string {
	if r.Retryable {
		return "engine rejected the launch (retryable): " + r.Reason
	}
	return "engine rejected the launch: " + r.Reason
}

// Misconfigured is a task definition revision the refusal gate refuses
// (spec §5.5): Check names the first check it failed.
type Misconfigured struct{ Revision, Check string }

func (m *Misconfigured) Error() string {
	return "engine revision " + m.Revision + " refused: " + m.Check
}

// Engine runs executions. Plan 3 implements it over ECS.
type Engine interface {
	// Run starts one task. A *Rejected error means no task was created;
	// any other error is ambiguous and the row goes to recovery.
	Run(ctx context.Context, req RunRequest) (arn string, err error)
	Describe(ctx context.Context, arns []string) (found []Task, missing []string, err error)
	// ListByStartedBy lists the RUNNING and STOPPED tasks, describes them,
	// and answers the one whose startedBy is execution.
	ListByStartedBy(ctx context.Context, execution string) (Task, bool, error)
	Stop(ctx context.Context, arn, reason string) error
	// CheckRevision answers nil or *Misconfigured for the class's current
	// task definition revision.
	CheckRevision(ctx context.Context, class ClassKey) error
}

// Errors the Grants interface answers.
var (
	ErrNotFound       = errors.New("media: object not found")
	ErrDenied         = errors.New("media: object access denied")
	ErrResultTooLarge = errors.New("media: result object too large")
)

// ObjectHead is a HEAD's answer. ETag is unquoted.
type ObjectHead struct {
	Size int64
	ETag string
}

// OutputFile is one output to grant a PUT for.
type OutputFile struct{ Name, ContentType string }

// GrantRequest names one execution's transfers.
type GrantRequest struct {
	Bucket, SourceKey, SourceETag, OutputPrefix, Execution string
	Outputs                                                []OutputFile
}

// Grants is object access for conversion. Plan 3 implements it over S3.
type Grants interface {
	// Head is the conversion role's HEAD: ErrNotFound, or ErrDenied (an
	// infected object lands here).
	Head(ctx context.Context, bucket, key string) (ObjectHead, error)
	// Grant presigns one execution's five transfers, and its progress
	// object's, with the conversion role and answers them and their expiry.
	Grant(ctx context.Context, r GrantRequest) (Transfers, time.Time, error)
	// ReadResult reads the result object with the console's role, bounded
	// to MaxResultBytes: ErrNotFound, ErrResultTooLarge.
	ReadResult(ctx context.Context, execution string) ([]byte, error)
	// ReadProgress reads the progress object with the console's role, at
	// most a little over MaxProgressBytes: ErrNotFound.
	ReadProgress(ctx context.Context, execution string) ([]byte, error)
	// DeleteResult deletes the result object; absent is success.
	DeleteResult(ctx context.Context, execution string) error
	// DeleteOutputs deletes outputs with the console's role; absent is
	// success.
	DeleteOutputs(ctx context.Context, bucket string, keys []string) error
}

// ImageInfo describes the engine image a deployment runs.
type ImageInfo struct {
	Digest  string `json:"digest"`
	BuiltAt string `json:"built_at"` // RFC 3339
	FFmpeg  string `json:"ffmpeg"`
}
