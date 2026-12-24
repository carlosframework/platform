package mediaaws

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/smithy-go"

	"github.com/carlosframework/platform/internal/media"
)

const (
	// fargatePlatform pins the Fargate platform version, so a new LATEST
	// cannot change the task's environment under a running deployment.
	fargatePlatform = "1.4.0"
	// describeBatch is how many tasks one DescribeTasks may name.
	describeBatch = 100
	// statusStopped is ECS's lastStatus of a task whose containers have all
	// exited and whose exit codes are final.
	statusStopped = "STOPPED"
	// failureMissing is DescribeTasks' reason for a task it has no record of.
	failureMissing = "MISSING"
)

// engine is media.Engine over ECS. It is safe for concurrent use: the job
// table's checks run concurrently (preflight F5).
type engine struct {
	c   Config
	api ECSAPI

	mu       sync.Mutex
	verdicts map[string]error // revision ARN → nil or *media.Misconfigured
}

// NewEngine is the engine on api.
func NewEngine(c Config, api ECSAPI) media.Engine {
	return &engine{c: c, api: api, verdicts: map[string]error{}}
}

// runTaskInput is the one RunTask of an execution. Overrides carry the
// environment and the scratch size and nothing else: the gate compared the
// revision's own entry point and command, so neither is ever overridden.
// The execution is both startedBy (how recovery finds the task) and the
// idempotency token (a retried call cannot start a second task).
func runTaskInput(c Config, taskDefinition string, req media.RunRequest) *ecs.RunTaskInput {
	codec := []ecstypes.KeyValuePair{{Name: aws.String(media.PayloadEnv), Value: aws.String(string(req.Payload))}}
	if req.Progress != "" {
		codec = append(codec, ecstypes.KeyValuePair{Name: aws.String(media.ProgressEnv), Value: aws.String(req.Progress)})
	}
	overrides := &ecstypes.TaskOverride{ContainerOverrides: []ecstypes.ContainerOverride{
		{
			Name:        aws.String(media.ContainerCodec),
			Environment: codec,
		},
		{
			Name: aws.String(media.ContainerDeadline),
			Environment: []ecstypes.KeyValuePair{
				{Name: aws.String(media.DeadlineEnv), Value: aws.String(strconv.FormatInt(req.DeadlineS, 10))},
				{Name: aws.String(media.ExpiryEnv), Value: aws.String(strconv.FormatInt(req.GrantExpiry.Unix(), 10))},
			},
		},
	}}
	if req.EphemeralGiB > 0 {
		overrides.EphemeralStorage = &ecstypes.EphemeralStorage{SizeInGiB: int32(req.EphemeralGiB)}
	}
	return &ecs.RunTaskInput{
		Cluster:              aws.String(c.Cluster),
		TaskDefinition:       aws.String(taskDefinition),
		LaunchType:           ecstypes.LaunchTypeFargate,
		PlatformVersion:      aws.String(fargatePlatform),
		Count:                aws.Int32(1),
		StartedBy:            aws.String(req.Execution),
		ClientToken:          aws.String(req.Execution),
		EnableExecuteCommand: false,
		NetworkConfiguration: &ecstypes.NetworkConfiguration{AwsvpcConfiguration: &ecstypes.AwsVpcConfiguration{
			Subnets:        c.Subnets,
			SecurityGroups: []string{c.SecurityGroup},
			AssignPublicIp: ecstypes.AssignPublicIpDisabled,
		}},
		Overrides: overrides,
	}
}

// Run starts the execution's task. *media.Rejected means ECS created no
// task; any other error is ambiguous, and the job table recovers the row by
// its startedBy.
func (e *engine) Run(ctx context.Context, req media.RunRequest) (string, error) {
	td, ok := e.c.TaskDefinitions[req.Class.String()]
	if !ok {
		return "", &media.Rejected{Reason: "no task definition for this class"}
	}
	out, err := e.api.RunTask(ctx, runTaskInput(e.c, td, req), singleAttempt)
	if err != nil {
		return "", runError(err)
	}
	for _, t := range out.Tasks {
		if arn := aws.ToString(t.TaskArn); arn != "" {
			return arn, nil
		}
	}
	return "", rejectedByFailures(out.Failures)
}

// singleAttempt turns off the SDK's retries for one RunTask. The answer to the
// last attempt says nothing about the earlier ones: a first attempt that
// created a task and lost its reply, then a throttled retry, would read as "no
// task was created", and the job table would clear an execution whose task is
// running. The job table owns retry and recovery.
func singleAttempt(o *ecs.Options) { o.RetryMaxAttempts = 1 }

