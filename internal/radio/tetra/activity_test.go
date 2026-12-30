package tetra

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// TestSlotClockNamesSlotsFromSyncBursts pins the clock against slots worked
// out by hand. The first sync burst sits at stream position 1000 and says it
// is timeslot 2 (sent as 1) of frame 17, multiframe 60: the last multiframe
// of the hyperframe, so the slots after it run through frame 18 and wrap to
// frame 1 of multiframe 1.
func TestSlotClockNamesSlotsFromSyncBursts(t *testing.T) {
	var k slotClock
	first := SyncPDU{TN: 1, FN: 17, MN: 60}
	k.noteSync(1000, first)
	if _, _, ok := k.slotAt(1000 + 255); ok {
		t.Fatal("clock read after one sync burst; it takes two that agree")
	}
	// Four slots (one frame) on: timeslot 2 of frame 18, a dibit late.
	k.noteSync(1000+4*255+1, SyncPDU{TN: 1, FN: 18, MN: 60})

	for _, c := range []struct {
		slots  int // slots after the first sync burst
		tn, fn uint8
	}{
		{0, 2, 17}, {1, 3, 17}, {2, 4, 17},
		{3, 1, 18}, {4, 2, 18}, {6, 4, 18},
		{7, 1, 1}, // multiframe 1 of the next hyperframe
		{8, 2, 1}, {11, 1, 2},
		{7 + 17*4, 1, 18}, {7 + 18*4, 1, 1},
		{-1, 1, 17}, {-4, 2, 16},
	} {
		tn, fn, ok := k.slotAt(1000 + c.slots*255)
		if !ok || tn != c.tn || fn != c.fn {
			t.Errorf("slot %+d: got timeslot %d frame %d (ok=%v), want timeslot %d frame %d",
				c.slots, tn, fn, ok, c.tn, c.fn)
		}
	}

	// A detector hit inside a burst's payload is not a slot: 92 dibits off
	// the grid (the offset seen on real captures) reads as nothing, while
	// the few dibits a marginal carrier's bursts slip still do.
	if _, _, ok := k.slotAt(1000 + 9*255 + 92); ok {
		t.Error("a position 92 dibits off the slot grid was given a timeslot")
	}
	// (The clock stands on the second burst, which was itself a dibit late.)
	if tn, _, ok := k.slotAt(1000 + 9*255 - 2); !ok || tn != 3 {
		t.Errorf("a slot 3 dibits early of the grid: timeslot %d (ok=%v), want 3", tn, ok)
	}
	if _, _, ok := k.slotAt(1000 + 9*255 - 4); ok {
		t.Error("a slot 5 dibits off the grid was given a timeslot")
	}

	// Past three multiframes with no sync burst the clock is not read.
	if _, _, ok := k.slotAt(1000 + 4*255 + 3*18*4*255 + 4*255); ok {
		t.Error("clock still read more than three multiframes after its last sync burst")
	}
}

// TestSlotClockNeedsTwoBurstsToMove: a sync burst that disagrees with the
// clock (a BSCH mis-corrected to a valid block naming another slot) does not
// move it; two that agree with each other do.
func TestSlotClockNeedsTwoBurstsToMove(t *testing.T) {
	var k slotClock
	k.noteSync(0, SyncPDU{TN: 0, FN: 1, MN: 1})
	k.noteSync(4*255, SyncPDU{TN: 0, FN: 2, MN: 1})
	read := func(pos int) (uint8, uint8) {
		t.Helper()
		tn, fn, ok := k.slotAt(pos)
		if !ok {
			t.Fatalf("clock not readable at %d", pos)
		}
		return tn, fn
	}
	if tn, fn := read(8 * 255); tn != 1 || fn != 3 {
		t.Fatalf("frame 3 reads timeslot %d frame %d", tn, fn)
	}

	// One burst claiming timeslot 3 where the clock has timeslot 1.
	k.noteSync(8*255, SyncPDU{TN: 2, FN: 3, MN: 1})
	if tn, fn := read(12 * 255); tn != 1 || fn != 4 {
		t.Errorf("one disagreeing burst moved the clock: timeslot %d frame %d, want 1 / 4", tn, fn)
	}
	// The old numbering carries on: the stray is forgotten.
	k.noteSync(12*255, SyncPDU{TN: 0, FN: 4, MN: 1})

	// The cell really renumbers (two bursts agree on a new numbering).
	k.noteSync(16*255, SyncPDU{TN: 3, FN: 9, MN: 7})
	k.noteSync(20*255, SyncPDU{TN: 3, FN: 10, MN: 7})
	if tn, fn := read(21 * 255); tn != 1 || fn != 11 {
		t.Errorf("after two agreeing bursts: timeslot %d frame %d, want 1 / 11", tn, fn)
	}

	// Values a SYNC PDU cannot carry are ignored.
	before := k
	k.noteSync(24*255, SyncPDU{TN: 0, FN: 19, MN: 7})
	k.noteSync(24*255, SyncPDU{TN: 0, FN: 0, MN: 7})
	k.noteSync(24*255, SyncPDU{TN: 0, FN: 1, MN: 61})
	if k != before {
		t.Error("a SYNC PDU with an impossible frame or multiframe number changed the clock")
	}
}

