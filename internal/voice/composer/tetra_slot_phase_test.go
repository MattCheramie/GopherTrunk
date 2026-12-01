package composer

import (
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/radio/tetra"
)

// concurrentCarrier drives a demux with two tracked calls (markers 19 and 20,
// physical slots one and two timeslots apart) plus an untracked third call, for
// nFrames TDMA frames. A call's AACH usage marker decodes on one burst in
// markerEvery; the rest arrive with usage 0, as on a marginal carrier. drift
// adds one dibit of receiver slip every slipEvery frames.
func concurrentCarrier(d *tetraSlotDemux, frame []byte, nFrames, markerEvery, slipEvery int) {
	const base = 1000 // arbitrary absolute dibit index of the first burst
	for k := 0; k < nFrames; k++ {
		slip := 0
		if slipEvery > 0 {
			slip = k / slipEvery
		}
		lead := base + k*tetra.TDMAFrameDibits + slip
		usage := func(marker uint8) uint8 {
			if k%markerEvery == 0 {
				return marker
			}
			return 0
		}
		d.onBurstAt(frame, nil, lead, 1, usage(19))
		d.onBurstAt(frame, nil, lead+255, 2, usage(20))
		// Untracked call on a third slot: its AACH never decodes to a marker
		// GT follows, so nothing may route it into A or B.
		d.onBurstAt(frame, nil, lead+510, 3, 0)
		d.drainForTest()
	}
}

// TestTETRADemuxRoutesMarkerlessBurstsByFramePhaseUnderConcurrency is the
// #1001 concurrent-load regression: with two calls on the carrier, a burst
// whose AACH marker did not decode used to be dropped (concurrency guard),
// so each call kept only its marker-decoded bursts and the recording garbled
// as soon as a second slot keyed up. Each call now learns its TDMA-frame
// phase from its own marker-routed bursts and receives its marker-less ones;
// the untracked third slot still reaches nobody.
func TestTETRADemuxRoutesMarkerlessBurstsByFramePhaseUnderConcurrency(t *testing.T) {
	c, _, _ := mkBoundaryComposer(t, false, 50*time.Millisecond)
	d := mkDemux(c)
	frame := tetra.EncodeTCHS(make([]byte, 137), make([]byte, 137))
	oA, rsA := newDemuxOwner(c, "A", 19)
	oB, rsB := newDemuxOwner(c, "B", 20)
	d.addOwner(oA)
	d.addOwner(oB)

	const nFrames, markerEvery = 60, 3
	concurrentCarrier(d, frame, nFrames, markerEvery, 15)

	if !d.onAirConcurrent() {
		t.Fatal("fixture is not concurrent: the demux would take the single-call path")
	}
	// Each call loses at most the marker-less bursts before its phase is
	// confirmed (slotPhaseConfirmHits marker bursts in).
	minBursts := uint64(nFrames - slotPhaseConfirmHits*markerEvery)
	for _, tc := range []struct {
		name string
		o    *tetraSlotOwner
		rs   *recordingSink
	}{{"A", oA, rsA}, {"B", oB, rsB}} {
		got := tc.o.bursts.Load()
		if got < minBursts {
			t.Errorf("owner %s got %d of its %d bursts, want >= %d (marker-less bursts dropped under concurrency)",
				tc.name, got, nFrames, minBursts)
		}
		if got > nFrames {
			t.Errorf("owner %s got %d bursts, more than the %d it sent: another slot leaked in", tc.name, got, nFrames)
		}
		if n := len(tc.rs.rawFrames(tc.name)); uint64(n) != 2*got {
			t.Errorf("owner %s wrote %d speech frames for %d bursts", tc.name, n, got)
		}
	}
	if got := d.undecodedDrops.Load(); got < nFrames {
		t.Errorf("undecodedDrops = %d, want >= %d (every untracked-slot burst dropped)", got, nFrames)
	}
	if d.phaseRouted.Load() == 0 {
		t.Error("phaseRouted = 0")
	}
}

