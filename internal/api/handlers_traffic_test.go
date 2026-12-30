package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// getTraffic reads GET /api/v1/traffic as raw JSON objects, so the test
// holds the wire's key names and not the Go struct's.
func getTraffic(t *testing.T, base, query string) (active, recent []map[string]any) {
	t.Helper()
	resp, err := http.Get(base + "/api/v1/traffic" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var body struct {
		Active []map[string]any `json:"active"`
		Recent []map[string]any `json:"recent"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Active == nil || body.Recent == nil {
		t.Fatalf("active / recent must be arrays, never null: %+v", body)
	}
	return body.Active, body.Recent
}

// TestTrafficEndpointFollowsTheBus runs the real tracker behind the endpoint:
// a traffic.start on the bus shows up as an active run, and its traffic.end
// moves it to the recent list, with the wire's field names.
func TestTrafficEndpointFollowsTheBus(t *testing.T) {
	bus := events.NewBus(64)
	defer bus.Close()
	clock := time.Unix(1_800_000_000, 0).UTC()
	tr, err := trunking.NewTrafficTracker(trunking.TrafficTrackerOptions{Bus: bus, Now: func() time.Time { return clock.Add(5 * time.Second) }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go tr.Run(ctx)
	defer tr.Close()

	base, teardown := mkServer(t, ServerOptions{Bus: bus, Traffic: tr})
	defer teardown()

	if a, r := getTraffic(t, base, ""); len(a) != 0 || len(r) != 0 {
		t.Fatalf("idle: active %v, recent %v", a, r)
	}

	run := trunking.TrafficActivity{
		System: "Net", Protocol: "tetra", FrequencyHz: 467_912_500, Timeslot: 3, UsageMarker: 10,
		State: trunking.TrafficStateStart, StartedAt: clock, DurationMs: 1100, Slots: 19, Encrypted: true,
		At: clock.Add(1100 * time.Millisecond),
	}
	other := run
	other.System, other.Timeslot, other.Encrypted = "Other", 4, false
	bus.Publish(events.Event{Kind: events.KindTrafficStart, Payload: run})
	bus.Publish(events.Event{Kind: events.KindTrafficStart, Payload: other})

	var active, recent []map[string]any
	waitTraffic := func(what, query string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			active, recent = getTraffic(t, base, query)
			if ok() {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s: active %v, recent %v", what, active, recent)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitTraffic("two active runs", "", func() bool { return len(active) == 2 })

	active, _ = getTraffic(t, base, "?system=Net")
	if len(active) != 1 {
		t.Fatalf("?system=Net returned %d active runs, want 1", len(active))
	}
	want := map[string]any{
		"system": "Net", "protocol": "tetra", "frequency_hz": 467912500.0,
		"timeslot": 3.0, "usage_marker": 10.0, "state": "start",
		"started_at": "2027-01-15T08:00:00Z", "slots": 19.0, "encrypted": true,
		// In progress: brought up to the tracker's clock, 5 s after the start.
		"duration_ms": 5000.0,
	}
	for k, v := range want {
		if active[0][k] != v {
			t.Errorf("active run %q = %v (%T), want %v", k, active[0][k], active[0][k], v)
		}
	}
	if _, has := active[0]["end_reason"]; has {
		t.Errorf("a run in progress carries end_reason: %v", active[0])
	}

	end := run
	end.State, end.DurationMs, end.Slots, end.EndReason = trunking.TrafficStateEnd, 12_300, 205, trunking.TrafficEndReleased
	end.At = clock.Add(13 * time.Second)
	bus.Publish(events.Event{Kind: events.KindTrafficEnd, Payload: end})
	waitTraffic("the run to end", "?system=Net", func() bool { return len(recent) == 1 })
	if len(active) != 0 {
		t.Errorf("the ended run is still active: %v", active)
	}
	if recent[0]["state"] != "end" || recent[0]["duration_ms"] != 12300.0 ||
		recent[0]["end_reason"] != "released" || recent[0]["timeslot"] != 3.0 {
		t.Errorf("ended run = %v", recent[0])
	}

	// The other system's run is untouched, and a filter that matches nothing
	// still answers with empty arrays.
	if a, r := getTraffic(t, base, "?system=Other"); len(a) != 1 || len(r) != 0 || a[0]["timeslot"] != 4.0 {
		t.Errorf("?system=Other: active %v, recent %v", a, r)
	}
	if a, r := getTraffic(t, base, "?system=Nobody"); len(a) != 0 || len(r) != 0 {
		t.Errorf("?system=Nobody: active %v, recent %v", a, r)
	}
}

// TestTrafficEndpointEmptyWhenUnwired: no tracker gives the same shape, 200.
func TestTrafficEndpointEmptyWhenUnwired(t *testing.T) {
	bus := events.NewBus(4)
	defer bus.Close()
	base, teardown := mkServer(t, ServerOptions{Bus: bus})
	defer teardown()
	if a, r := getTraffic(t, base, ""); len(a) != 0 || len(r) != 0 {
		t.Errorf("unwired: active %v, recent %v", a, r)
	}
}

// TestTrafficEndpointLimit: ?limit caps the ended runs, newest first.
func TestTrafficEndpointLimit(t *testing.T) {
	bus := events.NewBus(64)
	defer bus.Close()
	tr, err := trunking.NewTrafficTracker(trunking.TrafficTrackerOptions{Bus: bus})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go tr.Run(ctx)
	defer tr.Close()
	base, teardown := mkServer(t, ServerOptions{Bus: bus, Traffic: tr})
	defer teardown()

	at := time.Unix(1_800_000_000, 0).UTC()
	for i := 0; i < 5; i++ {
		sys := "A"
		if i%2 == 1 {
			sys = "B"
		}
		bus.Publish(events.Event{Kind: events.KindTrafficEnd, Payload: trunking.TrafficActivity{
			System: sys, Protocol: "tetra", Timeslot: 3, UsageMarker: uint8(10 + i),
			State: trunking.TrafficStateEnd, StartedAt: at, DurationMs: 2000, EndReason: trunking.TrafficEndReleased, At: at,
		}})
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(tr.RecentTraffic(0)) != 5 {
		if time.Now().After(deadline) {
			t.Fatal("tracker did not take the five ended runs")
		}
		time.Sleep(time.Millisecond)
	}
	_, recent := getTraffic(t, base, "?limit=2")
	if len(recent) != 2 || recent[0]["usage_marker"] != 14.0 || recent[1]["usage_marker"] != 13.0 {
		t.Errorf("?limit=2 = %v, want markers 14 then 13", recent)
	}
	// A system filter is applied before the cap.
	_, recent = getTraffic(t, base, "?system=A&limit=2")
	if len(recent) != 2 || recent[0]["usage_marker"] != 14.0 || recent[1]["usage_marker"] != 12.0 {
		t.Errorf("?system=A&limit=2 = %v, want markers 14 then 12", recent)
	}
}