// simSlot says what one downlink slot of the simulated cell looks like to the
// decoder.
type simSlot int

const (
	simMissing simSlot = iota // no burst detected
	simSync                   // a sync burst with a CRC-clean SYNC PDU
	simAACH                   // a normal burst with a confident AACH
	simNoise                  // a normal burst whose AACH is not confident
)

// simCell lays a cell's downlink out slot by slot and feeds a control channel
// what its decoder would report: sync bursts with their SYNC PDU, and every
// other slot's access-assignment. look is asked for each slot by timeslot
// (1..4) and frame (1..18).
type simCell struct {
	t     *testing.T
	cc    *ControlChannel
	sub   *events.Subscription
	clock *time.Time

	origin int // stream position of slot 0
	n      int // slots laid out since origin
	idx    int // hyperframe slot of slot n
	look   func(tn, fn uint8) (simSlot, AccessAssign)
}

const simSlotTime = time.Second * ndbSlotDibits / tetraDibitsPerSecond

func newSimCell(t *testing.T) *simCell {
	t.Helper()
	bus := events.NewBus(1024)
	t.Cleanup(bus.Close)
	clock := time.Unix(1_800_000_000, 0).UTC()
	s := &simCell{t: t, clock: &clock, sub: bus.Subscribe(), origin: 500, idx: 5 * 72}
	s.cc = New(Options{
		Bus: bus, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		SystemName: "Sim", FrequencyHz: 467_912_500,
		Now: func() time.Time { return *s.clock },
	})
	s.cc.learnMainCarrier(2716)
	return s
}

// traffic, control and idle are the access-assignments of a traffic slot with
// the given usage marker, the common control channel, and an unallocated
// slot. frame18 is what the real-air capture shows in frame 18 on every
// timeslot but the first: header 2 with the cell's access field, 9, which
// read as a usage marker would be traffic.
func traffic(marker uint8) AccessAssign {
	return AccessAssign{Header: 3, Field1: marker, Field2: marker}
}

var (
	control = AccessAssign{Header: 0, Field1: 9, Field2: 9}
	idle    = AccessAssign{Header: 2, Field1: DLUsageUnallocated, Field2: 9}
	frame18 = AccessAssign{Header: 2, Field1: 9, Field2: 9}
)

// cellWith is a cell with the common control channel on timeslot 1, sync
// bursts filling timeslot 2, and timeslots 3 and 4 as given. Frame 18 is as
// on real air.
func cellWith(ts3, ts4 func() (simSlot, AccessAssign)) func(tn, fn uint8) (simSlot, AccessAssign) {
	return func(tn, fn uint8) (simSlot, AccessAssign) {
		switch {
		case tn == 1:
			return simAACH, control
		case tn == 2:
			return simSync, AccessAssign{}
		case fn == 18:
			return simAACH, frame18
		case tn == 3:
			return ts3()
		}
		return ts4()
	}
}

func slotIdle() (simSlot, AccessAssign) { return simAACH, idle }

func slotTraffic(marker uint8) func() (simSlot, AccessAssign) {
	return func() (simSlot, AccessAssign) { return simAACH, traffic(marker) }
}