// rejectedByFailures is a RunTask that answered with no task. A shortage of
// resources or capacity may clear; anything else will not. The reason shown
// is the first failure's, in knownFailure's words.
func rejectedByFailures(failures []ecstypes.Failure) *media.Rejected {
	if len(failures) == 0 {
		return &media.Rejected{Reason: "no task and no failure reported"}
	}
	retryable := false
	var shown string
	for i, f := range failures {
		k := knownFailure(aws.ToString(f.Reason))
		if i == 0 {
			shown = k.shown
		}
		retryable = retryable || k.retryable
	}
	return &media.Rejected{Retryable: retryable, Reason: shown}
}

// failureReason is one ECS failure reason this package recognises: how it
// is matched (exactly one of exact, prefix and contains), the words a
// diagnostic shows for it, whether a launch refused with it may clear by
// itself, and whether it says a task's record is gone.
type failureReason struct {
	exact, prefix, contains string
	shown                   string
	retryable, gone         bool
}

// unrepeatedReason is shown for a reason failureReasons does not list.
const unrepeatedReason = "the engine gave a reason this console does not repeat"

// failureReasons are the only ECS failure reasons a diagnostic names, in
// match order. A reason is text from the response, and whatever answers at
// the endpoint can put a credential or a hostname there, so a diagnostic
// shows these words and never the reason itself (Task 10's fixed
// vocabulary, extended by the branch review's round 1). RunTask's reasons
// are ECS's "API failure reasons"; DescribeTasks answers MISSING for a task
// whose record is gone. knownFailure is the one place a reason is compared,
// and TestEveryComparedReasonIsInTheTable holds that.
var failureReasons = []failureReason{
	{exact: failureMissing, shown: failureMissing, gone: true},
	{exact: "RESOURCE:CPU", shown: "RESOURCE:CPU", retryable: true},
	{exact: "RESOURCE:MEMORY", shown: "RESOURCE:MEMORY", retryable: true},
	{exact: "RESOURCE:PORTS", shown: "RESOURCE:PORTS", retryable: true},
	{exact: "RESOURCE:PORTS_TCP", shown: "RESOURCE:PORTS_TCP", retryable: true},
	{exact: "RESOURCE:PORTS_UDP", shown: "RESOURCE:PORTS_UDP", retryable: true},
	{exact: "RESOURCE:ENI", shown: "RESOURCE:ENI", retryable: true},
	{exact: "RESOURCE:GPU", shown: "RESOURCE:GPU", retryable: true},
	{prefix: "RESOURCE:", shown: "RESOURCE (a resource this console does not name)", retryable: true},
	{contains: "Capacity", shown: "Capacity is unavailable", retryable: true},
	{exact: "AGENT", shown: "AGENT"},
	{exact: "ATTRIBUTE", shown: "ATTRIBUTE"},
	{exact: "LOCATION", shown: "LOCATION"},
}

// knownFailure is reason's entry in failureReasons; an empty reason, or
// one the table does not list, answers fixed words that repeat nothing of
// it, retryable false.
func knownFailure(reason string) failureReason {
	if reason == "" {
		return failureReason{shown: "no reason reported"}
	}
	for _, f := range failureReasons {
		switch {
		case f.exact != "" && reason == f.exact,
			f.prefix != "" && strings.HasPrefix(reason, f.prefix),
			f.contains != "" && strings.Contains(reason, f.contains):
			return f
		}
	}
	return failureReason{shown: unrepeatedReason}
}

// knownStopCode is code if it is one of ECS's stop codes, else "": a stop
// code is response text too.
func knownStopCode(code ecstypes.TaskStopCode) string {
	if slices.Contains(code.Values(), code) {
		return string(code)
	}
	return ""
}

// retryableRefusals are API refusals that prove nothing ran and may clear by
// themselves.
var retryableRefusals = map[string]bool{
	"ThrottlingException":      true,
	"TooManyRequestsException": true,
	"ExpiredTokenException":    true,
}

// runError classifies a failed RunTask. Only an answer that proves no task
// exists becomes *media.Rejected: a client fault the API refused outright.
//
// ECS models few of its errors. ThrottlingException and others reach the SDK
// unmodelled, with an unknown fault, so the HTTP status decides and the
// modelled fault is the fallback for an error that has no response. A 429 is a
// refusal whatever its body holds. ConflictException is a client fault that
// proves the opposite: the idempotency token is already in use, so a task may
// exist.
func runError(err error) error {
	if isCode(err, "ConflictException") {
		return opError("ecs RunTask", err)
	}
	// The reason reaches operators, so it holds only a code they may see.
	reason := shownCode(err)
	if httpStatus(err) == http.StatusTooManyRequests {
		if reason == "" {
			reason = "HTTP 429"
		}
		return &media.Rejected{Retryable: true, Reason: reason}
	}
	var api smithy.APIError
	if !errors.As(err, &api) || !clientFault(err, api) {
		return opError("ecs RunTask", err)
	}
	if reason == "" {
		reason = "the API refused the request"
	}
	return &media.Rejected{Retryable: retryableRefusals[apiCode(err)], Reason: reason}
}

