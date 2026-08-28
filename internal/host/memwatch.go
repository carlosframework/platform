package host

import (
	"context"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
)

// memwatch (memory-pressure spec §2.4) publishes two CloudWatch metrics a
// minute so a box that is running out of memory pages someone BEFORE the
// kernel starts thrashing — the state the flagship sat in for fifteen
// minutes on 2026-08-28 with every AWS-side check green. The status
// snapshot already carries memory to the bucket every five minutes, but a
// bucket write alarms nobody; CloudWatch does.
//
//	Carlos/Host  MemAvailablePercent   MemAvailable / MemTotal, /proc/meminfo
//	Carlos/Host  MemoryPressureSome60  some avg60 from /proc/pressure/memory
//
// Both keyed by InstanceId (IMDS). The region-host module's alarm reads the
// first; the second is the early warning — it climbs minutes before
// MemAvailable hits the floor.
//
// Per-box, not a housekeeper duty: every box reports itself. Armed only by
// CARLOS_HOST_METRICS=cloudwatch in host.env, so a Pi or a customer fleet
// box never tries to reach an API it has no credentials for.

const (
	memwatchNamespace = "Carlos/Host"
	memwatchPeriod    = time.Minute
)

// metricPutter is the one CloudWatch call this file makes.
type metricPutter interface {
	PutMetricData(context.Context, *cloudwatch.PutMetricDataInput, ...func(*cloudwatch.Options)) (*cloudwatch.PutMetricDataOutput, error)
}

type memwatch struct {
	put        metricPutter
	instanceID string
	mem        func() (*int64, *int64) // MemTotal, MemAvailable in bytes
	pressure   func() (string, error)  // /proc/pressure/memory content
	logf       func(string, ...any)
}

// memwatchLoop arms the duty when host.env asks for it. One log line either
// way; a box that can't resolve its instance id or build a client logs why
// and stays quiet rather than retrying — the operator set the env, so a
// silent duty is a bug they'd want to see at arm time, in the journal.
func memwatchLoop() {
	if v := strings.TrimSpace(os.Getenv("CARLOS_HOST_METRICS")); v != "cloudwatch" {
		if v != "" {
			log.Printf("agent: memwatch disabled: CARLOS_HOST_METRICS=%q (the only value is \"cloudwatch\")", v)
		} else {
			log.Printf("agent: memwatch disabled (CARLOS_HOST_METRICS unset)")
		}
		return
	}
	ctx := context.Background()
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		log.Printf("agent: memwatch disabled: load aws config: %v", err)
		return
	}
	id, err := imdsInstanceID(ctx, cfg)
	if err != nil {
		log.Printf("agent: memwatch disabled: instance id: %v", err)
		return
	}
	w := memwatch{
		put:        cloudwatch.NewFromConfig(cfg),
		instanceID: id,
		mem:        readMemBytes,
		pressure:   readPressureFile,
		logf:       log.Printf,
	}
	log.Printf("agent: memwatch armed (%s, every %s, instance %s)", memwatchNamespace, memwatchPeriod, id)
	t := time.NewTicker(memwatchPeriod)
	defer t.Stop()
	for now := range t.C {
		w.tick(ctx, now)
	}
}

// tick reads, builds, puts. A failed read skips the tick (a zero would look
// like a full box); a failed put is one line and the next tick tries again.
func (w *memwatch) tick(ctx context.Context, now time.Time) {
	total, avail := w.mem()
	if total == nil || avail == nil || *total <= 0 {
		w.logf("memwatch: /proc/meminfo unreadable this tick — skipped")
		return
	}
	availPct := float64(*avail) / float64(*total) * 100
	psi, hasPSI := 0.0, false
	if s, err := w.pressure(); err == nil {
		psi, hasPSI = parsePressureSome60(s)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := w.put.PutMetricData(ctx, memwatchData(w.instanceID, availPct, psi, hasPSI, now)); err != nil {
		w.logf("memwatch: put: %v", err)
	}
}

// memwatchData is the pure half: the exact PutMetricData input for one
// tick. Standard resolution — a one-minute period at standard resolution
// is free-tier territory; high resolution is not and buys nothing for a
// three-minute alarm.
func memwatchData(instanceID string, availPct, psi float64, hasPSI bool, now time.Time) *cloudwatch.PutMetricDataInput {
	dims := []types.Dimension{{Name: aws.String("InstanceId"), Value: aws.String(instanceID)}}
	data := []types.MetricDatum{{
		MetricName: aws.String("MemAvailablePercent"),
		Dimensions: dims,
		Timestamp:  aws.Time(now),
		Unit:       types.StandardUnitPercent,
		Value:      aws.Float64(availPct),
	}}
	if hasPSI {
		data = append(data, types.MetricDatum{
			MetricName: aws.String("MemoryPressureSome60"),
			Dimensions: dims,
			Timestamp:  aws.Time(now),
			Unit:       types.StandardUnitPercent,
			Value:      aws.Float64(psi),
		})
	}
	return &cloudwatch.PutMetricDataInput{Namespace: aws.String(memwatchNamespace), MetricData: data}
}

// imdsInstanceID asks the metadata service which instance this is — the
// dimension the alarm keys on. The IMDS uid-gate (harden-host) lets the
// carlos user through by construction.
func imdsInstanceID(ctx context.Context, cfg aws.Config) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := imds.NewFromConfig(cfg).GetInstanceIdentityDocument(ctx, &imds.GetInstanceIdentityDocumentInput{})
	if err != nil {
		return "", err
	}
	return out.InstanceID, nil
}

// readPressureFile is the /proc/pressure/memory read; absent on a kernel
// without PSI (CONFIG_PSI) — the tick then publishes MemAvailable alone.
func readPressureFile() (string, error) {
	b, err := os.ReadFile("/proc/pressure/memory")
	return string(b), err
}

// parsePressureSome60 pulls "some ... avg60=N" out of /proc/pressure/memory.
// Not-ok for any shape it doesn't recognise: a parse bug must not report a
// calm box.
func parsePressureSome60(s string) (float64, bool) {
	for _, line := range strings.Split(s, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "some" {
			continue
		}
		for _, f := range fields[1:] {
			if v, ok := strings.CutPrefix(f, "avg60="); ok {
				n, err := strconv.ParseFloat(v, 64)
				return n, err == nil
			}
		}
		return 0, false
	}
	return 0, false
}