// run lays out the given number of slots.
func (s *simCell) run(slots int) {
	s.t.Helper()
	for i := 0; i < slots; i++ {
		tn := uint8(s.idx%4) + 1
		fn := uint8(s.idx/4%18) + 1
		mn := uint8(s.idx/72) + 1
		pos := s.origin + s.n*ndbSlotDibits
		kind, aa := s.look(tn, fn)
		switch kind {
		case simSync:
			s.cc.observeSyncBurst(pos, SyncPDU{TN: tn - 1, FN: fn, MN: mn})
		case simAACH:
			s.cc.observeSlotAACH(pos, aa, true)
		case simNoise:
			s.cc.observeSlotAACH(pos, aa, false)
		}
		s.n++
		s.idx = (s.idx + 1) % hyperframeSlots
		*s.clock = s.clock.Add(simSlotTime)
		s.cc.tickTraffic(s.origin + s.n*ndbSlotDibits)
	}
}

func (s *simCell) frames(n int) { s.t.Helper(); s.run(4 * n) }

// seconds lays out about d of signal, in whole frames.
func (s *simCell) seconds(d float64) {
	s.t.Helper()
	s.frames(int(d*tetraDibitsPerSecond/tdmaFrameDibits + 0.5))
}

// resync is the receiver starting its dibit index over (ResyncReset): the
// cell carries on, a fraction of a slot off the old grid.
func (s *simCell) resync() {
	s.cc.ResyncReset()
	s.origin, s.n = 97, 0
}

func (s *simCell) events() []trunking.TrafficActivity {
	s.t.Helper()
	var out []trunking.TrafficActivity
	for {
		select {
		case ev := <-s.sub.C:
			if ev.Kind != events.KindTrafficStart && ev.Kind != events.KindTrafficEnd {
				continue
			}
			out = append(out, ev.Payload.(trunking.TrafficActivity))
		default:
			return out
		}
	}
}

// one returns the single event published since the last look.
func (s *simCell) one(state string) trunking.TrafficActivity {
	s.t.Helper()
	evs := s.events()
	if len(evs) != 1 || evs[0].State != state {
		s.t.Fatalf("want one %s event, got %+v", state, evs)
	}
	return evs[0]
}

func (s *simCell) none(why string) {
	s.t.Helper()
	if evs := s.events(); len(evs) != 0 {
		s.t.Fatalf("%s: got %+v", why, evs)
	}
}

// TestTrafficRunWithNoGrantIsReported: a traffic channel comes up on timeslot
// 3 with no grant decoded (an encrypting cell), lasts six seconds and is
// released. One start, one end, with the run's timeslot, marker and length.
func TestTrafficRunWithNoGrantIsReported(t *testing.T) {
	s := newSimCell(t)
	s.look = cellWith(slotIdle, slotIdle)
	s.seconds(2)
	s.none("idle cell")

	began := *s.clock
	s.look = cellWith(slotTraffic(10), slotIdle)
	s.seconds(1)
	s.none("a run is not announced in its first second")
	s.seconds(0.5)
	st := s.one(trunking.TrafficStateStart)
	if st.Timeslot != 3 || st.UsageMarker != 10 || st.Protocol != "tetra" ||
		st.System != "Sim" || st.FrequencyHz != 467_912_500 {
		t.Errorf("start event = %+v", st)
	}
	// The first traffic slot the tracker can read: timeslot 3 of the first
	// frame, or of the next when the first is a frame 18.
	if d := st.StartedAt.Sub(began); d < 0 || d > 7*simSlotTime {
		t.Errorf("started_at is %v after the run's first frame, want its first traffic slot", d)
	}
	if st.EndReason != "" || st.Encrypted {
		t.Errorf("start event carries end reason %q, encrypted %v", st.EndReason, st.Encrypted)
	}

	s.seconds(4.5)
	s.none("a run in progress publishes nothing")
	s.look = cellWith(slotIdle, slotIdle)
	s.seconds(1)
	end := s.one(trunking.TrafficStateEnd)
	if end.Timeslot != 3 || end.UsageMarker != 10 || end.EndReason != trunking.TrafficEndReleased {
		t.Errorf("end event = %+v", end)
	}
	// Six seconds of frames, less the frame 18s, which carry no marker.
	if end.DurationMs < 5900 || end.DurationMs > 6100 {
		t.Errorf("run lasted %d ms, want about 6000", end.DurationMs)
	}
	// 6 s is 106 frames (1020 dibits each at 18000 a second).
	if want := 106 * 17 / 18; end.Slots < want-2 || end.Slots > want+2 {
		t.Errorf("run counted %d slots, want about %d (one a frame, frames 1 to 17)", end.Slots, want)
	}
	if !end.StartedAt.Equal(st.StartedAt) {
		t.Errorf("end's started_at %v differs from the start's %v", end.StartedAt, st.StartedAt)
	}
	s.seconds(3)
	s.none("after the run ended")
}

