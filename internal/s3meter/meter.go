// Package s3meter counts the S3 requests this process makes, by operation
// and by key class, so the process can report what it really costs (spec
// 2026-11-27-s3-polling-3 §3.3, "Process counter").
//
// The count is taken in SDK middleware on the S3 client, not by wrapping a
// store interface: pagination, SDK retries and every store opened per loop
// land in the same process-wide totals, and the stores' optional
// capabilities are untouched. Each attempt is counted, because S3 bills each
// attempt.
//
// The meter is on every S3 client built with NewFromConfig: s3compat.Options()
// installs it, the NewFromConfig clients that do not go through s3compat add
// Option() themselves, and the lease hands it to Litestream's replica client
// through its ClientOptions (TestEveryS3ClientIsMetered holds the line).
// Clients built with s3.New are not metered. This package is a leaf: it
// must not import s3compat or release, which import it.
package s3meter

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go/middleware"
)

// Class groups keys by what they hold in the deployment bucket.
type Class string

const (
	ClassSlots    Class = "slots"    // control/host-incarnations/
	ClassApps     Class = "apps"     // apps/
	ClassAccounts Class = "accounts" // accounts/
	ClassMetrics  Class = "metrics"  // metrics/
	ClassControl  Class = "control"  // the rest of control/
	ClassOther    Class = "other"    // everything else, and multi-key requests
)

// classes is the order Line prints them in.
var classes = []Class{ClassSlots, ClassApps, ClassAccounts, ClassMetrics, ClassControl, ClassOther}

// ClassOf is the class of an object key or listing prefix.
func ClassOf(key string) Class {
	switch {
	case strings.HasPrefix(key, "control/host-incarnations/"):
		return ClassSlots
	case strings.HasPrefix(key, "control/"):
		return ClassControl
	case strings.HasPrefix(key, "apps/"):
		return ClassApps
	case strings.HasPrefix(key, "accounts/"):
		return ClassAccounts
	case strings.HasPrefix(key, "metrics/"):
		return ClassMetrics
	}
	return ClassOther
}

type classOp struct {
	class Class
	op    string
}

// The counters: operation name -> *atomic.Uint64, and classOp ->
// *atomic.Uint64. Entries are created on first use and never removed, so a
// counter is only ever swapped to zero, never lost under a racing Add.
var ops, byClass sync.Map

func counter(m *sync.Map, k any) *atomic.Uint64 {
	if c, ok := m.Load(k); ok {
		return c.(*atomic.Uint64)
	}
	c, _ := m.LoadOrStore(k, new(atomic.Uint64))
	return c.(*atomic.Uint64)
}

// Snapshot is the counts since the last Take, by operation name (GetObject,
// HeadObject, ListObjectsV2, PutObject, DeleteObject, ...). Zero counts
// are left out, so a missing entry reads as 0.
type Snapshot struct {
	Ops     map[string]uint64
	ByClass map[Class]map[string]uint64
}

// Take returns the counts and resets them. Each counter is read and zeroed
// atomically, so a request is counted in exactly one Take; the snapshot as a
// whole is not a single instant.
func Take() Snapshot { return read(true) }

// Peek returns the counts without resetting them.
func Peek() Snapshot { return read(false) }

func read(reset bool) Snapshot {
	load := func(c *atomic.Uint64) uint64 {
		if reset {
			return c.Swap(0)
		}
		return c.Load()
	}
	s := Snapshot{Ops: map[string]uint64{}, ByClass: map[Class]map[string]uint64{}}
	ops.Range(func(k, v any) bool {
		if n := load(v.(*atomic.Uint64)); n > 0 {
			s.Ops[k.(string)] = n
		}
		return true
	})
	byClass.Range(func(k, v any) bool {
		if n := load(v.(*atomic.Uint64)); n > 0 {
			co := k.(classOp)
			if s.ByClass[co.class] == nil {
				s.ByClass[co.class] = map[string]uint64{}
			}
			s.ByClass[co.class][co.op] = n
		}
		return true
	})
	return s
}

