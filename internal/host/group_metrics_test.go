package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/carlosframework/platform/internal/groupadmission"
	"github.com/carlosframework/platform/internal/lbhealth"
)

const chrony44Tracking = "A9FEA97B,169.254.169.123,3,1793745600.000000000,-1.250000000,0.000020000,0.000030000,2.500,0.001,0.010,0.001000000,0.002000000,64.0,Normal\n"

func TestGroupMetricChronyCSV(t *testing.T) {
	for _, status := range []string{"Normal", "Insert second", "Delete second"} {
		for _, offset := range []string{"-1.250000000", "1.250000000", "0.000000000"} {
			s := strings.Replace(strings.Replace(chrony44Tracking, "Normal", status, 1), "-1.250000000", offset, 1)
			got, err := parseChronyTracking(s)
			want := 1250 * time.Millisecond
			if offset == "0.000000000" {
				want = 0
			}
			if err != nil || got != want {
				t.Fatalf("%q: %v %v", s, got, err)
			}
		}
	}
	bad := []string{"", "506 Cannot talk to daemon\n", chrony44Tracking + chrony44Tracking, strings.Replace(chrony44Tracking, "Normal", "Not synchronised", 1), strings.Replace(chrony44Tracking, "Normal", "Invalid", 1), strings.Replace(chrony44Tracking, "A9FEA97B", "7F7F0101", 1), strings.Replace(chrony44Tracking, ",3,", ",0,", 1), strings.Replace(chrony44Tracking, ",3,", ",16,", 1), strings.Repeat("x", 4097)}
	for i := 2; i < 13; i++ {
		for _, v := range []string{"NaN", "+Inf", "-Inf", "broken"} {
			f := strings.Split(strings.TrimSpace(chrony44Tracking), ",")
			f[i] = v
			bad = append(bad, strings.Join(f, ","))
		}
	}
	for _, s := range bad {
		if got, err := parseChronyTracking(s); err == nil {
			t.Errorf("accepted %q: %v", s, got)
		}
	}
}

func TestGroupMetricChronyCommand(t *testing.T) {
	for _, mode := range []string{"ok", "failure", "large", "timeout", "missing"} {
		t.Run(mode, func(t *testing.T) {
			started := time.Now()
			got, err := readChronyTracking(context.Background(), func(ctx context.Context, path string, args ...string) *exec.Cmd {
				if path != "/usr/bin/chronyc" || !reflect.DeepEqual(args, []string{"-c", "tracking"}) {
					t.Fatalf("command %s %v", path, args)
				}
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > time.Second {
					t.Fatal("missing one-second timeout")
				}
				if mode == "missing" {
					return exec.CommandContext(ctx, "/does-not-exist/chronyc")
				}
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestGroupMetricChronyHelper$")
				cmd.Env = append(os.Environ(), "TASK4_CHRONY_HELPER="+mode, "GORACE=atexit_sleep_ms=0")
				cmd.Dir = t.TempDir()
				return cmd
			})
			if mode == "ok" {
				if err != nil || got != 1250*time.Millisecond {
					t.Fatalf("%v %v", got, err)
				}
			} else if err == nil {
				t.Fatal("failure fabricated a reading")
			}
			if time.Since(started) > 3*time.Second {
				t.Fatal("command exceeded bound")
			}
		})
	}
}
func TestGroupMetricChronyHelper(t *testing.T) {
	switch os.Getenv("TASK4_CHRONY_HELPER") {
	case "ok":
		fmt.Print(chrony44Tracking)
	case "failure":
		fmt.Fprint(os.Stderr, "missing socket")
		os.Exit(1)
	case "large":
		fmt.Print(chrony44Tracking + strings.Repeat(" ", 4097))
	case "timeout":
		time.Sleep(10 * time.Second)
	default:
		return
	}
	os.Exit(0)
}

