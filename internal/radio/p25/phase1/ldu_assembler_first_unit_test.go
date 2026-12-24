package phase1

import "testing"

// TestLDUAssemblerDropsFalseSyncAtCallStart covers the first unit of a call.
// Replaying 360 calls from four VHF P25 sites (#1528), one of the units whose
// NID did not decode was the first unit of a call: noise before the
// transmitter keyed up matched the frame sync, one dibit off the call's LDU
// grid. The rule that drops such a unit after a terminator did not apply,
// because no terminator had gone by, so it went to the voice path as an LDU:
// 180 ms of noise at the head of the recording.
//
// The start of a stream is now treated like the time after a terminator: a
// unit whose NID does not decode is voice only when the next frame sync is
// where an LDU's would be.
func TestLDUAssemblerDropsFalseSyncAtCallStart(t *testing.T) {
	const nac = 0x293
	over := func() []uint8 {
		var s []uint8
		s = append(s, onAirLDUDibits(t, nac, DUIDLogicalLink1)...)
		s = append(s, onAirLDUDibits(t, nac, DUIDLogicalLink2)...)
		return s
	}

	// Noise, a frame sync in the noise, then the call, whose first frame
	// sync starts one LDU and one dibit after the false one.
	var stream []uint8
	stream = append(stream, noiseDibits(300, 21)...)
	falseSync := len(stream)
	stream = append(stream, FrameSyncWord[:]...)
	stream = append(stream, noiseDibits(LDUDibitCount+1-len(FrameSyncWord), 23)...)
	if _, err := ParseFrameNID(stream[falseSync : falseSync+FrameNIDDibits]); err == nil {
		t.Fatal("fixture: the noise after the false sync decodes as a NID; pick another seed")
	}
	stream = append(stream, over()...)
	stream = append(stream, onAirFrameDibits(t, nac, DUIDTerminator, 144)...)
	stream = append(stream, noiseDibits(LDUDibitCount, 25)...)
	checkAssembler(t, "false sync one dibit off the call's grid", stream,
		[]DUID{DUIDLogicalLink1, DUIDLogicalLink2, DUIDTerminator})

	// The guard for the other side: a real first LDU whose NID did not
	// decode, with the next LDU's frame sync where it belongs, is still
	// voice.
	stream = nil
	stream = append(stream, noiseDibits(300, 27)...)
	stream = append(stream, damageNID(t, onAirLDUDibits(t, nac, DUIDLogicalLink1))...)
	stream = append(stream, onAirLDUDibits(t, nac, DUIDLogicalLink2)...)
	stream = append(stream, onAirFrameDibits(t, nac, DUIDTerminator, 144)...)
	stream = append(stream, noiseDibits(LDUDibitCount, 29)...)
	checkAssembler(t, "first LDU with a bad NID, confirmed by the next sync", stream,
		[]DUID{0xFF, DUIDLogicalLink2, DUIDTerminator})
}
