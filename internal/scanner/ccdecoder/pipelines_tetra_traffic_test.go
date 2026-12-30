package ccdecoder

import (
	"io"
	"log/slog"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// replayTETRATraffic runs a capture through the production TETRA control
// pipeline and returns the traffic.start / traffic.end events it published,
// in order, plus the pipeline (for a follow-up MarkLost).
func replayTETRATraffic(t *testing.T, iq []complex64, rateHz float64) (*tetraPipeline, func() []trunking.TrafficActivity) {
	t.Helper()
	bus := events.NewBus(4096)
	t.Cleanup(bus.Close)
	sub := bus.Subscribe()
	pp, err := newTETRAPipeline(PipelineOptions{
		Bus:        bus,
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		SystemName: "traffic", FrequencyHz: 467_912_500,
		SampleRateHz: rateHz,
		System: trunking.System{
			Name: "traffic", Protocol: trunking.ProtocolTETRA,
			ControlChannels: []uint32{467_912_500},
		},
	})
	if err != nil {
		t.Fatalf("newTETRAPipeline: %v", err)
	}
	p := pp.(*tetraPipeline)
	const chunk = 4096
	for pos := 0; pos < len(iq); pos += chunk {
		p.Process(iq[pos:min(pos+chunk, len(iq))])
	}
	drain := func() []trunking.TrafficActivity {
		var out []trunking.TrafficActivity
		for {
			select {
			case ev := <-sub.C:
				if ev.Kind != events.KindTrafficStart && ev.Kind != events.KindTrafficEnd {
					continue
				}
				a, ok := ev.Payload.(trunking.TrafficActivity)
				if !ok {
					t.Fatalf("%s payload is %T, want trunking.TrafficActivity", ev.Kind, ev.Payload)
				}
				if want := map[events.Kind]string{
					events.KindTrafficStart: trunking.TrafficStateStart,
					events.KindTrafficEnd:   trunking.TrafficStateEnd,
				}[ev.Kind]; a.State != want {
					t.Errorf("%s carries state %q, want %q", ev.Kind, a.State, want)
				}
				out = append(out, a)
			default:
				return out
			}
		}
	}
	return p, drain
}

// TestTETRATrafficActivityOnRealAir pins the traffic-activity report (#1607)
// on the real-air control-channel capture. Its timeslot 3 carries a traffic
// channel (the access-assignment channel names usage marker 10 in every frame
// of the capture) and no grant for it decodes in these two seconds, so it is
// exactly what the feature exists to report: one run, on timeslot 3, marker
// 10.
//
// The same capture holds the trap the slot clock is there for. In frame 18
// the AACH's fields are access fields, not a usage marker (EN 300 392-2
// §21.4.7.2), and read the ordinary way timeslots 3 and 4 both say "traffic,
// marker 9" there. Nothing may be reported for marker 9, nor for timeslot 4
// (assigned control in every other frame). This capture alone does not hold
// the frame-18 rule in place, though: one marker a multiframe is 1.02 s
// apart, just past the gap a run is built across. The rule's own test is
// tetra.TestFrame18IsNotReadAsAUsageMarker.
func TestTETRATrafficActivityOnRealAir(t *testing.T) {
	iq := loadCS16(t, marginalCCFixture)
	p, drain := replayTETRATraffic(t, iq, 144_000)

	got := drain()
	if len(got) != 1 {
		t.Fatalf("published %d traffic events, want exactly one start: %+v", len(got), got)
	}
	a := got[0]
	if a.State != trunking.TrafficStateStart {
		t.Fatalf("event state = %q, want start: %+v", a.State, a)
	}
	if a.Timeslot != 3 || a.UsageMarker != 10 {
		t.Errorf("run on timeslot %d with usage marker %d, want timeslot 3, marker 10", a.Timeslot, a.UsageMarker)
	}
	if a.System != "traffic" || a.Protocol != "tetra" || a.FrequencyHz != 467_912_500 {
		t.Errorf("run identity = %q / %q / %d Hz", a.System, a.Protocol, a.FrequencyHz)
	}
	// The run is announced once the marker has stood for 1.1 s of signal; the
	// duration runs to the last slot seen with it.
	if a.DurationMs < 950 || a.DurationMs > 1500 {
		t.Errorf("duration at the start event = %d ms, want 950..1500", a.DurationMs)
	}
	if a.Slots < 15 {
		t.Errorf("only %d slots counted at the start event; the capture has one a frame", a.Slots)
	}
	if a.Encrypted {
		t.Errorf("run marked as on an encrypting cell; the capture has no encrypted signalling")
	}
	if a.StartedAt.IsZero() || a.At.Before(a.StartedAt) {
		t.Errorf("timestamps: started %v, event at %v", a.StartedAt, a.At)
	}

	// Losing the control channel ends the run, with the whole of it counted:
	// the marker is on air from the capture's first frames to its last.
	p.cc.MarkLost()
	end := drain()
	if len(end) != 1 || end[0].State != trunking.TrafficStateEnd {
		t.Fatalf("after MarkLost got %+v, want one end event", end)
	}
	e := end[0]
	if e.Timeslot != 3 || e.UsageMarker != 10 || e.EndReason != trunking.TrafficEndControlLost {
		t.Errorf("end event = timeslot %d, marker %d, reason %q", e.Timeslot, e.UsageMarker, e.EndReason)
	}
	if e.DurationMs < 1700 || e.DurationMs > 2000 {
		t.Errorf("run lasted %d ms, want about 1.9 s (the capture is 2 s)", e.DurationMs)
	}
	if !e.StartedAt.Equal(a.StartedAt) {
		t.Errorf("end event's started_at %v differs from the start event's %v", e.StartedAt, a.StartedAt)
	}
}

// TestTETRATrafficActivityQuietOnControlOnlyCarrier is the control case: the
// real-air SCBS capture carries a common control channel on timeslot 1 and
// sync bursts in the other three, and no traffic. Nothing is reported.
func TestTETRATrafficActivityQuietOnControlOnlyCarrier(t *testing.T) {
	iq := loadCS16(t, "../../../cmd/gophertrunk/testdata/tetra-scbs-cc.cs16")
	p, drain := replayTETRATraffic(t, iq, 50_000)
	if ok, _ := p.BSCHCounts(); ok < 40 {
		t.Fatalf("only %d sync bursts decoded; the capture did not replay", ok)
	}
	p.cc.MarkLost()
	if got := drain(); len(got) != 0 {
		t.Errorf("published traffic events on a carrier with no traffic: %+v", got)
	}
}
