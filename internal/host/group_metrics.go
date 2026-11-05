package host

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/groupadmission"
)

var processSuspectHolders atomic.Pointer[activator.ExecBackend]

func suspectsFrom(p *atomic.Pointer[activator.ExecBackend]) func(time.Time) int {
	return func(now time.Time) int {
		if backend := p.Load(); backend != nil {
			return backend.SuspectHolderHosts(now)
		}
		return 0
	}
}

type admissionMetrics struct {
	admitted           func() bool
	deployment, region string
	group              string
	state              *groupadmission.State
	clock              func(context.Context) (time.Duration, error)
	suspects           func(time.Time) int
}

func admissionMetricsFromEnv(getenv func(string) string, a *fixedAdmission, readRegion func(string, string) (roleRegionConfig, error), clock func(context.Context) (time.Duration, error)) *admissionMetrics {
	if getenv("CARLOS_GROUP_ADMISSION") != "1" || a == nil {
		return nil
	}
	deployment := strings.TrimSpace(getenv("CARLOS_DEPLOYMENT_BUCKET"))
	region, err := readRegion(roleRegionConfigPath, strings.TrimSpace(getenv("CARLOS_REGION")))
	if deployment == "" || err != nil {
		return nil
	}
	m := &admissionMetrics{deployment: deployment, region: region.RegionCode, state: &a.state, admitted: a.TenantAdmitted, clock: clock}
	if a.group {
		// The launch binding was verified against the root marker. The boot
		// shell's CARLOS_GROUP_NAME is not part of the service environment.
		a.mu.Lock()
		if a.launch != nil {
			m.group = a.launch.Group
		}
		a.mu.Unlock()
		if m.group == "" {
			return nil
		}
		m.suspects = suspectsFrom(&processSuspectHolders)
	}
	return m
}

func (m *admissionMetrics) observe(ctx context.Context, now time.Time) (groupadmission.Observation, error) {
	o := groupadmission.Observation{At: now, Deployment: m.deployment, Region: m.region, Admitted: m.state.Admitted()}
	if m.admitted != nil {
		o.Admitted = m.admitted()
	}
	if m.suspects != nil {
		o.SuspectHolderHosts = m.suspects(now)
	}
	offset, err := m.clock(ctx)
	if err == nil {
		o.ClockOffset = &offset
	}
	return o, err
}

func admissionMetricData(o groupadmission.Observation) []types.MetricDatum {
	dims := []types.Dimension{{Name: aws.String("Deployment"), Value: aws.String(o.Deployment)}, {Name: aws.String("Region"), Value: aws.String(o.Region)}}
	admitted := float64(0)
	if o.Admitted {
		admitted = 1
	}
	data := []types.MetricDatum{{MetricName: aws.String("Admitted"), Dimensions: dims, Timestamp: aws.Time(o.At), Unit: types.StandardUnitCount, Value: aws.Float64(admitted)}}
	if o.ClockOffset != nil {
		data = append(data, types.MetricDatum{MetricName: aws.String("ClockOffsetSeconds"), Dimensions: dims, Timestamp: aws.Time(o.At), Unit: types.StandardUnitSeconds, Value: aws.Float64(o.ClockOffset.Seconds())})
	}
	return data
}

type chronyOutput struct {
	data     []byte
	overflow bool
}

func (b *chronyOutput) Write(p []byte) (int, error) {
	if len(p) > 4096-len(b.data) {
		b.overflow = true
		return 0, errors.New("chrony_output_limit")
	}
	b.data = append(b.data, p...)
	return len(p), nil
}

func readChronyTracking(ctx context.Context, command func(context.Context, string, ...string) *exec.Cmd) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	cmd := command(ctx, "/usr/bin/chronyc", "-c", "tracking")
	var out chronyOutput
	// One writer gives stdout and stderr a shared bounded, serialized buffer.
	cmd.Stdout = &out
	cmd.Stderr = &out
	cmd.WaitDelay = 100 * time.Millisecond
	if err := cmd.Run(); err != nil {
		return 0, fmt.Errorf("chronyc tracking failed: %w", err)
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if out.overflow {
		return 0, errors.New("chrony_output_limit")
	}
	return parseChronyTracking(string(out.data))
}