// verbs maps operation names to the request kinds Line reports. Anything
// not named here is "other".
var verbs = map[string]string{
	"GetObject":          "GET",
	"HeadObject":         "HEAD",
	"ListObjectsV2":      "LIST",
	"ListObjects":        "LIST",
	"ListObjectVersions": "LIST",
	"PutObject":          "PUT",
	"DeleteObject":       "DELETE",
	"DeleteObjects":      "DELETE",
}

// Line is the snapshot as one log line: requests by kind, then GET+HEAD
// per key class (reads are what the bill is made of).
func (s Snapshot) Line() string {
	kinds := map[string]uint64{}
	for op, n := range s.Ops {
		v, ok := verbs[op]
		if !ok {
			v = "other"
		}
		kinds[v] += n
	}
	var b strings.Builder
	fmt.Fprintf(&b, "s3 requests: GET %d HEAD %d LIST %d PUT %d DELETE %d other %d (",
		kinds["GET"], kinds["HEAD"], kinds["LIST"], kinds["PUT"], kinds["DELETE"], kinds["other"])
	for i, c := range classes {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%s %d", c, s.ByClass[c]["GetObject"]+s.ByClass[c]["HeadObject"])
	}
	b.WriteString(")")
	return b.String()
}

// LogEvery logs Take().Line() once per interval until ctx ends, so each
// line is the requests made since the one before. An interval without
// requests still logs its line of zeros.
func LogEvery(ctx context.Context, every time.Duration, logf func(string, ...any)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			logf("%s", Take().Line())
		}
	}
}

const (
	classifyID = "carlosS3MeterClassify"
	countID    = "carlosS3MeterCount"
)

// Option adds the meter to an S3 client. Applying it twice to one client
// counts once.
func Option() func(*awss3.Options) {
	return func(o *awss3.Options) {
		o.APIOptions = append(o.APIOptions, addMeter)
	}
}

func addMeter(stack *middleware.Stack) error {
	if _, ok := stack.Finalize.Get(countID); ok {
		return nil
	}
	if err := stack.Initialize.Add(classify, middleware.After); err != nil {
		return err
	}
	// After the SDK's retry loop, so it runs once per attempt.
	return stack.Finalize.Insert(count, "Retry", middleware.After)
}

type classKey struct{}

// classify reads the key class from the operation's input, before the
// retry loop, and leaves it on the stack for count.
var classify = middleware.InitializeMiddlewareFunc(classifyID,
	func(ctx context.Context, in middleware.InitializeInput, next middleware.InitializeHandler) (
		middleware.InitializeOutput, middleware.Metadata, error,
	) {
		return next.HandleInitialize(middleware.WithStackValue(ctx, classKey{}, classOfInput(in.Parameters)), in)
	})

func classOfInput(params any) Class {
	switch p := params.(type) {
	case *awss3.GetObjectInput:
		return ClassOf(aws.ToString(p.Key))
	case *awss3.HeadObjectInput:
		return ClassOf(aws.ToString(p.Key))
	case *awss3.PutObjectInput:
		return ClassOf(aws.ToString(p.Key))
	case *awss3.DeleteObjectInput:
		return ClassOf(aws.ToString(p.Key))
	case *awss3.ListObjectsV2Input:
		return ClassOf(aws.ToString(p.Prefix))
	case *awss3.ListObjectVersionsInput:
		return ClassOf(aws.ToString(p.Prefix))
	}
	// DeleteObjectsInput (many keys) and every bucket-level call.
	return ClassOther
}

var count = middleware.FinalizeMiddlewareFunc(countID,
	func(ctx context.Context, in middleware.FinalizeInput, next middleware.FinalizeHandler) (
		middleware.FinalizeOutput, middleware.Metadata, error,
	) {
		op := awsmiddleware.GetOperationName(ctx)
		class, _ := middleware.GetStackValue(ctx, classKey{}).(Class)
		if class == "" {
			class = ClassOther
		}
		counter(&ops, op).Add(1)
		counter(&byClass, classOp{class, op}).Add(1)
		return next.HandleFinalize(ctx, in)
	})