// TestFrame18IsNotReadAsAUsageMarker: in frame 18 the AACH carries access
// fields where the other frames carry the usage marker (§21.4.7.2), and on
// real air they read as "traffic, marker 9" on every timeslot. No run may be
// built from them, on an idle timeslot or beside a real one.
func TestFrame18IsNotReadAsAUsageMarker(t *testing.T) {
	s := newSimCell(t)
	s.look = cellWith(slotIdle, slotIdle)
	s.seconds(2)
	// Stop right after a frame 18.
	for s.idx%72 != 0 {
		s.run(1)
	}
	for tn := 3; tn <= 4; tn++ {
		if r := s.cc.traffic.cur[tn-1]; r != nil {
			t.Errorf("timeslot %d holds a run with marker %d after frame 18", tn, r.marker)
		}
	}
	s.seconds(6)
	s.none("frame 18 access fields on an idle cell")

	// The same with a slower-building rule would announce a run: a marker
	// seen once a multiframe is still never three slots within a second of
	// each other, so check the count on a real run too.
	s.look = cellWith(slotTraffic(10), slotIdle)
	s.frames(18 * 3)
	s.one(trunking.TrafficStateStart)
	s.cc.MarkLost() // not locked: publishes nothing
	if r := s.cc.traffic.cur[2]; r == nil || r.hits != 17*3 {
		t.Errorf("three multiframes of traffic counted %v slots, want 51 (frames 1 to 17)", r)
	}
	if n := s.cc.traffic.next[2]; n != nil {
		t.Errorf("frame 18 left a second run building on the traffic timeslot: %+v", n)
	}
}

// TestTrafficRunWithAGrantIsACall: a run GopherTrunk decoded a grant for is
// an ordinary call and reports nothing here, whether the grant names the
// run's usage marker or (addressed by SSI alone) only assigns its timeslot.
func TestTrafficRunWithAGrantIsACall(t *testing.T) {
	for _, c := range []struct {
		name  string
		grant VoiceGrant
	}{
		{"by usage marker", VoiceGrant{DestSSI: 1001, CarrierNumber: 2716, TimeslotMap: 0b0010, UsageMarker: 10}},
		{"by timeslot", VoiceGrant{DestSSI: 1001, CarrierNumber: 2716, TimeslotMap: 0b0010}},
		{"by timeslot, two assigned", VoiceGrant{DestSSI: 1001, CarrierNumber: 2716, TimeslotMap: 0b0011}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSimCell(t)
			s.look = cellWith(slotIdle, slotIdle)
			s.seconds(2)
			s.cc.publishGrant(c.grant)
			s.seconds(0.2)
			s.look = cellWith(slotTraffic(10), slotIdle)
			s.seconds(5)
			s.look = cellWith(slotIdle, slotIdle)
			s.seconds(3)
			s.none("a granted call")
		})
	}
}

// TestGrantForSomethingElseDoesNotExplainARun: a grant for another usage
// marker, for another timeslot, for another carrier, one that assigns no
// timeslot, or one from long before the run leaves the run unexplained.
func TestGrantForSomethingElseDoesNotExplainARun(t *testing.T) {
	for _, c := range []struct {
		name  string
		grant VoiceGrant
		early float64 // seconds before the run begins
	}{
		{"another marker", VoiceGrant{CarrierNumber: 2716, TimeslotMap: 0b0010, UsageMarker: 11}, 0.2},
		{"another timeslot", VoiceGrant{CarrierNumber: 2716, TimeslotMap: 0b0100}, 0.2},
		{"timeslot 4 is the low bit, not timeslot 1", VoiceGrant{CarrierNumber: 2716, TimeslotMap: 0b0001}, 0.2},
		{"another carrier", VoiceGrant{CarrierNumber: 2718, TimeslotMap: 0b0010, UsageMarker: 10}, 0.2},
		{"back to the control channel", VoiceGrant{CarrierNumber: 2716, TimeslotMap: 0, UsageMarker: 10}, 0.2},
		{"an earlier call's", VoiceGrant{CarrierNumber: 2716, TimeslotMap: 0b0010, UsageMarker: 10}, 8},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSimCell(t)
			s.look = cellWith(slotIdle, slotIdle)
			s.seconds(2)
			s.cc.publishGrant(c.grant)
			s.seconds(c.early)
			s.look = cellWith(slotTraffic(10), slotIdle)
			s.seconds(2)
			if st := s.one(trunking.TrafficStateStart); st.Timeslot != 3 || st.UsageMarker != 10 {
				t.Errorf("start event = %+v", st)
			}
		})
	}
}

