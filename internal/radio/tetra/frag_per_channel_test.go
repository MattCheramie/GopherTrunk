package tetra

import (
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// perChannelFixture is a control channel plus a bus subscription for the
// per-timeslot reassembly tests.
func perChannelFixture(t *testing.T) (*ControlChannel, *events.Subscription) {
	t.Helper()
	bus := events.NewBus(64)
	t.Cleanup(bus.Close)
	sub := bus.Subscribe()
	t.Cleanup(sub.Close)
	return New(Options{Bus: bus, SystemName: "Sys", FrequencyHz: 467_913_000}), sub
}

// enrichedGrants returns the grants enriched from a reassembled D-SETUP
// (Emergency + a calling party only a completed reassembly carries), keyed by
// calling party.
func enrichedGrants(sub *events.Subscription) map[uint32][]trunking.Grant {
	out := map[uint32][]trunking.Grant{}
	for _, g := range collectGrants(sub) {
		if g.Emergency && g.SourceID != 0 {
			out[g.SourceID] = append(out[g.SourceID], g)
		}
	}
	return out
}

// fragCall is one fragmented D-SETUP: its MAC-RESOURCE address and channel
// allocation (carrier and the timeslot it assigns, 1..4), and the L3 bits
// split into a start fragment and the rest.
type fragCall struct {
	gssi     uint32
	carrier  uint16
	timeslot uint8
	party    uint32
	full     []byte
}

func newFragCall(gssi uint32, carrier uint16, ts uint8, callID uint16, party uint32) fragCall {
	return fragCall{gssi: gssi, carrier: carrier, timeslot: ts, party: party,
		full: cmceSetupEmergencyParty(callID, party)}
}

// assigned is the "timeslot assigned" bit map that assigns f's timeslot.
func (f fragCall) assigned() uint8 {
	return [...]uint8{1: assignTS1, 2: assignTS2, 3: assignTS3, 4: assignTS4}[f.timeslot]
}

const fragCallSplit = 24

func (f fragCall) start() []byte {
	return macResourceStartFragment(f.gssi, f.carrier, f.assigned(), f.full[:fragCallSplit])
}

func (f fragCall) end() []byte { return macEndPDU(f.full[fragCallSplit:]) }

// checkCompleted asserts that f's reassembly produced exactly one enriched
// grant and that it carries f's own MAC-RESOURCE context (group and
// allocated timeslot), not another chain's.
func checkCompleted(t *testing.T, got map[uint32][]trunking.Grant, f fragCall, name string) {
	t.Helper()
	gs := got[f.party]
	if len(gs) != 1 {
		t.Errorf("%s: %d enriched grants for party %#x, want 1 (%+v)", name, len(gs), f.party, gs)
		return
	}
	if g, wantTS := gs[0], f.timeslot; g.GroupID != f.gssi || g.Timeslot != wantTS {
		t.Errorf("%s: party %#x attributed to group %#x ts %d, want group %#x ts %d (cross-attributed)",
			name, f.party, g.GroupID, g.Timeslot, f.gssi, wantTS)
	}
}

// TestFragmentChainsInterleavedAcrossTimeslots: §23.4.3.1.1 rebuilds a
// TM-SDU from pieces "on this control channel", and a carrier can run the
// MCCH and up to three common SCCHs on other timeslots of the main carrier
// at once (§23.3.1.2.1.2). Two fragmented D-SETUPs interleaved on TS1 and
// TS2 must each complete with their own MAC-RESOURCE. With one chain for the whole carrier, the TS2
// start replaced TS1's chain, TS1's MAC-END then completed it (party A under
// TS2's group), and TS2's MAC-END was dropped as stray.
func TestFragmentChainsInterleavedAcrossTimeslots(t *testing.T) {
	cc, sub := perChannelFixture(t)
	a := newFragCall(0x0F0001, 2716, 1, 0x1111, 0x0AAAAA) // MCCH, TS1
	b := newFragCall(0x0F0002, 2717, 2, 0x2222, 0x0BBBBB) // SCCH, TS2

	ingestMACAt(cc, 0, a.start())
	ingestMACAt(cc, 255, b.start())
	ingestMACAt(cc, tdmaFrameDibits, a.end())
	ingestMACAt(cc, tdmaFrameDibits+255, b.end())

	got := enrichedGrants(sub)
	checkCompleted(t, got, a, "TS1 chain")
	checkCompleted(t, got, b, "TS2 chain")
	if len(got) != 2 {
		t.Errorf("enriched grants for %d parties, want 2: %+v", len(got), got)
	}
}

// TestFragmentStartReplacesOnlyItsOwnTimeslot: a new start of fragmentation
// discards the partial TM-SDU of its own control channel (§23.4.3.1.1 b) i))
// and no other.
func TestFragmentStartReplacesOnlyItsOwnTimeslot(t *testing.T) {
	cc, sub := perChannelFixture(t)
	a := newFragCall(0x0F0001, 2716, 1, 0x1111, 0x0AAAAA)
	b := newFragCall(0x0F0002, 2717, 2, 0x2222, 0x0BBBBB)
	a2 := newFragCall(0x0F0003, 2718, 3, 0x3333, 0x0CCCCC)

	ingestMACAt(cc, 0, a.start())
	ingestMACAt(cc, 255, b.start())
	ingestMACAt(cc, tdmaFrameDibits, a2.start()) // TS1 again: replaces a
	ingestMACAt(cc, tdmaFrameDibits+255, b.end())
	ingestMACAt(cc, 2*tdmaFrameDibits, a2.end())

	got := enrichedGrants(sub)
	checkCompleted(t, got, b, "TS2 chain across a TS1 restart")
	checkCompleted(t, got, a2, "TS1 replacement chain")
	if gs := got[a.party]; len(gs) != 0 {
		t.Errorf("replaced TS1 chain completed anyway: %+v", gs)
	}
}

// TestFragmentChainKeptAcrossOtherTimeslotFailure: a slot that fails on
// another timeslot is another control channel's loss (§23.4.3.1.1 b) ii)
// counts failures "on this control channel"); it must not abandon this
// chain. The same failure on the chain's own timeslot still does.
func TestFragmentChainKeptAcrossOtherTimeslotFailure(t *testing.T) {
	const colour = 0
	aach1, aach2 := controlAACHDibits(t, colour)

	cc, sub := perChannelFixture(t)
	a := newFragCall(0x0F0001, 2716, 1, 0x1111, 0x0AAAAA)
	ingestMACAt(cc, 0, a.start())
	cc.decodeDownlinkSlot(255, garbageBlock(), aach1, aach2, garbageBlock(), nil, nil) // TS2 undecoded
	ingestMACAt(cc, tdmaFrameDibits, a.end())
	checkCompleted(t, enrichedGrants(sub), a, "TS1 chain across a TS2 failure")

	cc2, sub2 := perChannelFixture(t)
	ingestMACAt(cc2, 0, a.start())
	cc2.noteSlotSeenLocked(tdmaFrameDibits) // the burst arrived, it just failed
	cc2.decodeDownlinkSlot(tdmaFrameDibits, garbageBlock(), aach1, aach2, garbageBlock(), nil, nil)
	ingestMACAt(cc2, 2*tdmaFrameDibits, a.end())
	if gs := enrichedGrants(sub2)[a.party]; len(gs) != 0 {
		t.Errorf("chain survived an undecoded slot on its own timeslot: %+v", gs)
	}
}

// TestFragmentContinuationOnOtherTimeslotIsStray: a MAC-END on a timeslot
// with no start fragment of its own has no chain to complete.
func TestFragmentContinuationOnOtherTimeslotIsStray(t *testing.T) {
	cc, sub := perChannelFixture(t)
	a := newFragCall(0x0F0001, 2716, 1, 0x1111, 0x0AAAAA)
	ingestMACAt(cc, 0, a.start())
	ingestMACAt(cc, 255, a.end())
	if gs := enrichedGrants(sub)[a.party]; len(gs) != 0 {
		t.Errorf("MAC-END on TS2 completed TS1's chain: %+v", gs)
	}
	// TS1's chain is still intact for its own continuation.
	ingestMACAt(cc, tdmaFrameDibits, a.end())
	checkCompleted(t, enrichedGrants(sub), a, "TS1 chain after a stray TS2 MAC-END")
}