func TestAdmissionMetricFlagshipUnchanged(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			env := map[string]string{"CARLOS_REGION": "ie", "CARLOS_DEPLOYMENT_BUCKET": "shop-deployment", "CARLOS_REGION_HA": "true"}
			if enabled {
				env["CARLOS_GROUP_ADMISSION"] = "1"
			}
			get := func(k string) string { return env[k] }
			admission := newFixedAdmission(get, &lbhealth.State{})
			calls := 0
			clockErr := error(nil)
			logs := 0
			w := memwatch{put: &fakePutter{}, instanceID: "i-0123", mem: func() (*int64, *int64) { a, b := int64(4000), int64(1000); return &a, &b }, pressure: func() (string, error) { return "some avg60=7.5", nil }, logf: func(format string, args ...any) {
				logs++
				if got := fmt.Sprintf(format, args...); got != "memwatch: clock reading unavailable for this box: clock unavailable" {
					t.Errorf("clock log = %q", got)
				}
			}}
			w.admission = admissionMetricsFromEnv(get, admission, func(path, placement string) (roleRegionConfig, error) {
				if !enabled {
					t.Fatal("switch-off read region config")
				}
				return parseRoleRegionConfig([]byte(`{"v":1,"region_code":"ie","placement":"ie"}`), placement)
			}, func(context.Context) (time.Duration, error) { calls++; return 1250 * time.Millisecond, clockErr })
			if w.admission != nil {
				w.admission.suspects = func(time.Time) int { return 2 }
			}
			now := time.Unix(1793745600, 0)
			for step := 0; step < 3; step++ {
				if enabled && step == 1 {
					admission.state.Observe(groupadmission.Facts{EnvLoaded: true, Reconciled: true, RolePublished: true, TerminationStarted: true})
					if err := admission.state.Admit(context.Background(), nil, nil, func() bool { return true }); err != nil {
						t.Fatal(err)
					}
				}
				if enabled && step == 2 {
					admission.state.Close()
					clockErr = errors.New("clock unavailable")
				}
				w.tick(context.Background(), now.Add(time.Duration(step)*time.Minute))
				in := w.put.(*fakePutter).calls[step]
				want := memwatchData("i-0123", 25, 7.5, true, now.Add(time.Duration(step)*time.Minute))
				gotJSON, _ := json.Marshal(in)
				wantJSON, _ := json.Marshal(want)
				if !enabled {
					if string(gotJSON) != string(wantJSON) || calls != 0 {
						t.Fatalf("switch-off input changed or executed clock: %s / %s calls=%d", gotJSON, wantJSON, calls)
					}
					continue
				}
				if !reflect.DeepEqual(in.MetricData[:2], want.MetricData) || *in.Namespace != "Carlos/Host" {
					t.Fatal("legacy series changed")
				}
				expectedLen := 4
				if step == 2 {
					expectedLen = 3
				}
				if len(in.MetricData) != expectedLen {
					t.Fatalf("data count %d", len(in.MetricData))
				}
				for _, d := range in.MetricData[2:] {
					dims := map[string]string{}
					for _, v := range d.Dimensions {
						dims[*v.Name] = *v.Value
					}
					if !reflect.DeepEqual(dims, map[string]string{"Deployment": "shop-deployment", "Region": "ie"}) || !d.Timestamp.Equal(*want.MetricData[0].Timestamp) {
						t.Fatal("regional dimensions or timestamp", d)
					}
					switch *d.MetricName {
					case "Admitted":
						value := float64(0)
						if step == 1 {
							value = 1
						}
						if *d.Value != value || d.Unit != types.StandardUnitCount {
							t.Fatal(d)
						}
					case "ClockOffsetSeconds":
						if *d.Value != 1.25 || d.Unit != types.StandardUnitSeconds {
							t.Fatal(d)
						}
					default:
						t.Fatal("unexpected metric", d)
					}
				}
			}
			if enabled && (calls != 3 || logs != 1) {
				t.Fatalf("calls=%d logs=%d", calls, logs)
			}
		})
	}
}

