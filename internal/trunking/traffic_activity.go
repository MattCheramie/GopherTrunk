package trunking

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// Traffic activity states, carried in TrafficActivity.State.
const (
	TrafficStateStart = "start"
	TrafficStateEnd   = "end"
)

// Reasons a traffic run ended, carried in TrafficActivity.EndReason.
const (
	// TrafficEndReleased: the timeslot's access-assignment channel stopped
	// naming the usage marker (the slot went back to control, unallocated,
	// or to another marker).
	TrafficEndReleased = "released"
	// TrafficEndTimeout: the marker was not seen again for the hold time,
	// without the slot being seen in another use (the carrier faded).
	TrafficEndTimeout = "timeout"
	// TrafficEndGrantDecoded: a grant for the run was decoded after the
	// start had been announced, so it is an ordinary call from here on.
	TrafficEndGrantDecoded = "grant_decoded"
	// TrafficEndControlLost: the control channel lock was lost.
	TrafficEndControlLost = "cc_lost"
)

// TrafficActivity is the payload of events.KindTrafficStart and
// events.KindTrafficEnd (issue #1607): traffic seen on a decoded carrier that
// no decoded grant accounts for.
//
// On TETRA it is read from the access-assignment channel (AACH), which every
// downlink slot carries in clear even on a cell with air-interface
// encryption: a run of slots on one timeslot naming the same traffic usage
// marker is one channel allocation, i.e. one call. The grant that would name
// the talkgroup and the radios is ciphertext on such a cell, so the run is
// all there is: when it started, how long it lasted, on which timeslot.
//
// It is not a call. Nothing is followed, recorded or counted in the call
// log, and it only covers the carrier being decoded: a call the cell places
// on another carrier is not seen.
type TrafficActivity struct {
	System      string `json:"system"`
	Protocol    string `json:"protocol"`
	FrequencyHz uint32 `json:"frequency_hz"`
	// Timeslot is the TDMA timeslot, 1..4 on TETRA.
	Timeslot uint8 `json:"timeslot"`
	// UsageMarker is the traffic usage marker the slots carried (TETRA:
	// 4..63, EN 300 392-2 §21.4.7).
	UsageMarker uint8 `json:"usage_marker"`
	// State is TrafficStateStart or TrafficStateEnd.
	State string `json:"state"`
	// StartedAt is when the marker was first seen. The start event itself
	// comes about a second later (the run has to be confirmed, and a
	// rebroadcast grant given the chance to explain it).
	StartedAt time.Time `json:"started_at"`
	// DurationMs is the signal time from the first to the last slot seen
	// with the marker, so far (start) or in all (end).
	DurationMs int64 `json:"duration_ms"`
	// Slots counts the slots seen with the marker.
	Slots int `json:"slots"`
	// Encrypted says the cell sent air-interface-encrypted signalling
	// around this run, which is the usual reason no grant could be read.
	// It does not prove the voice is encrypted. False means the cell's
	// signalling is clear and the grant was simply missed.
	Encrypted bool `json:"encrypted"`
	// EndReason is set on an end event: one of the TrafficEnd* values.
	EndReason string `json:"end_reason,omitempty"`
	// At is when this event was produced.
	At time.Time `json:"at"`
}

// TrafficTracker keeps the traffic runs that are in progress and a bounded
// log of the ones that ended, from the events.KindTrafficStart /
// KindTrafficEnd stream, for GET /api/v1/traffic. Like GrantTracker it is a
// non-blocking bus subscriber whose per-event work is a map update and a
// ring append.
type TrafficTracker struct {
	now func() time.Time

	sub       *events.Subscription
	runDone   chan struct{}
	closeOnce sync.Once

	mu     sync.Mutex
	active map[trafficKey]TrafficActivity
	ring   []TrafficActivity // ended runs, fixed-capacity ring
	head   int
	size   int
}

// trafficKey names one run: a carrier's timeslot can hold one at a time.
type trafficKey struct {
	system   string
	freqHz   uint32
	timeslot uint8
}