// clientFault reports whether the API refused the request without acting on
// it. 408 is a request that timed out and 409 a conflict: neither says the
// request had no effect.
func clientFault(err error, api smithy.APIError) bool {
	if status := httpStatus(err); status != 0 {
		return status >= 400 && status < 500 && status != http.StatusRequestTimeout && status != http.StatusConflict
	}
	return api.ErrorFault() == smithy.FaultClient || retryableRefusals[api.ErrorCode()]
}

// Describe reads the tasks in batches. MISSING is an answer, the task's
// record is gone; any other failure is an error, because it says nothing
// about the task.
func (e *engine) Describe(ctx context.Context, arns []string) ([]media.Task, []string, error) {
	var found []media.Task
	var missing []string
	for batch := range slices.Chunk(arns, describeBatch) {
		out, err := e.api.DescribeTasks(ctx, &ecs.DescribeTasksInput{Cluster: aws.String(e.c.Cluster), Tasks: batch})
		if err != nil {
			return nil, nil, opError("ecs DescribeTasks", err)
		}
		for _, t := range out.Tasks {
			found = append(found, taskOf(t))
		}
		for _, f := range out.Failures {
			if k := knownFailure(aws.ToString(f.Reason)); !k.gone || aws.ToString(f.Arn) == "" {
				return nil, nil, &adapterError{op: "ecs DescribeTasks", what: "a task could not be read: " + k.shown}
			}
			missing = append(missing, aws.ToString(f.Arn))
		}
	}
	return found, missing, nil
}

// taskOf maps one ECS task. Exit codes are found by container name, because
// ECS does not promise their order.
func taskOf(t ecstypes.Task) media.Task {
	out := media.Task{
		ARN:       aws.ToString(t.TaskArn),
		StartedBy: aws.ToString(t.StartedBy),
		StopCode:  knownStopCode(t.StopCode),
		Stopped:   aws.ToString(t.LastStatus) == statusStopped,
		StartedAt: aws.ToTime(t.StartedAt),
		StoppedAt: aws.ToTime(t.StoppedAt),
	}
	for _, c := range t.Containers {
		if c.ExitCode == nil {
			continue
		}
		code := int(*c.ExitCode)
		switch aws.ToString(c.Name) {
		case media.ContainerCodec:
			out.CodecExit = &code
		case media.ContainerDeadline:
			out.DeadlineExit = &code
		}
	}
	return out
}

// ListByStartedBy finds the execution's task. RUNNING is read before STOPPED,
// so a task that stops between the two reads is still seen in one of them.
// ListTasks accepts startedBy only as its one filter, and reading both desired
// statuses needs that filter, so every task of the cluster is listed and each
// described task's own startedBy decides.
func (e *engine) ListByStartedBy(ctx context.Context, execution string) (media.Task, bool, error) {
	for _, status := range []ecstypes.DesiredStatus{ecstypes.DesiredStatusRunning, ecstypes.DesiredStatusStopped} {
		var token *string
		for {
			if err := ctx.Err(); err != nil {
				return media.Task{}, false, opError("ecs ListTasks", err)
			}
			out, err := e.api.ListTasks(ctx, &ecs.ListTasksInput{
				Cluster:       aws.String(e.c.Cluster),
				DesiredStatus: status,
				NextToken:     token,
			})
			if err != nil {
				return media.Task{}, false, opError("ecs ListTasks", err)
			}
			found, _, err := e.Describe(ctx, out.TaskArns)
			if err != nil {
				return media.Task{}, false, err
			}
			for _, t := range found {
				if t.StartedBy == execution {
					return t, true, nil
				}
			}
			if aws.ToString(out.NextToken) == "" {
				break
			}
			token = out.NextToken
		}
	}
	return media.Task{}, false, nil
}

// Stop stops the task. ECS answers InvalidParameterException for a task it
// no longer knows, and for much else, and its message is not a contract
// (preflight F32), so the task itself is read to decide: gone or stopped is
// success, anything else is the original error.
func (e *engine) Stop(ctx context.Context, arn, reason string) error {
	_, err := e.api.StopTask(ctx, &ecs.StopTaskInput{Cluster: aws.String(e.c.Cluster), Task: aws.String(arn), Reason: aws.String(reason)})
	if err == nil {
		return nil
	}
	if !isCode(err, "InvalidParameterException") {
		return opError("ecs StopTask", err)
	}
	found, missing, derr := e.Describe(ctx, []string{arn})
	if derr != nil {
		return derr
	}
	if slices.Contains(missing, arn) {
		return nil
	}
	for _, t := range found {
		if t.ARN == arn && t.Stopped {
			return nil
		}
	}
	return opError("ecs StopTask", err)
}