func TestAdmissionMetricHomeRegion(t *testing.T) {
	env := map[string]string{"CARLOS_GROUP_ADMISSION": "1", "CARLOS_DEPLOYMENT_BUCKET": "shop"}
	m := admissionMetricsFromEnv(func(k string) string { return env[k] }, &fixedAdmission{}, func(path, placement string) (roleRegionConfig, error) {
		if path != roleRegionConfigPath || placement != "" {
			t.Fatal(path, placement)
		}
		return parseRoleRegionConfig([]byte(`{"v":1,"region_code":"ie","placement":""}`), placement)
	}, nil)
	if m == nil || m.region != "ie" {
		t.Fatal("home metric lost canonical code")
	}
}

func TestAdmissionMetricMissingIdentity(t *testing.T) {
	for _, key := range []string{"CARLOS_REGION", "CARLOS_DEPLOYMENT_BUCKET"} {
		env := map[string]string{"CARLOS_GROUP_ADMISSION": "1", "CARLOS_REGION": "ie", "CARLOS_DEPLOYMENT_BUCKET": "shop"}
		delete(env, key)
		if m := admissionMetricsFromEnv(func(k string) string { return env[k] }, &fixedAdmission{}, func(string, string) (roleRegionConfig, error) {
			return roleRegionConfig{}, errors.New("missing region config")
		}, nil); m != nil {
			t.Fatal("accepted missing identity", key)
		}
	}
}

func TestAdmissionMetricSwitchOffIgnoresState(t *testing.T) {
	m := admissionMetricsFromEnv(func(string) string { return "" }, &fixedAdmission{}, func(string, string) (roleRegionConfig, error) {
		t.Fatal("switch-off read config")
		return roleRegionConfig{}, nil
	}, nil)
	if m != nil {
		t.Fatal("switch-off metrics enabled")
	}
}

func TestGroupMetricAWSRegion(t *testing.T) {
	for _, tc := range []struct{ placement, want string }{{"eu-west-2", "eu-west-2"}, {"", "eu-west-1"}} {
		got := memwatchAWSConfig(aws.Config{Region: "eu-west-1"}, tc.placement)
		if got.Region != tc.want {
			t.Fatalf("metric region=%s want %s", got.Region, tc.want)
		}
	}
}

func TestGroupMetricsBatch(t *testing.T) { testGroupMetricsBatch(t) }

