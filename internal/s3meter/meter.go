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
//
// The line also splits LISTs and PUTs by a finer class (FineClassOf, and
// data for a bucket other than the deployment bucket the process registers
// with SetDeploymentBucket), and counts a labelled client's requests apart
// (Label: the lease's Litestream client), so the Tier 1 costs show by
// cause (spec 2026-11-28-s3-polling-5-tier1 §3.7).
package s3meter

import (
	"context"
	"fmt"
	"maps"
	"slices"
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

// The finer classes FineClassOf and the meter add. ClassOf never returns
// them.
const (
	ClassAppsFlat    Class = "apps-flat"    // a flat listing of exactly apps/
	ClassAppsRecords Class = "apps-records" // apps/<account>/<app>/instances/ and sidecars/
	ClassAppsConfig  Class = "apps-config"  // apps/<account>/<app>/instances-config/
	ClassAppsLogs    Class = "apps-logs"    // apps/<account>/<app>/logs/ and errors/
	ClassDBReads     Class = "dbreads"      // db-reads/
	ClassData        Class = "data"         // any key in a bucket other than the deployment bucket
)

// classes is the order Line prints the GET+HEAD group in, and fineClasses
// the order of the lists and puts groups.
var (
	classes     = []Class{ClassSlots, ClassApps, ClassAccounts, ClassMetrics, ClassControl, ClassOther}
	fineClasses = []Class{
		ClassSlots, ClassApps, ClassAppsFlat, ClassAppsRecords, ClassAppsConfig, ClassAppsLogs,
		ClassAccounts, ClassMetrics, ClassControl, ClassDBReads, ClassData, ClassOther,
	}
)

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

// FineClassOf is the class of an object key or listing prefix in the
// deployment bucket, with apps/ split by what lies below an app and
// db-reads/ on its own. delimiter is the listing's ("" for a flat
// listing): a flat listing of exactly apps/ is apps-flat. Called for an
// object key, it can return apps-flat only for the key apps/ itself, which
// the caller must count as apps (classOfInput does).
func FineClassOf(key, delimiter string) Class {
	if strings.HasPrefix(key, "db-reads/") {
		return ClassDBReads
	}
	if c := ClassOf(key); c != ClassApps {
		return c
	}
	if key == "apps/" && delimiter == "" {
		return ClassAppsFlat
	}
	// apps/<account>/<app>/<rest>
	parts := strings.SplitN(key, "/", 4)
	if len(parts) < 4 {
		return ClassApps
	}
	rest := parts[3]
	switch {
	case strings.HasPrefix(rest, "instances/"), strings.HasPrefix(rest, "sidecars/"):
		return ClassAppsRecords
	case strings.HasPrefix(rest, "instances-config/"):
		return ClassAppsConfig
	case strings.HasPrefix(rest, "logs/"), strings.HasPrefix(rest, "errors/"):
		return ClassAppsLogs
	}
	return ClassApps
}

// coarse is the ClassOf class a fine class falls in, for the GET+HEAD
// group, which keeps the classes it had before the finer ones.
func coarse(c Class) Class {
	switch c {
	case ClassAppsFlat, ClassAppsRecords, ClassAppsConfig, ClassAppsLogs:
		return ClassApps
	case ClassDBReads, ClassData:
		return ClassOther
	}
	return c
}

// deploymentBucket is the bucket SetDeploymentBucket registered: a string.
var deploymentBucket atomic.Value

// SetDeploymentBucket registers the process's deployment bucket, once at
// start: a request to any other bucket is class data. Empty means unknown,
// and nothing is classed as data.
func SetDeploymentBucket(name string) { deploymentBucket.Store(name) }

type classOp struct {
	class Class
	op    string
}

// The counters: operation name -> *atomic.Uint64, and classOp ->
// *atomic.Uint64. Entries are created on first use and never removed, so a
// counter is only ever swapped to zero, never lost under a racing Add.
var ops, byClass sync.Map

// byLabel is labelOp -> *atomic.Uint64, the same way.
var byLabel sync.Map

type labelOp struct {
	label string
	op    string
}

func counter(m *sync.Map, k any) *atomic.Uint64 {
	if c, ok := m.Load(k); ok {
		return c.(*atomic.Uint64)
	}
	c, _ := m.LoadOrStore(k, new(atomic.Uint64))
	return c.(*atomic.Uint64)
}

// Snapshot is the counts since the last Take, by operation name (GetObject,
// HeadObject, ListObjectsV2, PutObject, DeleteObject, ...). Zero counts
// are left out, so a missing entry reads as 0. ByClass is by the meter's
// fine classes (FineClassOf, and data); ByLabel is label -> operation, for
// the requests of clients built with Label.
type Snapshot struct {
	Ops     map[string]uint64
	ByClass map[Class]map[string]uint64
	ByLabel map[string]map[string]uint64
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
	s := Snapshot{Ops: map[string]uint64{}, ByClass: map[Class]map[string]uint64{}, ByLabel: map[string]map[string]uint64{}}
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
	byLabel.Range(func(k, v any) bool {
		if n := load(v.(*atomic.Uint64)); n > 0 {
			lo := k.(labelOp)
			if s.ByLabel[lo.label] == nil {
				s.ByLabel[lo.label] = map[string]uint64{}
			}
			s.ByLabel[lo.label][lo.op] = n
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

// kinds sums ops by the request kind Line reports.
func kinds(ops map[string]uint64) map[string]uint64 {
	out := map[string]uint64{}
	for op, n := range ops {
		v, ok := verbs[op]
		if !ok {
			v = "other"
		}
		out[v] += n
	}
	return out
}

// Line is the snapshot as one log line: requests by kind, then GET+HEAD
// per key class (reads are what the bill is made of), then LISTs and PUTs
// per fine class, then each label's requests by kind, in label order.
func (s Snapshot) Line() string {
	k := kinds(s.Ops)
	var b strings.Builder
	fmt.Fprintf(&b, "s3 requests: GET %d HEAD %d LIST %d PUT %d DELETE %d other %d (",
		k["GET"], k["HEAD"], k["LIST"], k["PUT"], k["DELETE"], k["other"])
	reads := map[Class]uint64{}
	byKind := map[string]map[Class]uint64{"LIST": {}, "PUT": {}}
	for c, ops := range s.ByClass {
		reads[coarse(c)] += ops["GetObject"] + ops["HeadObject"]
		for kind, n := range kinds(ops) {
			if byKind[kind] != nil {
				byKind[kind][c] += n
			}
		}
	}
	group := func(order []Class, n map[Class]uint64) {
		for i, c := range order {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%s %d", c, n[c])
		}
		b.WriteString(")")
	}
	group(classes, reads)
	b.WriteString(" lists (")
	group(fineClasses, byKind["LIST"])
	b.WriteString(" puts (")
	group(fineClasses, byKind["PUT"])
	for _, label := range slices.Sorted(maps.Keys(s.ByLabel)) {
		lk := kinds(s.ByLabel[label])
		fmt.Fprintf(&b, " %s (GET %d LIST %d PUT %d DELETE %d)", label, lk["GET"], lk["LIST"], lk["PUT"], lk["DELETE"])
	}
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
	labelID    = "carlosS3MeterLabel"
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

// Label counts a client's requests under name as well, apart from every
// other client's. It is its own middleware, so it rides beside Option on
// the same client; applying it twice to one client counts once (the first
// label stays).
func Label(name string) func(*awss3.Options) {
	add := func(stack *middleware.Stack) error {
		if _, ok := stack.Finalize.Get(labelID); ok {
			return nil
		}
		// After the SDK's retry loop, so it runs once per attempt.
		return stack.Finalize.Insert(middleware.FinalizeMiddlewareFunc(labelID,
			func(ctx context.Context, in middleware.FinalizeInput, next middleware.FinalizeHandler) (
				middleware.FinalizeOutput, middleware.Metadata, error,
			) {
				counter(&byLabel, labelOp{name, awsmiddleware.GetOperationName(ctx)}).Add(1)
				return next.HandleFinalize(ctx, in)
			}), "Retry", middleware.After)
	}
	return func(o *awss3.Options) {
		o.APIOptions = append(o.APIOptions, add)
	}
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

// classOfInput is the class of an operation's input: data when its bucket
// is not the registered deployment bucket, else FineClassOf its key or
// listing prefix and delimiter. Only a listing is apps-flat: an object
// operation on the key apps/ is apps.
func classOfInput(params any) Class {
	var bucket, key, delimiter *string
	listing := false
	switch p := params.(type) {
	case *awss3.GetObjectInput:
		bucket, key = p.Bucket, p.Key
	case *awss3.HeadObjectInput:
		bucket, key = p.Bucket, p.Key
	case *awss3.PutObjectInput:
		bucket, key = p.Bucket, p.Key
	case *awss3.DeleteObjectInput:
		bucket, key = p.Bucket, p.Key
	case *awss3.ListObjectsV2Input:
		bucket, key, delimiter, listing = p.Bucket, p.Prefix, p.Delimiter, true
	case *awss3.ListObjectVersionsInput:
		bucket, key, delimiter, listing = p.Bucket, p.Prefix, p.Delimiter, true
	case *awss3.DeleteObjectsInput:
		// Many keys: other, unless the bucket says data.
		bucket = p.Bucket
	default:
		// Every bucket-level call.
		return ClassOther
	}
	if dep, _ := deploymentBucket.Load().(string); dep != "" && bucket != nil && *bucket != dep {
		return ClassData
	}
	if key == nil {
		return ClassOther
	}
	c := FineClassOf(*key, aws.ToString(delimiter))
	if c == ClassAppsFlat && !listing {
		return ClassApps
	}
	return c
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
