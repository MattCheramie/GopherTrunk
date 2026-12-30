package trunking

import (
	"context"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// TestTrafficTrackerFollowsStartsAndEnds: the tracker holds a run from its
// start event to its end event, keyed by system, frequency and timeslot, and
// keeps the ended ones newest first in a bounded log.
func TestTrafficTrackerFollowsStartsAndEnds(t *testing.T) {
	bus := events.NewBus(64)
	defer bus.Close()
	clock := time.Unix(1_800_000_000, 0).UTC()
	tr, err := NewTrafficTracker(TrafficTrackerOptions{Bus: bus, Capacity: 2, Now: func() time.Time { return clock }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go tr.Run(ctx)
	defer tr.Close()

	run := func(system string, tn uint8, started time.Time) TrafficActivity {
		return TrafficActivity{
			System: system, Protocol: "tetra", FrequencyHz: 467_912_500, Timeslot: tn, UsageMarker: 10 + tn,
			State: TrafficStateStart, StartedAt: started, DurationMs: 1100, Slots: 19, At: started.Add(1100 * time.Millisecond),
		}
	}
	publish := func(kind events.Kind, a TrafficActivity) {
		bus.Publish(events.Event{Kind: kind, Payload: a})
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(time.Millisecond)
		}
	}

	// Two runs on one system, started a second apart, and one on another.
	a3 := run("A", 3, clock)
	a4 := run("A", 4, clock.Add(time.Second))
	b3 := run("B", 3, clock.Add(2*time.Second))
	publish(events.KindTrafficStart, a4)
	publish(events.KindTrafficStart, b3)
	publish(events.KindTrafficStart, a3)
	// Other kinds, and a traffic kind with another payload, are ignored.
	bus.Publish(events.Event{Kind: events.KindGrant, Payload: Grant{System: "A"}})
	bus.Publish(events.Event{Kind: events.KindTrafficStart, Payload: "not a run"})
	waitFor("three active runs", func() bool { return len(tr.ActiveTraffic()) == 3 })

	clock = clock.Add(10 * time.Second)
	act := tr.ActiveTraffic()
	if act[0].System != "A" || act[0].Timeslot != 3 || act[1].Timeslot != 4 || act[2].System != "B" {
		t.Errorf("active runs not oldest first: %+v", act)
	}
	// A run publishes nothing between start and end: its duration is
	// brought up to now from when it started.
	if act[0].DurationMs != 10_000 || act[1].DurationMs != 9_000 || act[2].DurationMs != 8_000 {
		t.Errorf("active durations = %d, %d, %d ms, want 10000, 9000, 8000",
			act[0].DurationMs, act[1].DurationMs, act[2].DurationMs)
	}
	if len(tr.RecentTraffic(0)) != 0 {
		t.Errorf("ended runs before any end: %+v", tr.RecentTraffic(0))
	}

	end := func(a TrafficActivity, ms int64, reason string) TrafficActivity {
		a.State, a.DurationMs, a.EndReason, a.At = TrafficStateEnd, ms, reason, clock
		return a
	}
	publish(events.KindTrafficEnd, end(a3, 9_500, TrafficEndReleased))
	waitFor("the first end", func() bool { return len(tr.RecentTraffic(0)) == 1 })
	if act := tr.ActiveTraffic(); len(act) != 2 || act[0].Timeslot != 4 || act[1].System != "B" {
		t.Errorf("after A/3 ended, active = %+v", act)
	}
	if r := tr.RecentTraffic(0)[0]; r.System != "A" || r.Timeslot != 3 || r.DurationMs != 9_500 || r.EndReason != TrafficEndReleased {
		t.Errorf("ended run = %+v", r)
	}

	// The same timeslot on another system is another run.
	publish(events.KindTrafficEnd, end(b3, 8_000, TrafficEndTimeout))
	publish(events.KindTrafficEnd, end(a4, 9_000, TrafficEndControlLost))
	waitFor("all runs ended", func() bool { return len(tr.ActiveTraffic()) == 0 })
	waitFor("the log to hold its two newest", func() bool {
		r := tr.RecentTraffic(0)
		return len(r) == 2 && r[0].Timeslot == 4
	})
	// Capacity 2: the newest two, newest first; the first end fell out.
	r := tr.RecentTraffic(0)
	if r[0].System != "A" || r[0].Timeslot != 4 || r[1].System != "B" {
		t.Errorf("ended runs = %+v, want A/4 then B/3", r)
	}
	if one := tr.RecentTraffic(1); len(one) != 1 || one[0].Timeslot != 4 {
		t.Errorf("RecentTraffic(1) = %+v", one)
	}
}

func TestTrafficTrackerNeedsABus(t *testing.T) {
	if _, err := NewTrafficTracker(TrafficTrackerOptions{}); err == nil {
		t.Error("a tracker with no bus was accepted")
	}
}