// TestLateGrantEndsTheReport: the first copy of a grant is missed, the run is
// announced, and the grant's rebroadcast then decodes. The run is a call from
// there on: the report ends with that reason and stays silent.
func TestLateGrantEndsTheReport(t *testing.T) {
	s := newSimCell(t)
	s.look = cellWith(slotTraffic(10), slotIdle)
	s.seconds(2)
	s.one(trunking.TrafficStateStart)

	s.cc.publishGrant(VoiceGrant{DestSSI: 1001, CarrierNumber: 2716, TimeslotMap: 0b0010, UsageMarker: 10})
	s.seconds(0.1)
	end := s.one(trunking.TrafficStateEnd)
	if end.EndReason != trunking.TrafficEndGrantDecoded || end.Timeslot != 3 {
		t.Errorf("end event = %+v", end)
	}
	s.seconds(4)
	s.look = cellWith(slotIdle, slotIdle)
	s.seconds(3)
	s.none("a run that became a call")
}

// TestNoiseNeverStartsARun: an AACH that is not a confident decode says
// nothing, a lone confident "traffic" slot is not a run, and a detector hit
// off the slot grid is not a slot.
func TestNoiseNeverStartsARun(t *testing.T) {
	s := newSimCell(t)
	s.look = cellWith(func() (simSlot, AccessAssign) { return simNoise, traffic(10) }, slotIdle)
	s.seconds(6)
	s.none("unconfident AACHs")

	// One stray confident marker every two seconds.
	s.look = cellWith(slotIdle, slotIdle)
	for i := 0; i < 5; i++ {
		s.seconds(2)
		for s.idx%4 != 2 || s.idx/4%18 == 17 {
			s.run(1)
		}
		pos := s.origin + s.n*ndbSlotDibits
		s.cc.observeSlotAACH(pos, traffic(10), true)
	}
	s.seconds(2)
	s.none("stray single markers")

	// Confident "traffic" at a position that is not a slot.
	for i := 0; i < 400; i++ {
		s.run(1)
		s.cc.observeSlotAACH(s.origin+s.n*ndbSlotDibits+92, traffic(12), true)
	}
	s.none("off-grid detector hits")
}

// TestRunEndsWhenItsCarrierFades: the marker simply stops being decoded, with
// nothing else read on its timeslot. The run is held two seconds and ended as
// a timeout, with its length taken to the last slot that was seen.
func TestRunEndsWhenItsCarrierFades(t *testing.T) {
	s := newSimCell(t)
	s.look = cellWith(slotTraffic(10), slotIdle)
	s.seconds(3)
	s.one(trunking.TrafficStateStart)

	// Timeslot 3 fades; the rest of the cell still decodes.
	s.look = cellWith(func() (simSlot, AccessAssign) { return simMissing, AccessAssign{} }, slotIdle)
	s.seconds(1.8)
	s.none("inside the hold time")
	s.seconds(0.4)
	end := s.one(trunking.TrafficStateEnd)
	if end.EndReason != trunking.TrafficEndTimeout {
		t.Errorf("end reason = %q, want timeout", end.EndReason)
	}
	if end.DurationMs < 2900 || end.DurationMs > 3100 {
		t.Errorf("run lasted %d ms, want about 3000 (the fade is not part of it)", end.DurationMs)
	}

	// A fade shorter than the hold time does not split a run.
	s.look = cellWith(slotTraffic(12), slotIdle)
	s.seconds(3)
	s.one(trunking.TrafficStateStart)
	s.look = cellWith(func() (simSlot, AccessAssign) { return simNoise, AccessAssign{} }, slotIdle)
	s.seconds(1.5)
	s.look = cellWith(slotTraffic(12), slotIdle)
	s.seconds(2)
	s.none("a 1.5 s fade inside a run")
}

