package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/status"
)

// fakeNamedUnitsStore is one parameter in one region.
type fakeNamedUnitsStore struct {
	region  string
	raw     []byte
	version int64
	getErr  error
	put     []byte
}

func (f *fakeNamedUnitsStore) Get(_ context.Context, iid string) ([]byte, int64, error) {
	if f.getErr != nil {
		return nil, 0, f.getErr
	}
	if f.raw == nil {
		return nil, 0, hostenv.ErrNoParameter
	}
	return f.raw, f.version, nil
}

func (f *fakeNamedUnitsStore) Put(_ context.Context, iid string, raw []byte) (int64, error) {
	f.put = raw
	f.version++
	return f.version, nil
}

func (f *fakeNamedUnitsStore) Region() string { return f.region }

const testIID = "i-0abc1234def567890"

// fixNamedUnitsClock pins show's clock for the test, so the ages it
// prints do not depend on how long the test takes.
func fixNamedUnitsClock(t *testing.T) time.Time {
	t.Helper()
	now := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	prev := namedUnitsNow
	namedUnitsNow = func() time.Time { return now }
	t.Cleanup(func() { namedUnitsNow = prev })
	return now
}

// validDeclarations passes both decoders: addr and health path set.
const validDeclarations = `{"schema":1,"units":[{"host":"shop.example.com","app":"shop","unit":"shop.service","addr":"127.0.0.1:8080","health":{"path":"/up"}}]}`

func writeDeclFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "named-units.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestNamedUnitsPutRefusesInvalidBeforeAWS: a file either reader would
// refuse never reaches the parameter store, so a bad put leaves the
// stored value as it was.
func TestNamedUnitsPutRefusesInvalidBeforeAWS(t *testing.T) {
	for name, body := range map[string]string{
		"not json":  "{",
		"no addr":   `{"schema":1,"units":[{"host":"shop.example.com","app":"shop","unit":"shop.service","health":{"path":"/up"}}]}`,
		"schema 2":  `{"schema":2,"units":[]}`,
		"too large": `{"schema":1,"units":[]}` + strings.Repeat(" ", 5000),
	} {
		t.Run(name, func(t *testing.T) {
			opened := false
			open := func(context.Context, string) (hostenv.NamedUnitsStore, error) {
				opened = true
				return &fakeNamedUnitsStore{}, nil
			}
			var out bytes.Buffer
			err := runNamedUnitsPut(context.Background(), []string{"--instance", testIID, writeDeclFile(t, body)}, &out, open)
			if err == nil {
				t.Fatalf("put accepted %s; out=%q", name, out.String())
			}
			if opened {
				t.Fatalf("put opened the parameter store for an invalid file (%v)", err)
			}
		})
	}
	// No --instance, or one that is not an instance ID: refused before AWS too.
	for _, args := range [][]string{{writeDeclFile(t, validDeclarations)}, {"--instance", "../x", writeDeclFile(t, validDeclarations)}} {
		opened := false
		open := func(context.Context, string) (hostenv.NamedUnitsStore, error) {
			opened = true
			return &fakeNamedUnitsStore{}, nil
		}
		if err := runNamedUnitsPut(context.Background(), args, &bytes.Buffer{}, open); err == nil || opened {
			t.Errorf("put %q: err=%v opened=%v, want refused before AWS", args, err, opened)
		}
	}
}