// TrafficTrackerOptions configure a TrafficTracker.
type TrafficTrackerOptions struct {
	// Bus is the event bus to subscribe to. Required.
	Bus *events.Bus
	// Capacity is how many ended runs are retained. Default
	// DefaultTrafficLogCapacity.
	Capacity int
	// Now is injectable for tests; defaults to time.Now.
	Now func() time.Time
}

// DefaultTrafficLogCapacity is the ended-run ring size when Capacity is unset.
const DefaultTrafficLogCapacity = 1024

// NewTrafficTracker validates opts and returns a tracker that has already
// subscribed to the bus. Call Run to start draining.
func NewTrafficTracker(opts TrafficTrackerOptions) (*TrafficTracker, error) {
	if opts.Bus == nil {
		return nil, errors.New("trunking: TrafficTracker requires an events.Bus")
	}
	if opts.Capacity <= 0 {
		opts.Capacity = DefaultTrafficLogCapacity
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &TrafficTracker{
		now:     opts.Now,
		sub:     opts.Bus.Subscribe(),
		runDone: make(chan struct{}),
		active:  make(map[trafficKey]TrafficActivity),
		ring:    make([]TrafficActivity, opts.Capacity),
	}, nil
}

// Run drains traffic events until ctx cancels or the bus closes.
func (t *TrafficTracker) Run(ctx context.Context) error {
	defer close(t.runDone)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-t.sub.C:
			if !ok {
				return nil
			}
			if ev.Kind != events.KindTrafficStart && ev.Kind != events.KindTrafficEnd {
				continue
			}
			if a, ok := ev.Payload.(TrafficActivity); ok {
				t.record(ev.Kind, a)
			}
		}
	}
}

func (t *TrafficTracker) record(kind events.Kind, a TrafficActivity) {
	if a.At.IsZero() {
		a.At = t.now()
	}
	key := trafficKey{system: a.System, freqHz: a.FrequencyHz, timeslot: a.Timeslot}
	t.mu.Lock()
	defer t.mu.Unlock()
	if kind == events.KindTrafficStart {
		t.active[key] = a
		return
	}
	delete(t.active, key)
	t.ring[t.head] = a
	t.head = (t.head + 1) % len(t.ring)
	if t.size < len(t.ring) {
		t.size++
	}
}

// ActiveTraffic returns the runs in progress, oldest first. DurationMs is brought up
// to the time of the call from StartedAt, since a run publishes nothing
// between its start and its end.
func (t *TrafficTracker) ActiveTraffic() []TrafficActivity {
	now := t.now()
	t.mu.Lock()
	out := make([]TrafficActivity, 0, len(t.active))
	for _, a := range t.active {
		if d := now.Sub(a.StartedAt).Milliseconds(); d > a.DurationMs {
			a.DurationMs = d
		}
		out = append(out, a)
	}
	t.mu.Unlock()
	sortTraffic(out)
	return out
}

// RecentTraffic returns up to limit ended runs, newest first. A limit <= 0 returns
// every retained run.
func (t *TrafficTracker) RecentTraffic(limit int) []TrafficActivity {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := t.size
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]TrafficActivity, 0, n)
	for i := 0; i < n; i++ {
		idx := (t.head - 1 - i + len(t.ring)) % len(t.ring)
		out = append(out, t.ring[idx])
	}
	return out
}

// sortTraffic orders runs by start time, then system, frequency and
// timeslot, so a snapshot of a map reads the same on every call.
func sortTraffic(a []TrafficActivity) {
	less := func(x, y TrafficActivity) bool {
		if !x.StartedAt.Equal(y.StartedAt) {
			return x.StartedAt.Before(y.StartedAt)
		}
		if x.System != y.System {
			return x.System < y.System
		}
		if x.FrequencyHz != y.FrequencyHz {
			return x.FrequencyHz < y.FrequencyHz
		}
		return x.Timeslot < y.Timeslot
	}
	// Insertion sort: a handful of entries at most (four timeslots a carrier).
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && less(a[j], a[j-1]); j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

// Close releases the bus subscription and waits for Run to drain.
func (t *TrafficTracker) Close() error {
	t.closeOnce.Do(func() {
		t.sub.Close()
		select {
		case <-t.runDone:
		case <-time.After(time.Second):
		}
	})
	return nil
}
