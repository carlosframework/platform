package grouprollaws

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/grouproll"
)

var _ grouproll.Group = (*Adapter)(nil)

func TestDescribe(t *testing.T) {
	rec := newRecorder().on("DescribeAutoScalingGroups", groupXML(2, 2, 3, [][2]string{
		{testIID, "InService"}, {otherIID, "Standby"}, {thirdIID, "Warmed:Pending"}}, otherIID))
	g, err := testAdapter(t, rec).Describe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := grouproll.GroupView{
		Name: testGroup, ARN: testARN, Deployment: "dev", Region: "eu-west-1",
		Minimum: 2, Desired: 2, Maximum: 3,
		Members: map[string]grouproll.Member{
			testIID:  {Phase: grouproll.Serving, Raw: "InService", Healthy: true},
			otherIID: {Phase: grouproll.Parked, Raw: "Standby", Healthy: false},
			thirdIID: {Phase: grouproll.Unknown, Raw: "Warmed:Pending", Healthy: true},
		},
		Template:     map[string]any{"LaunchTemplateId": "lt-0abc", "LaunchTemplateName": "carlos-dev", "Version": "7"},
		TargetGroups: []string{testTG},
	}
	if !reflect.DeepEqual(g, want) {
		t.Fatalf("Describe = %+v\nwant %+v", g, want)
	}
	q := rec.requests()
	if len(q) != 1 || q[0].Form.Get("AutoScalingGroupNames.member.1") != testGroup || q[0].Form.Has("AutoScalingGroupNames.member.2") {
		t.Fatalf("request %+v", q)
	}

	empty := `<DescribeAutoScalingGroupsResponse><DescribeAutoScalingGroupsResult><AutoScalingGroups/></DescribeAutoScalingGroupsResult></DescribeAutoScalingGroupsResponse>`
	if _, err := testAdapter(t, newRecorder().on("DescribeAutoScalingGroups", empty)).Describe(ctx); refusalKey(t, err) != "scope" {
		t.Fatalf("no group: %v", err)
	}
	u := uncertainKey(t, func() error { _, err := testAdapter(t, newRecorder()).Describe(ctx); return err }())
	if u.Key != "api" || u.Timeout {
		t.Fatalf("failed describe: %+v", u)
	}
	// A group without a launch template (a mixed instances policy) has a
	// nil template; the core refuses it on scope.
	noTemplate := strings.Replace(groupXML(2, 2, 2, [][2]string{{testIID, "InService"}}),
		`<LaunchTemplate><LaunchTemplateId>lt-0abc</LaunchTemplateId><LaunchTemplateName>carlos-dev</LaunchTemplateName><Version>7</Version></LaunchTemplate>`, "", 1)
	g, err = testAdapter(t, newRecorder().on("DescribeAutoScalingGroups", noTemplate)).Describe(ctx)
	if err != nil || g.Template != nil {
		t.Fatalf("no template: %v %v", g.Template, err)
	}
	// A missing capacity field is a malformed response.
	noMin := strings.Replace(groupXML(2, 2, 2, nil), "<MinSize>2</MinSize>", "", 1)
	if _, err := testAdapter(t, newRecorder().on("DescribeAutoScalingGroups", noMin)).Describe(ctx); uncertainKey(t, err).Key != "api" {
		t.Fatalf("no MinSize: %v", err)
	}
}

func targetsXML(rows ...[3]string) string {
	var b strings.Builder
	b.WriteString(`<DescribeTargetHealthResponse xmlns="http://elasticloadbalancing.amazonaws.com/doc/2015-12-01/"><DescribeTargetHealthResult><TargetHealthDescriptions>`)
	for _, r := range rows {
		b.WriteString(`<member><Target><Id>` + r[0] + `</Id><Port>` + r[1] + `</Port></Target><TargetHealth><State>` + r[2] + `</State></TargetHealth></member>`)
	}
	b.WriteString(`</TargetHealthDescriptions></DescribeTargetHealthResult></DescribeTargetHealthResponse>`)
	return b.String()
}

func TestTargetsDuplicatePort(t *testing.T) {
	rec := newRecorder().on("DescribeTargetHealth", targetsXML(
		[3]string{testIID, "80", "healthy"}, [3]string{testIID, "8080", "draining"},
		[3]string{otherIID, "80", "healthy"}, [3]string{otherIID, "8080", "healthy"},
		[3]string{thirdIID, "80", "unused"}))
	got, err := testAdapter(t, rec).Targets(ctx, testTG)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{testIID: "unknown", otherIID: "healthy", thirdIID: "unused"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Targets = %v, want %v", got, want)
	}
	q := rec.requests()
	if len(q) != 1 || q[0].Form.Get("TargetGroupArn") != testTG || q[0].Host != "elasticloadbalancing.eu-west-1.amazonaws.com" {
		t.Fatalf("request %+v", q)
	}
	// A third registration back in the first state stays unknown.
	rec = newRecorder().on("DescribeTargetHealth", targetsXML(
		[3]string{testIID, "80", "healthy"}, [3]string{testIID, "81", "draining"}, [3]string{testIID, "82", "healthy"}))
	if got, _ := testAdapter(t, rec).Targets(ctx, testTG); got[testIID] != "unknown" {
		t.Fatalf("three registrations: %v", got)
	}
	if _, err := testAdapter(t, newRecorder()).Targets(ctx, testTG); uncertainKey(t, err).Key != "api" {
		t.Fatalf("failed targets: %v", err)
	}
}