// chrony 4.4 client.c process_cmd_tracking/print_report emits 14 CSV fields.
// Field 4 is signed system-time correction in seconds; field 13 is leap status.
func parseChronyTracking(s string) (time.Duration, error) {
	if len(s) > 4096 {
		return 0, errors.New("chrony_output_limit")
	}
	fields := strings.Split(strings.TrimSpace(s), ",")
	if len(fields) != 14 || strings.ContainsAny(strings.TrimSpace(s), "\r\n") {
		return 0, errors.New("chrony_tracking_schema")
	}
	ref, err := strconv.ParseUint(fields[0], 16, 32)
	if err != nil || len(fields[0]) != 8 || ref == 0 || ref == 0x7f7f0101 {
		return 0, errors.New("chrony_tracking_reference")
	}
	stratum, err := strconv.Atoi(fields[2])
	if err != nil || stratum < 1 || stratum > 15 {
		return 0, errors.New("chrony_tracking_stratum")
	}
	switch fields[13] {
	case "Normal", "Insert second", "Delete second":
	default:
		return 0, errors.New("chrony_tracking_unsynchronized")
	}
	values := make([]float64, 13)
	for i := 3; i < 13; i++ {
		v, e := strconv.ParseFloat(fields[i], 64)
		if e != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, errors.New("chrony_tracking_number")
		}
		values[i] = v
	}
	if values[3] <= 0 || math.Abs(values[4]) >= float64(math.MaxInt64)/float64(time.Second) {
		return 0, errors.New("chrony_tracking_range")
	}
	return time.Duration(math.Abs(values[4]) * float64(time.Second)), nil
}

func groupMetricsAWSConfig(cfg aws.Config, placement string, group bool) aws.Config {
	cfg = memwatchAWSConfig(cfg, placement)
	if group {
		cfg.Retryer = nil
		cfg.RetryMaxAttempts = 1
	}
	return cfg
}

// Group samples share the existing minute batch. Presence is separate from
// offset: a failed clock read must never become a zero-second offset.
func groupMetricData(o groupadmission.Observation, group, iid string, memory float64) []types.MetricDatum {
	dims := []types.Dimension{{Name: aws.String("AutoScalingGroupName"), Value: aws.String(group)}}
	member := append(append([]types.Dimension{}, dims...), types.Dimension{Name: aws.String("InstanceId"), Value: aws.String(iid)})
	datum := func(name string, value float64, unit types.StandardUnit, dimensions []types.Dimension) types.MetricDatum {
		return types.MetricDatum{MetricName: aws.String(name), Value: aws.Float64(value), Unit: unit, Dimensions: dimensions, Timestamp: aws.Time(o.At)}
	}
	admitted, present := float64(0), float64(0)
	if o.Admitted {
		admitted = 1
	}
	if o.ClockOffset != nil {
		present = 1
	}
	data := []types.MetricDatum{
		datum("MemAvailablePercent", memory, types.StandardUnitPercent, dims),
		datum("Admitted", admitted, types.StandardUnitCount, dims),
		datum("ClockSamplePresent", present, types.StandardUnitCount, dims),
		datum("ClockSamplePresent", present, types.StandardUnitCount, member),
	}
	if o.ClockOffset != nil {
		data = append(data, datum("ClockOffsetSeconds", o.ClockOffset.Seconds(), types.StandardUnitSeconds, dims), datum("ClockOffsetSeconds", o.ClockOffset.Seconds(), types.StandardUnitSeconds, member))
	}
	data = append(data, datum("SuspectHolderHosts", float64(o.SuspectHolderHosts), types.StandardUnitCount, dims))
	return data
}
