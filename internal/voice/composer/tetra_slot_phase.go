package composer

import "github.com/MattCheramie/GopherTrunk/internal/radio/tetra"

// Frame-phase routing for the shared same-carrier TETRA demux (#1001).
//
// The demux routes a burst by its AACH downlink usage marker. When the marker
// does not decode (a marginal AACH), the burst carries no routable identity:
// with one call on the carrier it goes to that call through the TCH/S CRC gate,
// but with two or more slots busy it used to be dropped, because a valid CRC
// proves a burst is speech, not whose. That made audio garble exactly when the
// carrier was loaded (the 29 Aug X310 log: undecoded_drops=24784 and
// concurrency_suppressed=33125 against tch_frames=7052).
//
// A call stays on one physical timeslot, and the TMO downlink is continuous, so
// the burst's training-sequence position in the receiver's continuous dibit
// count, taken modulo one TDMA frame (1020 dibits), is the same for every burst
// of that call and differs by a whole slot (255 dibits) from every other call.
// Each owner learns that phase from its own marker-routed bursts; a burst with
// no routable marker then goes to the one owner whose confirmed phase it
// matches. A burst on a slot no owner has learned (an untracked call) matches
// nobody and is still dropped, so this cannot open the cross-slot leak the
// concurrency guard exists for.
//
// This does NOT use the SB-anchored slot index (TrafficExtractor.slotOf): that
// index is re-derived from every synchronisation burst and was measured to
// scatter one call's bursts across all four slot numbers on the reporter's
// captures. The phase here comes from the dibit count alone, and a receiver
// symbol slip moves it by a dibit or so, which the tracker follows.

const (
	// slotPhaseTolDibits is how far (circularly, in dibits) a burst's frame
	// phase may sit from an owner's learned phase and still match it. Slots are
	// 255 dibits apart, so this leaves a wide guard band while absorbing the
	// symbol slips that accumulate between two marker-routed bursts.
	slotPhaseTolDibits = 8
	// slotPhaseConfirmHits is how many agreeing marker-routed bursts an owner
	// needs before its phase is used to route marker-less bursts.
	slotPhaseConfirmHits = 3
	// slotPhaseMoveHits is how many consecutive agreeing marker-routed bursts at
	// a different phase it takes to move a learned phase. One disagreeing burst
	// is far more likely another call's burst whose AACH miscorrected to this
	// owner's marker than a call changing slot.
	slotPhaseMoveHits = 2
	// slotPhaseHitsCap bounds the confidence count.
	slotPhaseHitsCap = 64
)

// slotPhase is one owner's learned TDMA-frame phase. Touched only on the demux
// goroutine (onBurst), so it needs no lock.
type slotPhase struct {
	phase    int // burst lead mod tetra.TDMAFrameDibits
	hits     int // agreeing marker-routed bursts at phase (0 = nothing learned)
	cand     int // a competing phase seen since the last agreeing burst
	candHits int
}

// framePhase reduces an absolute burst lead to its TDMA-frame phase, or -1 for
// an unknown lead.
func framePhase(lead int) int {
	if lead < 0 {
		return -1
	}
	return lead % tetra.TDMAFrameDibits
}

// phaseDist is the circular distance between two frame phases.
func phaseDist(a, b int) int {
	d := a - b
	if d < 0 {
		d = -d
	}
	if alt := tetra.TDMAFrameDibits - d; alt < d {
		d = alt
	}
	return d
}

// learn folds one marker-routed burst's phase into the estimate.
func (p *slotPhase) learn(ph int) {
	if ph < 0 {
		return
	}
	switch {
	case p.hits == 0:
		p.phase, p.hits, p.candHits = ph, 1, 0
	case phaseDist(ph, p.phase) <= slotPhaseTolDibits:
		// Follow the newest measurement so accumulated slips are tracked.
		p.phase = ph
		if p.hits < slotPhaseHitsCap {
			p.hits++
		}
		p.candHits = 0
	case p.candHits > 0 && phaseDist(ph, p.cand) <= slotPhaseTolDibits:
		p.cand = ph
		p.candHits++
		if p.candHits >= slotPhaseMoveHits {
			p.phase, p.hits, p.candHits = ph, p.candHits, 0
		}
	default:
		p.cand, p.candHits = ph, 1
	}
}

// matches reports whether a burst at phase ph belongs to this owner's slot.
func (p *slotPhase) matches(ph int) bool {
	return ph >= 0 && p.hits >= slotPhaseConfirmHits && phaseDist(ph, p.phase) <= slotPhaseTolDibits
}