func TestHook(t *testing.T) {
	hook := `<DescribeLifecycleHooksResponse><DescribeLifecycleHooksResult><LifecycleHooks><member><LifecycleHookName>carlos-launch</LifecycleHookName><AutoScalingGroupName>carlos-dev-g</AutoScalingGroupName><LifecycleTransition>autoscaling:EC2_INSTANCE_LAUNCHING</LifecycleTransition><HeartbeatTimeout>900</HeartbeatTimeout><DefaultResult>ABANDON</DefaultResult></member></LifecycleHooks></DescribeLifecycleHooksResult></DescribeLifecycleHooksResponse>`
	rec := newRecorder().on("DescribeLifecycleHooks", hook)
	h, err := testAdapter(t, rec).Hook(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if h != (grouproll.Hook{Name: "carlos-launch", Timeout: 900, Default: "ABANDON", Transition: "autoscaling:EC2_INSTANCE_LAUNCHING"}) {
		t.Fatalf("Hook = %+v", h)
	}
	f := rec.requests()[0].Form
	if f.Get("AutoScalingGroupName") != testGroup || f.Get("LifecycleHookNames.member.1") != "carlos-launch" {
		t.Fatalf("request %v", f)
	}
	none := `<DescribeLifecycleHooksResponse><DescribeLifecycleHooksResult><LifecycleHooks/></DescribeLifecycleHooksResult></DescribeLifecycleHooksResponse>`
	if _, err := testAdapter(t, newRecorder().on("DescribeLifecycleHooks", none)).Hook(ctx); refusalKey(t, err) != "hook" {
		t.Fatalf("no hook: %v", err)
	}
}

func TestOnline(t *testing.T) {
	for _, c := range []struct {
		body string
		want bool
	}{
		{`{"InstanceInformationList":[{"InstanceId":"` + testIID + `","PingStatus":"Online"}]}`, true},
		{`{"InstanceInformationList":[{"InstanceId":"` + testIID + `","PingStatus":"ConnectionLost"}]}`, false},
		{`{"InstanceInformationList":[{"InstanceId":"` + otherIID + `","PingStatus":"Online"}]}`, false},
		{`{"InstanceInformationList":[]}`, false},
		{`{"InstanceInformationList":[{"InstanceId":"` + testIID + `","PingStatus":"Online"},{"InstanceId":"` + testIID + `","PingStatus":"Online"}]}`, false},
	} {
		rec := newRecorder().on("DescribeInstanceInformation", c.body)
		got, err := testAdapter(t, rec).Online(ctx, testIID)
		if err != nil || got != c.want {
			t.Fatalf("%s: %v %v", c.body, got, err)
		}
		q := rec.requests()[0]
		want := map[string]any{"Filters": []any{map[string]any{"Key": "InstanceIds", "Values": []any{testIID}}}}
		if !reflect.DeepEqual(q.JSON, want) || q.Host != "ssm.eu-west-1.amazonaws.com" {
			t.Fatalf("request %+v", q)
		}
	}
	if _, err := testAdapter(t, newRecorder()).Online(ctx, testIID); uncertainKey(t, err).Key != "api" {
		t.Fatalf("failed online: %v", err)
	}
}

func activitiesXML(rows ...[4]string) string {
	var b strings.Builder
	b.WriteString(`<DescribeScalingActivitiesResponse><DescribeScalingActivitiesResult><Activities>`)
	for _, r := range rows {
		b.WriteString(`<member><ActivityId>` + r[0] + `</ActivityId><AutoScalingGroupName>carlos-dev-g</AutoScalingGroupName><Description>` + r[1] + `</Description><Cause>c</Cause><StartTime>` + r[2] + `</StartTime>`)
		if r[3] != "" {
			b.WriteString(`<StatusCode>` + r[3] + `</StatusCode>`)
		}
		b.WriteString(`</member>`)
	}
	b.WriteString(`</Activities></DescribeScalingActivitiesResult></DescribeScalingActivitiesResponse>`)
	return b.String()
}

func TestActivitiesKinds(t *testing.T) {
	rec := newRecorder().on("DescribeScalingActivities", activitiesXML(
		[4]string{"a1", "Moving EC2 instance out of Standby: " + testIID, "2026-11-09T10:00:00Z", "Successful"},
		[4]string{"a2", "Moving EC2 instance to Standby: " + testIID, "2026-11-09T10:00:01.500Z", "InProgress"},
		[4]string{"a3", "Moving EC2 instance into Standby: " + testIID, "2026-11-09T10:00:02Z", ""},
		[4]string{"a4", "Terminating EC2 instance: " + testIID, "2026-11-09T10:00:03Z", "Successful"},
		[4]string{"a5", "Launching a new EC2 instance: " + testIID, "2026-11-09T10:00:04Z", "Successful"},
		[4]string{"a6", "Terminating EC2 instance: " + otherIID, "2026-11-09T10:00:05Z", "Successful"},
		[4]string{"a7", "Moving EC2 instance to Standby: " + testIID + "1", "2026-11-09T10:00:06Z", "Successful"},
		[4]string{"a8", "Note: Terminating EC2 instance " + testIID, "2026-11-09T10:00:07Z", "Successful"},
		[4]string{"a9", "Moving EC2 instance out of Standby: " + otherIID, "2026-11-09T10:00:08Z", "Successful"},
	))
	got, err := testAdapter(t, rec).Activities(ctx, testIID)
	if err != nil {
		t.Fatal(err)
	}
	base := int64(1794218400000) // 2026-11-09T10:00:00Z
	want := []grouproll.Activity{
		{ID: "a1", Kind: "exit", Status: "Successful", Time: base},
		{ID: "a2", Kind: "enter", Status: "InProgress", Time: base + 1500},
		{ID: "a3", Kind: "enter", Status: "", Time: base + 2000},
		{ID: "a4", Kind: "terminate", Status: "Successful", Time: base + 3000},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Activities =\n%+v\nwant\n%+v", got, want)
	}
	if f := rec.requests()[0].Form; f.Get("AutoScalingGroupName") != testGroup || f.Has("InstanceIds.member.1") {
		t.Fatalf("request %v", f)
	}
	if _, err := testAdapter(t, newRecorder()).Activities(ctx, testIID); uncertainKey(t, err).Key != "api" {
		t.Fatalf("failed activities: %v", err)
	}
}

func TestMembership(t *testing.T) {
	row := func(iid, state, health string) string {
		return `<member><InstanceId>` + iid + `</InstanceId><AutoScalingGroupName>carlos-dev-g</AutoScalingGroupName><AvailabilityZone>eu-west-1a</AvailabilityZone><LifecycleState>` + state + `</LifecycleState><HealthStatus>` + health + `</HealthStatus><LaunchTemplate><LaunchTemplateId>lt-0abc</LaunchTemplateId><LaunchTemplateName>carlos-dev</LaunchTemplateName><Version>7</Version></LaunchTemplate><ProtectedFromScaleIn>false</ProtectedFromScaleIn></member>`
	}
	wrap := func(rows ...string) string {
		return `<DescribeAutoScalingInstancesResponse><DescribeAutoScalingInstancesResult><AutoScalingInstances>` + strings.Join(rows, "") + `</AutoScalingInstances></DescribeAutoScalingInstancesResult></DescribeAutoScalingInstancesResponse>`
	}
	rec := newRecorder().on("DescribeAutoScalingInstances", wrap(row(testIID, "Pending:Wait", "HEALTHY")))
	got, found, err := testAdapter(t, rec).Membership(ctx, testIID)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	want := grouproll.MemberRow{IID: testIID, Group: testGroup, Raw: "Pending:Wait", Phase: grouproll.ReturnHeld, Healthy: true,
		Template: map[string]any{"LaunchTemplateId": "lt-0abc", "LaunchTemplateName": "carlos-dev", "Version": "7"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Membership = %+v", got)
	}
	if f := rec.requests()[0].Form; f.Get("InstanceIds.member.1") != testIID || f.Has("InstanceIds.member.2") {
		t.Fatalf("request %v", f)
	}
	got, _, _ = testAdapter(t, newRecorder().on("DescribeAutoScalingInstances", wrap(row(testIID, "InService", "UNHEALTHY")))).Membership(ctx, testIID)
	if got.Healthy {
		t.Fatal("UNHEALTHY read as healthy")
	}
	if _, found, err := testAdapter(t, newRecorder().on("DescribeAutoScalingInstances", wrap())).Membership(ctx, testIID); found || err != nil {
		t.Fatalf("absent: %v %v", found, err)
	}
	two := wrap(row(testIID, "InService", "HEALTHY"), row(testIID, "InService", "HEALTHY"))
	if _, _, err := testAdapter(t, newRecorder().on("DescribeAutoScalingInstances", two)).Membership(ctx, testIID); refusalKey(t, err) != "api" {
		t.Fatalf("two rows: %v", err)
	}
	if _, _, err := testAdapter(t, newRecorder()).Membership(ctx, testIID); uncertainKey(t, err).Key != "api" {
		t.Fatalf("failed membership: %v", err)
	}
}

func instancesXML(owner string, instances ...[2]string) string {
	var b strings.Builder
	b.WriteString(`<DescribeInstancesResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/"><requestId>r</requestId><reservationSet>`)
	if len(instances) > 0 {
		b.WriteString(`<item><reservationId>r-1</reservationId><ownerId>` + owner + `</ownerId><instancesSet>`)
		for _, i := range instances {
			b.WriteString(`<item><instanceId>` + i[0] + `</instanceId><instanceState><code>48</code><name>` + i[1] + `</name></instanceState></item>`)
		}
		b.WriteString(`</instancesSet></item>`)
	}
	b.WriteString(`</reservationSet></DescribeInstancesResponse>`)
	return b.String()
}

func TestInstanceNotFound(t *testing.T) {
	rec := newRecorder().on("DescribeInstances", instancesXML(""))
	got, err := testAdapter(t, rec).Instance(ctx, testIID)
	if err != nil || got.IID != testIID || got.State != "not-found" {
		t.Fatalf("empty: %+v %v", got, err)
	}
	f := rec.requests()[0].Form
	if f.Get("Filter.1.Name") != "instance-id" || f.Get("Filter.1.Value.1") != testIID || f.Has("InstanceId.1") || f.Has("Filter.2.Name") {
		t.Fatalf("request %v", f)
	}
	got, err = testAdapter(t, newRecorder().on("DescribeInstances", instancesXML("123456789012", [2]string{testIID, "terminated"}))).Instance(ctx, testIID)
	if err != nil || got.State != "terminated" || got.Describe == nil {
		t.Fatalf("terminated: %+v %v", got, err)
	}
	// An API error is never absence.
	if _, err := testAdapter(t, newRecorder()).Instance(ctx, testIID); uncertainKey(t, err).Key != "api" {
		t.Fatalf("failed describe: %v", err)
	}
	if _, err := testAdapter(t, newRecorder().onStatus("DescribeInstances", 400,
		`<Response><Errors><Error><Code>InvalidInstanceID.NotFound</Code><Message>x</Message></Error></Errors><RequestID>r</RequestID></Response>`)).Instance(ctx, testIID); uncertainKey(t, err).Key != "api" {
		t.Fatalf("NotFound error: %v", err)
	}
	for name, body := range map[string]string{
		"other owner":   instancesXML("999999999999", [2]string{testIID, "running"}),
		"two instances": instancesXML("123456789012", [2]string{testIID, "running"}, [2]string{testIID, "running"}),
		"other iid":     instancesXML("123456789012", [2]string{otherIID, "running"}),
		"odd state":     instancesXML("123456789012", [2]string{testIID, "rebooting"}),
		"next token":    strings.Replace(instancesXML(""), "</reservationSet>", "</reservationSet><nextToken>t</nextToken>", 1),
	} {
		if _, err := testAdapter(t, newRecorder().on("DescribeInstances", body)).Instance(ctx, testIID); refusalKey(t, err) != "api" {
			t.Fatalf("%s: %v", name, err)
		}
	}
	rec = newRecorder()
	if _, err := testAdapter(t, rec).Instance(ctx, "i-bad"); refusalKey(t, err) != "record" || len(rec.requests()) != 0 {
		t.Fatalf("bad iid: %v %v", err, rec.actions())
	}
}

func templateXML(version, userData string) string {
	data := ""
	if userData != "" {
		data = `<userData>` + userData + `</userData>`
	}
	return `<DescribeLaunchTemplateVersionsResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/"><requestId>r</requestId><launchTemplateVersionSet><item><launchTemplateId>lt-0abc</launchTemplateId><versionNumber>` + version + `</versionNumber><launchTemplateData>` + data + `</launchTemplateData></item></launchTemplateVersionSet></DescribeLaunchTemplateVersionsResponse>`
}

func TestTemplateRelease(t *testing.T) {
	script := "#!/bin/sh\nset -eu\nCARLOS_RELEASE='v0.34.36'\nexport CARLOS_RELEASE\n"
	plain := base64.StdEncoding.EncodeToString([]byte(script))
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	w.Write([]byte(script))
	w.Close()
	zipped := base64.StdEncoding.EncodeToString(z.Bytes())
	tpl := map[string]any{"LaunchTemplateId": "lt-0abc", "LaunchTemplateName": "carlos-dev", "Version": "7"}

	for name, data := range map[string]string{"plain": plain, "gzip": zipped} {
		rec := newRecorder().on("DescribeLaunchTemplateVersions", templateXML("7", data))
		got, err := testAdapter(t, rec).TemplateRelease(ctx, tpl)
		if err != nil || got != "v0.34.36" {
			t.Fatalf("%s: %q %v", name, got, err)
		}
		f := rec.requests()[0].Form
		if f.Get("LaunchTemplateId") != "lt-0abc" || f.Has("LaunchTemplateName") || f.Get("LaunchTemplateVersion.1") != "7" {
			t.Fatalf("%s request %v", name, f)
		}
	}
	// Without an id the name is used.
	rec := newRecorder().on("DescribeLaunchTemplateVersions", templateXML("7", plain))
	if _, err := testAdapter(t, rec).TemplateRelease(ctx, map[string]any{"LaunchTemplateName": "carlos-dev", "Version": "7"}); err != nil {
		t.Fatal(err)
	}
	if f := rec.requests()[0].Form; f.Get("LaunchTemplateName") != "carlos-dev" || f.Has("LaunchTemplateId") {
		t.Fatalf("by name: %v", f)
	}

	enc := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	for name, body := range map[string]string{
		"no line":        templateXML("7", enc("#!/bin/sh\n")),
		"two lines":      templateXML("7", enc("CARLOS_RELEASE='v1.0.0'\nCARLOS_RELEASE='v1.0.1'\n")),
		"unquoted":       templateXML("7", enc("CARLOS_RELEASE=v1.0.0\n")),
		"indented":       templateXML("7", enc("  CARLOS_RELEASE='v1.0.0'\n")),
		"version":        templateXML("8", plain),
		"no user data":   templateXML("7", ""),
		"bad base64":     templateXML("7", "!!!!"),
		"bad padding":    templateXML("7", strings.TrimRight(enc("CARLOS_RELEASE='v1.0.0'\n#"), "=")),
		"base64 newline": templateXML("7", plain[:8]+"\n"+plain[8:]),
		"not utf-8":      templateXML("7", enc("CARLOS_RELEASE='v1.0.0'\n\xff\n")),
		"bad gzip":       templateXML("7", base64.StdEncoding.EncodeToString([]byte("\x1f\x8bnot gzip"))),
	} {
		_, err := testAdapter(t, newRecorder().on("DescribeLaunchTemplateVersions", body)).TemplateRelease(ctx, tpl)
		if r, ok := err.(grouproll.Refusal); !ok || r.Key != "api" {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// A release value may span lines, as the script's [^']* does.
	if got, err := testAdapter(t, newRecorder().on("DescribeLaunchTemplateVersions", templateXML("7", enc("x\nCARLOS_RELEASE='v1.0.0'\n")))).TemplateRelease(ctx, tpl); err != nil || got != "v1.0.0" {
		t.Fatalf("after a line: %q %v", got, err)
	}
	for name, bad := range map[string]map[string]any{
		"nil":        nil,
		"no version": {"LaunchTemplateId": "lt-0abc"},
		"int":        {"LaunchTemplateId": "lt-0abc", "Version": 7},
	} {
		rec := newRecorder()
		if _, err := testAdapter(t, rec).TemplateRelease(ctx, bad); refusalKey(t, err) != "scope" || len(rec.requests()) != 0 {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := testAdapter(t, newRecorder()).TemplateRelease(ctx, tpl); uncertainKey(t, err).Key != "api" {
		t.Fatalf("failed describe: %v", err)
	}
}

const updateOK = `<UpdateAutoScalingGroupResponse><ResponseMetadata><RequestId>r</RequestId></ResponseMetadata></UpdateAutoScalingGroupResponse>`

func standbyXML(ids ...string) string {
	var b strings.Builder
	b.WriteString(`<EnterStandbyResponse><EnterStandbyResult><Activities>`)
	for _, id := range ids {
		b.WriteString(`<member><ActivityId>` + id + `</ActivityId><AutoScalingGroupName>carlos-dev-g</AutoScalingGroupName><Cause>c</Cause><StartTime>2026-11-09T10:00:00Z</StartTime><StatusCode>InProgress</StatusCode><Description>Moving EC2 instance to Standby: ` + testIID + `</Description></member>`)
	}
	b.WriteString(`</Activities></EnterStandbyResult></EnterStandbyResponse>`)
	return b.String()
}

func TestWriteShapes(t *testing.T) {
	t.Run("park", func(t *testing.T) {
		rec := newRecorder().on("EnterStandby", standbyXML("act-1"))
		r, err := testAdapter(t, rec).Park(ctx, testIID)
		if err != nil || r.Activity != "act-1" || r.Uncertain {
			t.Fatalf("Park = %+v %v", r, err)
		}
		q := rec.requests()
		if len(q) != 1 || q[0].Action != "EnterStandby" {
			t.Fatalf("requests %v", rec.actions())
		}
		f := q[0].Form
		if f.Get("ShouldDecrementDesiredCapacity") != "true" || f.Get("InstanceIds.member.1") != testIID ||
			f.Has("InstanceIds.member.2") || f.Get("AutoScalingGroupName") != testGroup {
			t.Fatalf("EnterStandby form %v", f)
		}
		for _, body := range []string{standbyXML(), standbyXML("a", "b"), standbyXML("")} {
			r, err := testAdapter(t, newRecorder().on("EnterStandby", body)).Park(ctx, testIID)
			if err != nil || !r.Uncertain || r.Activity != "" || r.Response == nil {
				t.Fatalf("uncertain success: %+v %v", r, err)
			}
		}
		if _, err := testAdapter(t, newRecorder()).Park(ctx, testIID); uncertainKey(t, err).Key != "api" {
			t.Fatalf("failed park: %v", err)
		}
		rec = newRecorder()
		if _, err := testAdapter(t, rec).Park(ctx, "i-bad"); refusalKey(t, err) != "record" || len(rec.requests()) != 0 {
			t.Fatalf("bad iid: %v", err)
		}
	})
	t.Run("unpark", func(t *testing.T) {
		exit := strings.NewReplacer("EnterStandby", "ExitStandby", "to Standby", "out of Standby").Replace(standbyXML("act-2"))
		rec := newRecorder().on("ExitStandby", exit)
		r, err := testAdapter(t, rec).Unpark(ctx, testIID)
		if err != nil || r.Activity != "act-2" {
			t.Fatalf("Unpark = %+v %v", r, err)
		}
		f := rec.requests()[0].Form
		if f.Get("Action") != "ExitStandby" || f.Get("InstanceIds.member.1") != testIID || f.Has("InstanceIds.member.2") || f.Get("AutoScalingGroupName") != testGroup {
			t.Fatalf("ExitStandby form %v", f)
		}
	})
	t.Run("terminate", func(t *testing.T) {
		term := `<TerminateInstanceInAutoScalingGroupResponse><TerminateInstanceInAutoScalingGroupResult><Activity><ActivityId>act-3</ActivityId><AutoScalingGroupName>carlos-dev-g</AutoScalingGroupName><Cause>c</Cause><StartTime>2026-11-09T10:00:00Z</StartTime><StatusCode>InProgress</StatusCode></Activity></TerminateInstanceInAutoScalingGroupResult></TerminateInstanceInAutoScalingGroupResponse>`
		parked := groupXML(1, 1, 2, [][2]string{{otherIID, "InService"}, {testIID, "Standby"}})
		rec := newRecorder().on("DescribeAutoScalingGroups", parked).on("TerminateInstanceInAutoScalingGroup", term)
		r, err := testAdapter(t, rec).Terminate(ctx, testIID)
		if err != nil || r.Activity != "act-3" || r.Uncertain {
			t.Fatalf("Terminate = %+v %v", r, err)
		}
		if got := rec.actions(); !reflect.DeepEqual(got, []string{"DescribeAutoScalingGroups", "TerminateInstanceInAutoScalingGroup"}) {
			t.Fatalf("actions %v", got)
		}
		f := rec.requests()[1].Form
		if f.Get("ShouldDecrementDesiredCapacity") != "false" || f.Get("InstanceId") != testIID {
			t.Fatalf("terminate form %v", f)
		}
		noActivity := `<TerminateInstanceInAutoScalingGroupResponse><TerminateInstanceInAutoScalingGroupResult/></TerminateInstanceInAutoScalingGroupResponse>`
		r, err = testAdapter(t, newRecorder().on("DescribeAutoScalingGroups", parked).on("TerminateInstanceInAutoScalingGroup", noActivity)).Terminate(ctx, testIID)
		if err != nil || !r.Uncertain || r.Response == nil {
			t.Fatalf("uncertain success: %+v %v", r, err)
		}
		// H4: a fresh describe must show the member Standby and desired == minimum.
		for name, body := range map[string]string{
			"in service":        groupXML(1, 1, 2, [][2]string{{otherIID, "InService"}, {testIID, "InService"}}),
			"entering standby":  groupXML(1, 1, 2, [][2]string{{otherIID, "InService"}, {testIID, "EnteringStandby"}}),
			"absent":            groupXML(1, 1, 2, [][2]string{{otherIID, "InService"}}),
			"desired above min": groupXML(1, 2, 2, [][2]string{{otherIID, "InService"}, {testIID, "Standby"}}),
			"desired below min": groupXML(2, 1, 2, [][2]string{{otherIID, "InService"}, {testIID, "Standby"}}),
		} {
			rec := newRecorder().on("DescribeAutoScalingGroups", body).on("TerminateInstanceInAutoScalingGroup", term)
			if _, err := testAdapter(t, rec).Terminate(ctx, testIID); refusalKey(t, err) != "h4" {
				t.Fatalf("%s: %v", name, err)
			}
			if got := rec.actions(); !reflect.DeepEqual(got, []string{"DescribeAutoScalingGroups"}) {
				t.Fatalf("%s: actions %v", name, got)
			}
		}
		rec = newRecorder()
		if _, err := testAdapter(t, rec).Terminate(ctx, "i-bad"); refusalKey(t, err) != "h4" || len(rec.requests()) != 0 {
			t.Fatalf("bad iid: %v", err)
		}
		// A failed fresh describe sends nothing.
		rec = newRecorder().on("TerminateInstanceInAutoScalingGroup", term)
		if _, err := testAdapter(t, rec).Terminate(ctx, testIID); uncertainKey(t, err).Key != "api" || len(rec.requests()) != 1 {
			t.Fatalf("failed describe: %v %v", err, rec.actions())
		}
	})
	t.Run("raise desired", func(t *testing.T) {
		g := groupXML(1, 2, 4, [][2]string{{otherIID, "InService"}, {testIID, "InService"}})
		for _, n := range []int{2, 3, 4} {
			rec := newRecorder().on("DescribeAutoScalingGroups", g).on("UpdateAutoScalingGroup", updateOK)
			r, err := testAdapter(t, rec).RaiseDesired(ctx, n)
			if err != nil || r.Uncertain {
				t.Fatalf("RaiseDesired(%d) = %+v %v", n, r, err)
			}
			if got := rec.actions(); !reflect.DeepEqual(got, []string{"DescribeAutoScalingGroups", "UpdateAutoScalingGroup"}) {
				t.Fatalf("actions %v", got)
			}
			f := rec.requests()[1].Form
			if f.Get("DesiredCapacity") != itoa(n) || f.Get("AutoScalingGroupName") != testGroup || f.Has("MinSize") || f.Has("MaxSize") {
				t.Fatalf("update form %v", f)
			}
		}
		for _, n := range []int{-1, 0, 1, 5} {
			rec := newRecorder().on("DescribeAutoScalingGroups", g).on("UpdateAutoScalingGroup", updateOK)
			if _, err := testAdapter(t, rec).RaiseDesired(ctx, n); refusalKey(t, err) != "h4" {
				t.Fatalf("RaiseDesired(%d): %v", n, err)
			}
			if got := rec.actions(); !reflect.DeepEqual(got, []string{"DescribeAutoScalingGroups"}) {
				t.Fatalf("RaiseDesired(%d) actions %v", n, got)
			}
		}
	})
	t.Run("set minimum", func(t *testing.T) {
		rec := newRecorder().on("UpdateAutoScalingGroup", updateOK)
		r, err := testAdapter(t, rec).SetMinimum(ctx, 1)
		if err != nil || r.Uncertain {
			t.Fatalf("SetMinimum = %+v %v", r, err)
		}
		f := rec.requests()[0].Form
		if f.Get("MinSize") != "1" || f.Get("AutoScalingGroupName") != testGroup || f.Has("DesiredCapacity") || f.Has("MaxSize") {
			t.Fatalf("update form %v", f)
		}
		if _, err := testAdapter(t, newRecorder()).SetMinimum(ctx, 1); uncertainKey(t, err).Key != "api" {
			t.Fatalf("failed update: %v", err)
		}
		rec = newRecorder()
		if _, err := testAdapter(t, rec).SetMinimum(ctx, -1); err == nil || len(rec.requests()) != 0 {
			t.Fatalf("negative minimum: %v", err)
		}
	})
	t.Run("no method lowers desired", func(t *testing.T) {
		// The adapter's exported methods are exactly the reviewed set: a new
		// write path (one that could lower desired) fails here until reviewed.
		var names []string
		typ := reflect.TypeOf(&Adapter{})
		for i := 0; i < typ.NumMethod(); i++ {
			names = append(names, typ.Method(i).Name)
		}
		sort.Strings(names)
		// Run, CancelSession and CheckPlugin (session.go) are the Session
		// Manager transport: none touches the group's capacity.
		// Bucket (objects.go) is a read-only object store. TemplateData is a
		// DescribeLaunchTemplateVersions read (spec §7.1).
		want := []string{"Activities", "Bucket", "CallerIdentity", "CancelSession", "CheckPlugin", "Describe", "Hook",
			"Instance", "Membership", "Online", "Park", "RaiseDesired", "Run", "SetMinimum", "Targets",
			"TemplateData", "TemplateRelease", "Terminate", "Unpark"}
		if !reflect.DeepEqual(names, want) {
			t.Fatalf("Adapter methods = %v\nwant %v", names, want)
		}
	})
}

func TestCallerIdentity(t *testing.T) {
	body := `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult><Arn>arn:aws:sts::123456789012:assumed-role/op/roll</Arn><UserId>AROAEXAMPLE:roll</UserId><Account>123456789012</Account></GetCallerIdentityResult><ResponseMetadata><RequestId>r</RequestId></ResponseMetadata></GetCallerIdentityResponse>`
	rec := newRecorder().on("GetCallerIdentity", body)
	user, arn, err := testAdapter(t, rec).CallerIdentity(ctx)
	if err != nil || user != "AROAEXAMPLE:roll" || arn != "arn:aws:sts::123456789012:assumed-role/op/roll" {
		t.Fatalf("CallerIdentity = %q %q %v", user, arn, err)
	}
	q := rec.requests()
	if len(q) != 1 || q[0].Host != "sts.eu-west-1.amazonaws.com" || q[0].Action != "GetCallerIdentity" {
		t.Fatalf("requests %+v", q)
	}
	if _, _, err := testAdapter(t, newRecorder()).CallerIdentity(ctx); uncertainKey(t, err).Key != "api" {
		t.Fatalf("failed call: %v", err)
	}
	noUser := strings.Replace(body, "<UserId>AROAEXAMPLE:roll</UserId>", "", 1)
	if _, _, err := testAdapter(t, newRecorder().on("GetCallerIdentity", noUser)).CallerIdentity(ctx); uncertainKey(t, err).Key != "api" {
		t.Fatalf("no UserId: %v", err)
	}
}

// TemplateData is the version's launch template data without UserData,
// every other field kept (spec §7.1): two versions that differ only in user
// data compare equal, any other field shows.
func TestTemplateData(t *testing.T) {
	xml := func(version, extra string) string {
		return `<DescribeLaunchTemplateVersionsResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/"><requestId>r</requestId><launchTemplateVersionSet><item><launchTemplateId>lt-0abc</launchTemplateId><versionNumber>` +
			version + `</versionNumber><launchTemplateData><imageId>ami-0123</imageId><instanceType>t4g.small</instanceType>` + extra +
			`<userData>` + base64.StdEncoding.EncodeToString([]byte("CARLOS_RELEASE='v"+version+"'")) + `</userData></launchTemplateData></item></launchTemplateVersionSet></DescribeLaunchTemplateVersionsResponse>`
	}
	tpl := func(v string) map[string]any {
		return map[string]any{"LaunchTemplateId": "lt-0abc", "LaunchTemplateName": "carlos-dev", "Version": v}
	}
	rec := newRecorder().on("DescribeLaunchTemplateVersions", xml("7", "")).on("DescribeLaunchTemplateVersions", xml("8", ""))
	a := testAdapter(t, rec)
	d7, err := a.TemplateData(ctx, tpl("7"))
	if err != nil {
		t.Fatal(err)
	}
	d8, err := a.TemplateData(ctx, tpl("8"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d7["UserData"]; ok || d7["ImageId"] != "ami-0123" || d7["InstanceType"] != "t4g.small" {
		t.Fatalf("data %v", d7)
	}
	if !reflect.DeepEqual(d7, d8) {
		t.Fatalf("user data only differs, yet %v != %v", d7, d8)
	}
	q := rec.requests()
	if q[0].Form.Get("LaunchTemplateId") != "lt-0abc" || q[0].Form.Get("LaunchTemplateVersion.1") != "7" {
		t.Fatalf("request %+v", q[0].Form)
	}
	// Another field differs: the maps differ.
	d9, err := testAdapter(t, newRecorder().on("DescribeLaunchTemplateVersions", xml("9", "<keyName>k</keyName>"))).TemplateData(ctx, tpl("9"))
	if err != nil || reflect.DeepEqual(d7, d9) || d9["KeyName"] != "k" {
		t.Fatalf("key name: %v, %v", d9, err)
	}
	// The wrong version, or another template's answer, is malformed.
	if _, err := testAdapter(t, newRecorder().on("DescribeLaunchTemplateVersions", xml("8", ""))).TemplateData(ctx, tpl("7")); uncertainKey(t, err).Key != "api" {
		t.Fatalf("wrong version: %v", err)
	}
	other := strings.Replace(xml("7", ""), "lt-0abc", "lt-0def", 1)
	if _, err := testAdapter(t, newRecorder().on("DescribeLaunchTemplateVersions", other)).TemplateData(ctx, tpl("7")); uncertainKey(t, err).Key != "api" {
		t.Fatalf("other template: %v", err)
	}
}

// TemplateData's LaunchTemplateDataXML is the answer's launchTemplateData
// exactly, only its direct userData element cut (Astra r1/r2): a field the
// SDK does not know, its whitespace, CDATA or a layout difference all
// show; the user data never does. A nested userData is kept. Two
// answered versions, two userData elements or broken XML are malformed.
func TestTemplateDataUnknownField(t *testing.T) {
	resp := func(version, data string) string {
		return `<DescribeLaunchTemplateVersionsResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/"><requestId>r</requestId><launchTemplateVersionSet><item><launchTemplateId>lt-0abc</launchTemplateId><versionNumber>` +
			version + `</versionNumber><launchTemplateData>` + data + `</launchTemplateData></item></launchTemplateVersionSet></DescribeLaunchTemplateVersionsResponse>`
	}
	tpl := func(v string) map[string]any {
		return map[string]any{"LaunchTemplateId": "lt-0abc", "LaunchTemplateName": "carlos-dev", "Version": v}
	}
	get := func(version, data string) (map[string]any, error) {
		return testAdapter(t, newRecorder().on("DescribeLaunchTemplateVersions", resp(version, data))).TemplateData(ctx, tpl(version))
	}
	must := func(version, data string) map[string]any {
		t.Helper()
		d, err := get(version, data)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	base := must("7", `<imageId>ami-0123</imageId><userData>QQ==</userData><futureSetting></futureSetting>`)
	if got := base["LaunchTemplateDataXML"]; got != `<launchTemplateData><imageId>ami-0123</imageId><futureSetting></futureSetting></launchTemplateData>` {
		t.Fatalf("exact bytes %q", got)
	}
	if same := must("8", `<imageId>ami-0123</imageId><userData>Qg==</userData><futureSetting></futureSetting>`); !reflect.DeepEqual(base, same) {
		t.Fatalf("user data only, yet %v != %v", base, same)
	}
	for name, data := range map[string]string{
		"unknown field":         `<imageId>ami-0123</imageId><userData>QQ==</userData><futureSetting></futureSetting><other>x</other>`,
		"whitespace in a value": `<imageId>ami-0123</imageId><userData>QQ==</userData><futureSetting> </futureSetting>`,
		"cdata":                 `<imageId>ami-0123</imageId><userData>QQ==</userData><futureSetting><![CDATA[]]></futureSetting>`,
		"layout":                "<imageId>ami-0123</imageId>\n<userData>QQ==</userData><futureSetting></futureSetting>",
		"nested userData":       `<imageId>ami-0123</imageId><userData>QQ==</userData><futureSetting><userData>Q</userData></futureSetting>`,
	} {
		if d := must("9", data); reflect.DeepEqual(base, d) {
			t.Errorf("%s: no difference seen: %v", name, d["LaunchTemplateDataXML"])
		}
	}
	// A self-closing userData, or one with attributes, is cut like any
	// other; a version whose user data is absent equals one that has it.
	for name, data := range map[string]string{
		"self-closing":    `<imageId>ami-0123</imageId><userData/><futureSetting></futureSetting>`,
		"with attributes": `<imageId>ami-0123</imageId><userData kind="x">QQ==</userData><futureSetting></futureSetting>`,
		"absent":          `<imageId>ami-0123</imageId><futureSetting></futureSetting>`,
	} {
		if d := must("9", data); !reflect.DeepEqual(base["LaunchTemplateDataXML"], d["LaunchTemplateDataXML"]) {
			t.Errorf("%s: %q", name, d["LaunchTemplateDataXML"])
		}
	}
	// The real answer starts with an XML prolog; the element is the same.
	withProlog := `<?xml version="1.0" encoding="UTF-8"?>` + "\n" + resp("7", `<imageId>ami-0123</imageId><userData>QQ==</userData><futureSetting></futureSetting>`)
	if got, ok := launchDataXML([]byte(withProlog)); !ok || got != base["LaunchTemplateDataXML"] {
		t.Errorf("prolog: %q, %v", got, ok)
	}
	for name, data := range map[string]string{
		"two userData": `<imageId>ami-0123</imageId><userData>QQ==</userData><userData>QQ==</userData>`,
	} {
		if _, err := get("9", data); uncertainKey(t, err).Key != "api" {
			t.Errorf("%s: %v", name, err)
		}
	}
	two := strings.Replace(resp("7", `<imageId>a</imageId>`), "</launchTemplateVersionSet>",
		`<item><launchTemplateData><imageId>b</imageId></launchTemplateData></item></launchTemplateVersionSet>`, 1)
	if _, err := testAdapter(t, newRecorder().on("DescribeLaunchTemplateVersions", two)).TemplateData(ctx, tpl("7")); uncertainKey(t, err).Key != "api" {
		t.Fatalf("two items: %v", err)
	}
	if _, ok := launchDataXML([]byte(resp("7", `<imageId>a</imageId>`) + "<broken")); ok {
		t.Fatal("broken XML accepted")
	}
}
