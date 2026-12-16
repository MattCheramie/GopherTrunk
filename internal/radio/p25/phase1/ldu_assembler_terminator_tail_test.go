package phase1

import (
	"math/rand"
	"testing"
)

// noiseDibits is n dibits of seeded random noise: what the receiver slices
// once the carrier has dropped.
func noiseDibits(n int, seed int64) []uint8 {
	r := rand.New(rand.NewSource(seed))
	out := make([]uint8, n)
	for i := range out {
		out[i] = uint8(r.Intn(4))
	}
	return out
}

func checkAssembler(t *testing.T, name string, stream []uint8, want []DUID) {
	t.Helper()
	for _, chunk := range []int{len(stream), 1, 37} {
		got, short, missing := runAssembler(stream, chunk)
		if !sameDUIDs(got, want) {
			t.Errorf("%s, chunk %d: sink got %v, want %v", name, chunk, got, want)
		}
		if short != 0 || missing != 0 {
			t.Errorf("%s, chunk %d: FrameSlips = %d / %d dibits, want 0 / 0", name, chunk, short, missing)
		}
	}
}

// TestLDUAssemblerDropsUndecodableUnitAfterTerminators: replaying 360 calls
// from four VHF P25 sites (#1522), three of the units whose NID did not decode
// came right after the TDULC train at the end of a call, with no frame sync an
// LDU's length after them: a last terminator as the carrier dropped, then
// noise. Each was handed to the voice path as an LDU, so a recording ended
// with up to 180 ms of noise, and one call's recording held nothing else.
// After a terminator, such a unit is voice only when the next frame sync is
// where an LDU's would be.
func TestLDUAssemblerDropsUndecodableUnitAfterTerminators(t *testing.T) {
	const nac = 0x293
	tdulc := func() []uint8 { return onAirFrameDibits(t, nac, DUIDTerminatorWithLC, 432) }
	over := func() []uint8 {
		var s []uint8
		s = append(s, onAirLDUDibits(t, nac, DUIDLogicalLink1)...)
		s = append(s, onAirLDUDibits(t, nac, DUIDLogicalLink2)...)
		return s
	}

	// The carrier drops after the train: no frame sync follows at all.
	var stream []uint8
	stream = append(stream, over()...)
	for i := 0; i < 3; i++ {
		stream = append(stream, tdulc()...)
	}
	stream = append(stream, damageNID(t, tdulc())...)
	stream = append(stream, noiseDibits(2*LDUDibitCount, 7)...)
	checkAssembler(t, "after a TDULC train, then noise", stream,
		[]DUID{DUIDLogicalLink1, DUIDLogicalLink2, DUIDTerminatorWithLC, DUIDTerminatorWithLC, DUIDTerminatorWithLC})

	// The next over's HDU starts 256 dibits after where an LDU would have
	// ended: that over is still framed whole.
	stream = nil
	stream = append(stream, over()...)
	for i := 0; i < 3; i++ {
		stream = append(stream, tdulc()...)
	}
	stream = append(stream, damageNID(t, tdulc())...)
	stream = append(stream, noiseDibits(LDUDibitCount+256-tdulcDibitCount, 11)...)
	stream = append(stream, onAirFrameDibits(t, nac, DUIDHeader, 792)...)
	stream = append(stream, over()...)
	stream = append(stream, onAirFrameDibits(t, nac, DUIDTerminator, 144)...)
	stream = append(stream, noiseDibits(LDUDibitCount, 13)...)
	checkAssembler(t, "after a TDULC train, then the next over", stream,
		[]DUID{DUIDLogicalLink1, DUIDLogicalLink2, DUIDTerminatorWithLC, DUIDTerminatorWithLC, DUIDTerminatorWithLC,
			DUIDLogicalLink1, DUIDLogicalLink2, DUIDTerminator})

	// The same after a plain TDU.
	stream = nil
	stream = append(stream, over()...)
	stream = append(stream, onAirFrameDibits(t, nac, DUIDTerminator, 144)...)
	stream = append(stream, damageNID(t, onAirFrameDibits(t, nac, DUIDTerminator, 144))...)
	stream = append(stream, noiseDibits(2*LDUDibitCount, 17)...)
	checkAssembler(t, "after a TDU, then noise", stream,
		[]DUID{DUIDLogicalLink1, DUIDLogicalLink2, DUIDTerminator})
}

// TestLDUAssemblerKeepsLDUWithBadNIDAfterTerminator: a real LDU after a
// terminator (a reply heard from its first LDU, its HDU lost) whose NID does
// not decode is confirmed by the next LDU's frame sync, and still reaches the
// sink. 77 of the 81 undecodable-NID units in #1522's replay were LDUs.
func TestLDUAssemblerKeepsLDUWithBadNIDAfterTerminator(t *testing.T) {
	const nac = 0x293
	var stream []uint8
	stream = append(stream, onAirLDUDibits(t, nac, DUIDLogicalLink1)...)
	stream = append(stream, onAirLDUDibits(t, nac, DUIDLogicalLink2)...)
	for i := 0; i < 2; i++ {
		stream = append(stream, onAirFrameDibits(t, nac, DUIDTerminatorWithLC, 432)...)
	}
	stream = append(stream, damageNID(t, onAirLDUDibits(t, nac, DUIDLogicalLink1))...)
	stream = append(stream, onAirLDUDibits(t, nac, DUIDLogicalLink2)...)
	stream = append(stream, onAirFrameDibits(t, nac, DUIDTerminator, 144)...)
	stream = append(stream, noiseDibits(LDUDibitCount, 19)...)
	checkAssembler(t, "LDU with a bad NID after a terminator", stream,
		[]DUID{DUIDLogicalLink1, DUIDLogicalLink2, DUIDTerminatorWithLC, DUIDTerminatorWithLC,
			0xFF, DUIDLogicalLink2, DUIDTerminator})
}

// TestLDUAssemblerKeepsLDUWithBadNIDMidOver: in the middle of an over the
// rule does not apply. An LDU whose NID does not decode, followed by a lost
// LDU (the next frame sync 1728 dibits on, as 5 of #1522's 77 were), still
// reaches the sink, as before.
func TestLDUAssemblerKeepsLDUWithBadNIDMidOver(t *testing.T) {
	const nac = 0x293
	var stream []uint8
	stream = append(stream, onAirFrameDibits(t, nac, DUIDTerminatorWithLC, 432)...) // the previous over's end
	stream = append(stream, onAirLDUDibits(t, nac, DUIDLogicalLink1)...)
	stream = append(stream, damageNID(t, onAirLDUDibits(t, nac, DUIDLogicalLink2))...)
	stream = append(stream, noiseDibits(LDUDibitCount, 23)...) // the next LDU1, lost
	stream = append(stream, onAirLDUDibits(t, nac, DUIDLogicalLink2)...)
	stream = append(stream, onAirFrameDibits(t, nac, DUIDTerminator, 144)...)
	stream = append(stream, noiseDibits(LDUDibitCount, 29)...)
	checkAssembler(t, "LDU with a bad NID mid-over, next LDU lost", stream,
		[]DUID{DUIDTerminatorWithLC, DUIDLogicalLink1, 0xFF, DUIDLogicalLink2, DUIDTerminator})
}