// TestRunEndsWhenNothingDecodes: the whole carrier goes, so no slot is
// observed at all; only the stream position moves on. The run still ends.
func TestRunEndsWhenNothingDecodes(t *testing.T) {
	s := newSimCell(t)
	s.look = cellWith(slotTraffic(10), slotIdle)
	s.seconds(3)
	s.one(trunking.TrafficStateStart)
	s.look = func(uint8, uint8) (simSlot, AccessAssign) { return simMissing, AccessAssign{} }
	s.seconds(2.5)
	if end := s.one(trunking.TrafficStateEnd); end.EndReason != trunking.TrafficEndTimeout {
		t.Errorf("end reason = %q, want timeout", end.EndReason)
	}
}

// TestOneCallAfterAnotherOnATimeslot: a run ends and the next call takes the
// timeslot with another marker at once. Two runs, each with its own events,
// in order; and a second timeslot's run is told apart.
func TestOneCallAfterAnotherOnATimeslot(t *testing.T) {
	s := newSimCell(t)
	s.look = cellWith(slotTraffic(10), slotIdle)
	s.seconds(3)
	s.one(trunking.TrafficStateStart)

	s.look = cellWith(slotTraffic(21), slotTraffic(33))
	s.seconds(3)
	evs := s.events()
	if len(evs) != 3 {
		t.Fatalf("want end(10), start(21), start(33) in some order, got %+v", evs)
	}
	seen := map[[2]uint8]string{}
	for _, e := range evs {
		seen[[2]uint8{e.Timeslot, e.UsageMarker}] += e.State
	}
	if seen[[2]uint8{3, 10}] != "end" || seen[[2]uint8{3, 21}] != "start" || seen[[2]uint8{4, 33}] != "start" {
		t.Errorf("events by timeslot and marker = %v", seen)
	}
	// The first call's end comes before the start of the call that took its
	// timeslot.
	for _, e := range evs {
		if e.Timeslot != 3 {
			continue
		}
		if e.UsageMarker != 10 {
			t.Errorf("timeslot 3: marker %d announced before marker 10 ended", e.UsageMarker)
		}
		break
	}
	// The second call is timed from its own first slot.
	for _, e := range evs {
		if e.UsageMarker == 21 && (e.DurationMs < 1000 || e.DurationMs > 1400) {
			t.Errorf("second run's duration at its start = %d ms", e.DurationMs)
		}
	}
}

// TestRunSurvivesAReceiverResync: the receiver starts its dibit index over
// in the middle of a run. The run is neither ended nor announced twice, and
// its length runs across the restart.
func TestRunSurvivesAReceiverResync(t *testing.T) {
	s := newSimCell(t)
	s.look = cellWith(slotTraffic(10), slotIdle)
	s.seconds(2)
	st := s.one(trunking.TrafficStateStart)

	s.resync()
	s.seconds(2)
	s.resync()
	s.seconds(2)
	s.none("resyncs inside a run")

	s.look = cellWith(slotIdle, slotIdle)
	s.seconds(1)
	end := s.one(trunking.TrafficStateEnd)
	if end.DurationMs < 5800 || end.DurationMs > 6100 {
		t.Errorf("run lasted %d ms across two resyncs, want about 6000", end.DurationMs)
	}
	if !end.StartedAt.Equal(st.StartedAt) {
		t.Errorf("started_at changed across the resync")
	}
}

// TestRunEndsWithTheControlChannel: losing the lock ends every announced run.
func TestRunEndsWithTheControlChannel(t *testing.T) {
	s := newSimCell(t)
	s.cc.maybeLock(LockState{FrequencyHz: 467_912_500, MCC: 250, MNC: 13})
	s.look = cellWith(slotTraffic(10), slotTraffic(11))
	s.seconds(2)
	if evs := s.events(); len(evs) != 2 {
		t.Fatalf("want two starts, got %+v", evs)
	}
	s.cc.MarkLost()
	evs := s.events()
	if len(evs) != 2 {
		t.Fatalf("want two ends on cc lost, got %+v", evs)
	}
	for _, e := range evs {
		if e.State != trunking.TrafficStateEnd || e.EndReason != trunking.TrafficEndControlLost {
			t.Errorf("event on cc lost = %+v", e)
		}
	}
	// Nothing is left to end a second time.
	s.look = cellWith(slotIdle, slotIdle)
	s.seconds(3)
	s.none("after cc lost")
}