// TestTETRADemuxStrayMarkerRoutedByFramePhase: under concurrency a decoded but
// unowned traffic marker (an AACH miscorrected to a stray value) goes to the
// owner whose slot the burst rode, not to the floor and not to the other call.
func TestTETRADemuxStrayMarkerRoutedByFramePhase(t *testing.T) {
	c, _, _ := mkBoundaryComposer(t, false, 50*time.Millisecond)
	d := mkDemux(c)
	frame := tetra.EncodeTCHS(make([]byte, 137), make([]byte, 137))
	oA, _ := newDemuxOwner(c, "A", 19)
	oB, _ := newDemuxOwner(c, "B", 20)
	d.addOwner(oA)
	d.addOwner(oB)
	concurrentCarrier(d, frame, 12, 1, 0) // every marker decodes: phases confirmed
	a, b := oA.bursts.Load(), oB.bursts.Load()

	d.onBurstAt(frame, nil, 1000+20*tetra.TDMAFrameDibits+255, 2, 33) // B's slot, stray marker
	d.drainForTest()
	if got := oB.bursts.Load(); got != b+1 {
		t.Errorf("B bursts = %d, want %d", got, b+1)
	}
	if got := oA.bursts.Load(); got != a {
		t.Errorf("A bursts = %d, want %d (stray marker leaked to the wrong slot)", got, a)
	}
}

// TestTETRADemuxNoFramePhaseWithoutLead keeps the old behaviour when the burst
// position is unknown (onBurst): a marker-less burst under concurrency is
// dropped, as before.
func TestTETRADemuxNoFramePhaseWithoutLead(t *testing.T) {
	c, _, _ := mkBoundaryComposer(t, false, 50*time.Millisecond)
	d := mkDemux(c)
	frame := tetra.EncodeTCHS(make([]byte, 137), make([]byte, 137))
	oA, _ := newDemuxOwner(c, "A", 19)
	oB, _ := newDemuxOwner(c, "B", 20)
	d.addOwner(oA)
	d.addOwner(oB)
	concurrentCarrier(d, frame, 12, 1, 0)
	a := oA.bursts.Load()
	d.onBurstSync(frame, nil, 1, 0)
	if got := oA.bursts.Load(); got != a {
		t.Errorf("A bursts = %d, want %d", got, a)
	}
}

func TestSlotPhaseLearn(t *testing.T) {
	const F = tetra.TDMAFrameDibits
	t.Run("confirms after agreeing hits", func(t *testing.T) {
		var p slotPhase
		for i := 0; i < slotPhaseConfirmHits; i++ {
			if p.matches(100) {
				t.Fatalf("matched after %d hits", i)
			}
			p.learn(100 + i)
		}
		if !p.matches(100 + slotPhaseConfirmHits) {
			t.Fatal("not confirmed")
		}
		if p.matches(100 + 255) {
			t.Fatal("matched the next slot")
		}
	})
	t.Run("tracks slips across the frame wrap", func(t *testing.T) {
		var p slotPhase
		ph := F - 6
		for i := 0; i < 20; i++ {
			p.learn(ph)
			ph = (ph + 1) % F
		}
		if !p.matches(ph) || p.phase > 20 {
			t.Fatalf("phase %d hits %d after wrapping to %d", p.phase, p.hits, ph)
		}
	})
	t.Run("one stray burst does not move it", func(t *testing.T) {
		var p slotPhase
		for i := 0; i < 5; i++ {
			p.learn(300)
		}
		p.learn(555)
		p.learn(300)
		p.learn(555)
		if !p.matches(300) || p.matches(555) {
			t.Fatalf("phase moved to %d on non-consecutive strays", p.phase)
		}
	})
	t.Run("consecutive hits at a new phase move it", func(t *testing.T) {
		var p slotPhase
		for i := 0; i < 5; i++ {
			p.learn(300)
		}
		for i := 0; i < slotPhaseMoveHits; i++ {
			p.learn(555)
		}
		for i := 0; i < slotPhaseConfirmHits; i++ {
			p.learn(555)
		}
		if !p.matches(555) {
			t.Fatalf("phase %d hits %d, want 555", p.phase, p.hits)
		}
	})
	if phaseDist(1, F-1) != 2 || phaseDist(0, F/2) != F/2 {
		t.Fatal("phaseDist")
	}
}