func testGroupMetricsBatch(t *testing.T) {
	env := map[string]string{"CARLOS_GROUP_ADMISSION": "1", "CARLOS_BOX_REFERENCE": "group", "CARLOS_DEPLOYMENT_BUCKET": "dev-platform", "CARLOS_REGION": "uk"}
	a := &fixedAdmission{group: true, launch: &groupadmission.Launch{Group: "carlos-dev-uk-group"}}
	calls := 0
	clockErr := error(nil)
	m := admissionMetricsFromEnv(func(k string) string { return env[k] }, a, func(string, string) (roleRegionConfig, error) { return roleRegionConfig{RegionCode: "uk"}, nil }, func(context.Context) (time.Duration, error) { calls++; return 1250 * time.Millisecond, clockErr })
	if m == nil {
		t.Fatal("group metrics were not armed")
	}
	m.suspects = func(time.Time) int { return 2 }
	put := &fakePutter{}
	w := memwatch{admission: m, put: put, instanceID: "i-group", mem: func() (*int64, *int64) { a, b := int64(1000), int64(140); return &a, &b }, pressure: func() (string, error) { return "some avg60=7.5", nil }, logf: func(string, ...any) {}}
	now := time.Unix(1793745600, 0)
	for step := 0; step < 4; step++ {
		if step == 1 {
			a.state.Observe(groupadmission.Facts{EnvLoaded: true, Reconciled: true, RolePublished: true, TerminationStarted: true})
			if err := a.state.Admit(t.Context(), nil, nil, func() bool { return true }); err != nil {
				t.Fatal(err)
			}
		}
		if step == 2 {
			clockErr = errors.New("clock unavailable")
		}
		if step == 3 {
			clockErr = nil
		}
		w.tick(t.Context(), now)
		in := put.calls[step]
		memory := float64(140)
		memory = memory / 1000 * 100
		legacy := memwatchData("i-group", memory, 7.5, true, now)
		if !reflect.DeepEqual(in.MetricData[:2], legacy.MetricData) {
			t.Fatal("InstanceId metric bytes changed")
		}
		seen := map[string]float64{}
		for _, d := range in.MetricData[2:] {
			var ds []string
			for _, v := range d.Dimensions {
				ds = append(ds, *v.Name+"="+*v.Value)
			}
			seen[*d.MetricName+":"+strings.Join(ds, ",")] = *d.Value
			if !d.Timestamp.Equal(now) {
				t.Fatal("timestamp changed")
			}
		}
		admitted := float64(0)
		if step > 0 {
			admitted = 1
		}
		want := map[string]float64{
			"Admitted:Deployment=dev-platform,Region=uk":                                     admitted,
			"MemAvailablePercent:AutoScalingGroupName=carlos-dev-uk-group":                   memory,
			"Admitted:AutoScalingGroupName=carlos-dev-uk-group":                              admitted,
			"ClockSamplePresent:AutoScalingGroupName=carlos-dev-uk-group":                    1,
			"SuspectHolderHosts:AutoScalingGroupName=carlos-dev-uk-group":                    2,
			"ClockSamplePresent:AutoScalingGroupName=carlos-dev-uk-group,InstanceId=i-group": 1,
		}
		if step == 2 {
			want["ClockSamplePresent:AutoScalingGroupName=carlos-dev-uk-group"] = 0
			want["ClockSamplePresent:AutoScalingGroupName=carlos-dev-uk-group,InstanceId=i-group"] = 0
		} else {
			want["ClockOffsetSeconds:Deployment=dev-platform,Region=uk"] = 1.25
			want["ClockOffsetSeconds:AutoScalingGroupName=carlos-dev-uk-group"] = 1.25
			want["ClockOffsetSeconds:AutoScalingGroupName=carlos-dev-uk-group,InstanceId=i-group"] = 1.25
		}
		if !reflect.DeepEqual(seen, want) {
			t.Fatalf("step %d metrics=%v want=%v", step, seen, want)
		}
	}
	if len(put.calls) != 4 || calls != 4 {
		t.Fatalf("puts=%d clock=%d", len(put.calls), calls)
	}
}

func TestGroupAlarmProducers(t *testing.T) {
	b, err := os.ReadFile("../../infra/modules/region-host/group_alarms.tf")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{`"group_capacity"`, `"group_memory"`, `"group_clock"`, `"group_clock_missing"`, `"group_suspect_holder"`, `"group_launch_failed"`} {
		if !strings.Contains(string(b), name) {
			t.Errorf("missing producer-backed alarm %s", name)
		}
	}
	if strings.Contains(string(b), `metric_name = "EligibleBoxes"`) {
		t.Fatal("P2b has no producer yet")
	}
	testGroupMetricsBatch(t)
}