// CheckRevision answers the refusal gate's verdict on the class's revision.
// A revision is immutable, so its verdict is cached for the life of the
// process; a read that fails is no verdict and is not cached.
func (e *engine) CheckRevision(ctx context.Context, class media.ClassKey) error {
	revision, ok := e.c.TaskDefinitions[class.String()]
	if !ok {
		return &media.Misconfigured{Revision: class.String(), Check: "containers"}
	}
	e.mu.Lock()
	verdict, seen := e.verdicts[revision]
	e.mu.Unlock()
	if seen {
		return verdict
	}
	out, err := e.api.DescribeTaskDefinition(ctx, &ecs.DescribeTaskDefinitionInput{TaskDefinition: aws.String(revision)})
	if err != nil {
		return opError("ecs DescribeTaskDefinition", err)
	}
	if out.TaskDefinition == nil || aws.ToString(out.TaskDefinition.TaskDefinitionArn) != revision {
		return &adapterError{op: "ecs DescribeTaskDefinition", what: "the answer is not about the revision asked for"}
	}
	verdict = media.CheckTaskDefinition(taskDefinition(out.TaskDefinition))
	e.mu.Lock()
	e.verdicts[revision] = verdict
	e.mu.Unlock()
	return verdict
}

// taskDefinition is what the gate reads of a revision. The gate trusts these
// summaries, so each is filled conservatively: an absent setting is never
// read as the safe value.
func taskDefinition(td *ecstypes.TaskDefinition) media.TaskDefinition {
	out := media.TaskDefinition{
		ARN:         aws.ToString(td.TaskDefinitionArn),
		TaskRoleARN: aws.ToString(td.TaskRoleArn),
		PIDMode:     string(td.PidMode),
	}
	if td.RuntimePlatform != nil {
		out.CPUArchitecture = string(td.RuntimePlatform.CpuArchitecture)
	}
	byName := make(map[string]ecstypes.ContainerDefinition, len(td.ContainerDefinitions))
	for _, c := range td.ContainerDefinitions {
		byName[aws.ToString(c.Name)] = c
	}
	for _, c := range td.ContainerDefinitions {
		def := media.ContainerDef{
			Name:          aws.ToString(c.Name),
			Image:         aws.ToString(c.Image),
			User:          aws.ToString(c.User),
			Essential:     aws.ToBool(c.Essential),
			ReadOnlyRoot:  aws.ToBool(c.ReadonlyRootFilesystem),
			DropsAll:      dropsAll(c.LinuxParameters),
			RestartPolicy: c.RestartPolicy != nil && aws.ToBool(c.RestartPolicy.Enabled),
			Volumes:       reachableVolumes(c, byName),
			EntryPoint:    c.EntryPoint,
			Command:       c.Command,
		}
		if c.StopTimeout != nil {
			timeout := int(*c.StopTimeout)
			def.StopTimeout = &timeout
		}
		for _, d := range c.DependsOn {
			def.DependsOn = append(def.DependsOn, media.Dependency{Container: aws.ToString(d.ContainerName), Condition: string(d.Condition)})
		}
		out.Containers = append(out.Containers, def)
	}
	return out
}

// dropsAll is true only when the container drops ALL and adds nothing back.
func dropsAll(p *ecstypes.LinuxParameters) bool {
	if p == nil || p.Capabilities == nil {
		return false
	}
	return slices.Contains(p.Capabilities.Drop, "ALL") && len(p.Capabilities.Add) == 0
}

// reachableVolumes is every volume c can reach, sorted: its own mount points
// and, through volumesFrom, those of each container it names and of each
// container that one names in turn. Every volumesFrom entry also counts by
// itself, as "volumes-from:<container>", even one naming c or an absent
// container: the source may share a volume its image declares, which the
// definition cannot show.
func reachableVolumes(c ecstypes.ContainerDefinition, byName map[string]ecstypes.ContainerDefinition) []string {
	reached := map[string]bool{}
	visited := map[string]bool{aws.ToString(c.Name): true}
	var walk func(ecstypes.ContainerDefinition)
	walk = func(from ecstypes.ContainerDefinition) {
		for _, m := range from.MountPoints {
			reached[aws.ToString(m.SourceVolume)] = true
		}
		for _, v := range from.VolumesFrom {
			name := aws.ToString(v.SourceContainer)
			reached["volumes-from:"+name] = true
			source, ok := byName[name]
			if !ok || visited[name] {
				continue
			}
			visited[name] = true
			walk(source)
		}
	}
	walk(c)
	if len(reached) == 0 {
		return nil
	}
	out := make([]string, 0, len(reached))
	for v := range reached {
		out = append(out, v)
	}
	slices.Sort(out)
	return out
}