func TestNamedUnitsPutPrintsPathVersionAndPickup(t *testing.T) {
	store := &fakeNamedUnitsStore{region: "eu-west-1", version: 2}
	var gotRegion string
	open := func(_ context.Context, region string) (hostenv.NamedUnitsStore, error) {
		gotRegion = region
		return store, nil
	}
	var out bytes.Buffer
	err := runNamedUnitsPut(context.Background(), []string{"--instance", testIID, "--aws-region", "eu-west-1", writeDeclFile(t, validDeclarations)}, &out, open)
	if err != nil {
		t.Fatal(err)
	}
	if gotRegion != "eu-west-1" {
		t.Errorf("opened region %q, want eu-west-1", gotRegion)
	}
	if string(store.put) != validDeclarations {
		t.Errorf("stored %q, want the file byte for byte", store.put)
	}
	s := out.String()
	for _, want := range []string{
		"/carlos/host/named-units/" + testIID,
		"version 3",
		"eu-west-1",
		"box installs it on its next config pass, within the hour. A config write starts an earlier pass only when the app you write to runs as a named unit on that box",
		"carlos system named-units show --instance " + testIID,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
}

// TestNamedUnitsShowNamesBothRegions: the parameter was written in one
// region and the box reads its own. Both regions are printed, and the
// mismatch is named, because that is the whole diagnosis.
func TestNamedUnitsShowNamesBothRegions(t *testing.T) {
	now := fixNamedUnitsClock(t)
	store := &fakeNamedUnitsStore{region: "eu-west-1", raw: []byte(validDeclarations), version: 4}
	open := func(context.Context, string) (hostenv.NamedUnitsStore, error) { return store, nil }
	boxes := func(context.Context, string) ([]systemBoxRow, error) {
		return []systemBoxRow{
			{Label: "other", InstanceID: "i-0fff1234def567890"},
			{Label: "box-1", InstanceID: testIID, HeartbeatAt: now.Add(-2 * time.Minute), NamedUnits: &status.NamedUnitsStatus{
				Parameter: "/carlos/host/named-units/" + testIID, InstanceID: testIID, Region: "eu-west-2",
				Outcome: "not-found", At: now.Add(-3 * time.Minute),
			}},
		}, nil
	}
	var out bytes.Buffer
	if err := runNamedUnitsShow(context.Background(), []string{"--instance", testIID, "--aws-region", "eu-west-1"}, &out, open, boxes); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{validDeclarations, "version 4", "eu-west-1", "eu-west-2", "not-found", "box-1", "--aws-region eu-west-2"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "other") {
		t.Errorf("output names a box with another instance ID:\n%s", s)
	}
}

func TestNamedUnitsShowBoxNotReported(t *testing.T) {
	store := &fakeNamedUnitsStore{region: "eu-west-1"} // no parameter stored
	open := func(context.Context, string) (hostenv.NamedUnitsStore, error) { return store, nil }
	boxes := func(context.Context, string) ([]systemBoxRow, error) {
		return []systemBoxRow{{Label: "other", InstanceID: "i-0fff1234def567890"}}, nil
	}
	var out bytes.Buffer
	if err := runNamedUnitsShow(context.Background(), []string{"--instance", testIID}, &out, open, boxes); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{"no value stored", "No box has reported instance " + testIID} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
}

// TestNamedUnitsShowConsoleUnavailable: no console still prints the
// parameter, and says why the box's side is missing.
func TestNamedUnitsShowConsoleUnavailable(t *testing.T) {
	store := &fakeNamedUnitsStore{region: "eu-west-1", raw: []byte(validDeclarations), version: 1}
	open := func(context.Context, string) (hostenv.NamedUnitsStore, error) { return store, nil }
	boxes := func(context.Context, string) ([]systemBoxRow, error) {
		return nil, errors.New("not logged in")
	}
	var out bytes.Buffer
	if err := runNamedUnitsShow(context.Background(), []string{"--instance", testIID}, &out, open, boxes); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{validDeclarations, "box report unavailable", "not logged in"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
}

// TestNamedUnitsShowBehindAndUnits: a box that has not taken the stored
// version says so with its heartbeat's age, and each unit's delivery
// state is listed.
func TestNamedUnitsShowBehindAndUnits(t *testing.T) {
	now := fixNamedUnitsClock(t)
	store := &fakeNamedUnitsStore{region: "eu-west-1", raw: []byte(validDeclarations), version: 5}
	open := func(context.Context, string) (hostenv.NamedUnitsStore, error) { return store, nil }
	boxes := func(context.Context, string) ([]systemBoxRow, error) {
		return []systemBoxRow{{Label: "box-1", InstanceID: testIID, HeartbeatAt: now.Add(-90 * time.Second), NamedUnits: &status.NamedUnitsStatus{
			Region: "eu-west-1", Version: 4, Outcome: "installed", At: now.Add(-time.Hour),
			Units: []status.NamedUnitDelivery{
				{Host: "shop.example.com", Unit: "shop.service", State: "delivered"},
				{Host: "blog.example.com", Unit: "blog.service", State: "refused", Reason: "unit not loaded"},
			},
		}}}, nil
	}
	var out bytes.Buffer
	if err := runNamedUnitsShow(context.Background(), []string{"--instance", testIID}, &out, open, boxes); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{"has not taken version 5", "last heartbeat was 1m30s ago", "at         2026-11-19T08:00:00Z (1h00m ago)", "shop.service", "delivered", "blog.service", "refused: unit not loaded"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
}