func TestGroupMetricsRequireVerifiedLaunch(t *testing.T) {
	env := map[string]string{"CARLOS_GROUP_ADMISSION": "1", "CARLOS_GROUP_NAME": "untrusted-shell-name", "CARLOS_DEPLOYMENT_BUCKET": "dev-platform"}
	if m := admissionMetricsFromEnv(func(k string) string { return env[k] }, &fixedAdmission{group: true}, func(string, string) (roleRegionConfig, error) { return roleRegionConfig{RegionCode: "ie"}, nil }, nil); m != nil {
		t.Fatal("environment name replaced missing verified launch")
	}
}
func TestGroupMemberDiagnosticEvidence(t *testing.T) {
	now := time.Now()
	offset := 100 * time.Millisecond
	low := groupadmission.Observation{At: now, Admitted: true}
	healthy := groupadmission.Observation{At: now, Admitted: true, ClockOffset: &offset}
	for _, recovered := range []bool{false, true} {
		if recovered {
			low.ClockOffset = &offset
		}
		samples := append(groupMetricData(low, "g", "i-low", 14), groupMetricData(healthy, "g", "i-high", 90)...)
		minMemory, minPresent := 100.0, 1.0
		memberPresence := map[string]float64{}
		offsets := map[string]bool{}
		for _, d := range samples {
			if len(d.Dimensions) == 1 {
				switch *d.MetricName {
				case "MemAvailablePercent":
					minMemory = min(minMemory, *d.Value)
				case "ClockSamplePresent":
					minPresent = min(minPresent, *d.Value)
				}
			} else {
				iid := *d.Dimensions[1].Value
				switch *d.MetricName {
				case "ClockSamplePresent":
					memberPresence[iid] = *d.Value
				case "ClockOffsetSeconds":
					offsets[iid] = true
				}
			}
		}
		if minMemory != 14 || memberPresence["i-high"] != 1 || offsets["i-low"] != recovered {
			t.Fatal("lost member evidence", memberPresence, offsets)
		}
		want := 0.0
		if recovered {
			want = 1
		}
		if minPresent != want || memberPresence["i-low"] != want {
			t.Fatal("clock recovery/unknown", minPresent, memberPresence)
		}
		// An entirely absent iid has no evidence. A healthy aggregate cannot
		// establish this check: the operator must compare actual membership.
		if _, exists := memberPresence["i-silent"]; exists {
			t.Fatal("fabricated silent member evidence")
		}
	}
}

func TestGroupMetricSuspectHolder(t *testing.T) {
	now := time.Unix(1793745600, 0)
	offset := time.Second
	for _, clock := range []*time.Duration{nil, &offset} {
		o := groupadmission.Observation{At: now, Admitted: true, ClockOffset: clock, SuspectHolderHosts: 2}
		got := groupMetricData(o, "test-group", "i-test", 25)
		wantCount := 5
		if clock != nil {
			wantCount += 2
		}
		if len(got) != wantCount {
			t.Fatalf("got %d datums, want %d", len(got), wantCount)
		}
		want := types.MetricDatum{MetricName: aws.String("SuspectHolderHosts"), Value: aws.Float64(2), Unit: types.StandardUnitCount, Timestamp: aws.Time(now), Dimensions: []types.Dimension{{Name: aws.String("AutoScalingGroupName"), Value: aws.String("test-group")}}}
		if !reflect.DeepEqual(got[len(got)-1], want) {
			t.Fatalf("suspect datum = %+v", got[len(got)-1])
		}
		fixed := admissionMetricData(o)
		o.SuspectHolderHosts = 0
		if !reflect.DeepEqual(fixed, admissionMetricData(o)) {
			t.Fatal("suspects changed fixed-box datums")
		}
	}
}

func TestAdmissionMetricSuspectObservation(t *testing.T) {
	now := time.Unix(1793745600, 0)
	clockErr := errors.New("clock unavailable")
	m := &admissionMetrics{state: &groupadmission.State{}, clock: func(context.Context) (time.Duration, error) { return 0, clockErr }}
	o, err := m.observe(t.Context(), now)
	if o.SuspectHolderHosts != 0 || !errors.Is(err, clockErr) {
		t.Fatalf("nil suspects: %+v %v", o, err)
	}
	calls := 0
	m.suspects = func(at time.Time) int {
		calls++
		if !at.Equal(now) {
			t.Fatalf("suspect time = %v", at)
		}
		return 2
	}
	o, err = m.observe(t.Context(), now)
	if o.SuspectHolderHosts != 2 || calls != 1 || !errors.Is(err, clockErr) {
		t.Fatalf("suspects: %+v calls=%d err=%v", o, calls, err)
	}
}