// TestEncryptedCellIsSaid: a run is marked as on an encrypting cell when the
// cell sent air-interface-encrypted signalling around it, which takes two
// such PDUs (one block of noise can pass the CRC and read as one).
func TestEncryptedCellIsSaid(t *testing.T) {
	start := func(encryptedPDUs int) trunking.TrafficActivity {
		s := newSimCell(t)
		s.look = cellWith(slotIdle, slotIdle)
		s.seconds(2)
		for i := 0; i < encryptedPDUs; i++ {
			s.cc.traffic.noteEncrypted()
			s.seconds(0.1)
		}
		s.look = cellWith(slotTraffic(10), slotIdle)
		s.seconds(2)
		return s.one(trunking.TrafficStateStart)
	}
	if start(0).Encrypted {
		t.Error("clear cell: run marked encrypted")
	}
	if start(1).Encrypted {
		t.Error("one encrypted PDU: run marked encrypted")
	}
	if !start(2).Encrypted {
		t.Error("two encrypted PDUs before the run: run not marked encrypted")
	}

	// Encrypted signalling long before the run says nothing about it.
	s := newSimCell(t)
	s.look = cellWith(slotIdle, slotIdle)
	s.cc.traffic.noteEncrypted()
	s.cc.traffic.noteEncrypted()
	s.seconds(40)
	s.look = cellWith(slotTraffic(10), slotIdle)
	s.seconds(2)
	if s.one(trunking.TrafficStateStart).Encrypted {
		t.Error("encrypted signalling 40 s earlier marked the run encrypted")
	}
}

// TestEncryptedMACResourceIsNoted: the hook itself. A MAC-RESOURCE whose
// encryption mode is not zero, decoded off the air, is what marks the cell.
func TestEncryptedMACResourceIsNoted(t *testing.T) {
	s := newSimCell(t)
	clear := buildMACResourceBits(t, 0)
	enc := buildMACResourceBits(t, 2)
	s.cc.ingestMACPDU(clear)
	if s.cc.traffic.encSeen != 0 {
		t.Fatal("a clear MAC-RESOURCE counted as encrypted")
	}
	s.cc.ingestMACPDU(enc)
	s.cc.ingestMACPDU(enc)
	if s.cc.traffic.encSeen != 2 {
		t.Fatalf("two encrypted MAC-RESOURCEs counted as %d", s.cc.traffic.encSeen)
	}
}

// buildMACResourceBits lays out a single-block downlink MAC-RESOURCE header
// (§21.4.3.1, table 21.55) addressed to an SSI, with no TM-SDU: PDU type 00,
// fill bit, position of grant, 2-bit encryption mode, random access flag,
// 6-bit length indication (in octets), 3-bit address type 001 (SSI), 24-bit
// address, then the power control, slot granting and channel allocation
// flags, all clear.
func buildMACResourceBits(t *testing.T, encryptionMode uint8) []byte {
	t.Helper()
	var bits []byte
	put := func(v uint64, n int) {
		for i := n - 1; i >= 0; i-- {
			bits = append(bits, byte(v>>uint(i))&1)
		}
	}
	put(0, 2)                      // MAC-RESOURCE
	put(0, 1)                      // no fill bits
	put(0, 1)                      // position of grant
	put(uint64(encryptionMode), 2) // encryption mode
	put(0, 1)                      // random access flag
	put(6, 6)                      // length: 6 octets
	put(1, 3)                      // address type: SSI
	put(0x123456, 24)              // SSI
	put(0, 3)                      // power control, slot granting, channel allocation
	for len(bits) < 124 {
		bits = append(bits, 0)
	}
	m, ok := ParseMACResource(bits, false)
	if !ok || m.NullPDU || m.Encrypted != (encryptionMode != 0) || m.Address.SSI != 0x123456 {
		t.Fatalf("fixture does not parse as intended: ok=%v %+v", ok, m)
	}
	return bits
}
