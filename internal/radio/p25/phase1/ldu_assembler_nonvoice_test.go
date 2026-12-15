package phase1

import (
	"math/rand"
	"testing"
)

// damageNID overwrites the NID of the data unit at unit[0] (the dibits after
// its frame sync, skipping the status symbol inside the NID) until it no
// longer decodes: the BCH(63,16) code is beyond correction, or the parity
// check fails. The frame sync is left intact.
func damageNID(t *testing.T, unit []uint8) []uint8 {
	t.Helper()
	statusDibit := LDUStatusInterval / 2
	for seed := int64(1); seed < 1000; seed++ {
		out := append([]uint8(nil), unit...)
		r := rand.New(rand.NewSource(seed))
		for i := 24; i < nidPrefixDibits; i++ {
			if i != statusDibit {
				out[i] = uint8(r.Intn(4))
			}
		}
		if _, err := ParseFrameNID(out); err != nil {
			return out
		}
	}
	t.Fatal("no seed gave an undecodable NID")
	return nil
}

// runAssembler feeds stream in chunks of chunk dibits and returns the DUID of
// each window the sink received (0xFF for a window whose NID did not decode)
// and the assembler's slip counters.
func runAssembler(stream []uint8, chunk int) (got []DUID, short, missing int) {
	a := NewLDUAssembler(func(ldu []byte) {
		d, err := LDUDuid(ldu)
		if err != nil {
			d = 0xFF
		}
		got = append(got, d)
	}, 0)
	for i := 0; i < len(stream); i += chunk {
		a.Process(stream[i:min(i+chunk, len(stream))])
	}
	short, missing = a.FrameSlips()
	return got, short, missing
}

func sameDUIDs(a, b []DUID) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestLDUAssemblerTerminatorWithBadNIDIsNotAnIQHole is the on-air signature
// behind most "voice IQ has holes" warnings: after an over the site sends a
// train of TDULCs, 216 dibits apart. When one TDULC's NID does not decode, the
// assembler took it for an 864-dibit LDU, found a later TDULC's sync inside
// that window and counted the difference as IQ lost upstream (432 or 216
// dibits), and handed the window to the sink as voice. A unit followed by a
// frame sync this soon is no LDU: nothing was lost, and nothing in it is voice.
func TestLDUAssemblerTerminatorWithBadNIDIsNotAnIQHole(t *testing.T) {
	const nac = 0x293
	tdulc := func() []uint8 { return onAirFrameDibits(t, nac, DUIDTerminatorWithLC, 432) }
	var stream []uint8
	stream = append(stream, onAirFrameDibits(t, nac, DUIDHeader, 792)...)
	stream = append(stream, onAirLDUDibits(t, nac, DUIDLogicalLink1)...)
	stream = append(stream, onAirLDUDibits(t, nac, DUIDLogicalLink2)...)
	stream = append(stream, damageNID(t, tdulc())...)
	for i := 0; i < 4; i++ {
		stream = append(stream, tdulc()...)
	}
	stream = append(stream, dibitsFor(LDUDibitCount, 1, 3, 0, 2)...)

	want := []DUID{DUIDLogicalLink1, DUIDLogicalLink2,
		DUIDTerminatorWithLC, DUIDTerminatorWithLC, DUIDTerminatorWithLC, DUIDTerminatorWithLC}
	for _, chunk := range []int{len(stream), 1, 37} {
		got, short, missing := runAssembler(stream, chunk)
		if !sameDUIDs(got, want) {
			t.Errorf("chunk %d: sink got %v, want %v", chunk, got, want)
		}
		if short != 0 || missing != 0 {
			t.Errorf("chunk %d: FrameSlips = %d / %d dibits, want 0 / 0", chunk, short, missing)
		}
	}
}

// TestLDUAssemblerSkipsDataPDUOnVoiceChannel: a site also sends data PDUs
// (DUID 0xC) on a voice channel, ahead of the TDULC train. A PDU has no fixed
// length and carries no voice; the assembler handed it to the sink as an LDU
// and counted the TDULC sync that followed as an IQ hole.
func TestLDUAssemblerSkipsDataPDUOnVoiceChannel(t *testing.T) {
	const nac = 0x293
	for _, pduBits := range []int{360, 720} { // 180 and 360 dibits, both seen on air
		var stream []uint8
		stream = append(stream, onAirLDUDibits(t, nac, DUIDLogicalLink1)...)
		stream = append(stream, onAirLDUDibits(t, nac, DUIDLogicalLink2)...)
		stream = append(stream, onAirFrameDibits(t, nac, DUIDPacketDataUnit, pduBits)...)
		for i := 0; i < 3; i++ {
			stream = append(stream, onAirFrameDibits(t, nac, DUIDTerminatorWithLC, 432)...)
		}
		stream = append(stream, dibitsFor(LDUDibitCount, 1, 3, 0, 2)...)

		want := []DUID{DUIDLogicalLink1, DUIDLogicalLink2,
			DUIDTerminatorWithLC, DUIDTerminatorWithLC, DUIDTerminatorWithLC}
		for _, chunk := range []int{len(stream), 1, 37} {
			got, short, missing := runAssembler(stream, chunk)
			if !sameDUIDs(got, want) {
				t.Errorf("PDU of %d bits, chunk %d: sink got %v, want %v", pduBits, chunk, got, want)
			}
			if short != 0 || missing != 0 {
				t.Errorf("PDU of %d bits, chunk %d: FrameSlips = %d / %d dibits, want 0 / 0", pduBits, chunk, short, missing)
			}
		}
	}
}

// TestLDUAssemblerKeepsLDUWithBadNID: an LDU whose NID does not decode, with
// the next frame sync where an LDU's should be, still reaches the sink, so its
// voice is decoded as before.
func TestLDUAssemblerKeepsLDUWithBadNID(t *testing.T) {
	const nac = 0x293
	var stream []uint8
	stream = append(stream, onAirLDUDibits(t, nac, DUIDLogicalLink1)...)
	stream = append(stream, damageNID(t, onAirLDUDibits(t, nac, DUIDLogicalLink2))...)
	stream = append(stream, onAirLDUDibits(t, nac, DUIDLogicalLink1)...)
	stream = append(stream, onAirFrameDibits(t, nac, DUIDTerminator, 144)...)
	stream = append(stream, dibitsFor(LDUDibitCount, 1, 3, 0, 2)...)

	want := []DUID{DUIDLogicalLink1, 0xFF, DUIDLogicalLink1, DUIDTerminator}
	for _, chunk := range []int{len(stream), 1, 37} {
		got, short, missing := runAssembler(stream, chunk)
		if !sameDUIDs(got, want) {
			t.Errorf("chunk %d: sink got %v, want %v", chunk, got, want)
		}
		if short != 0 || missing != 0 {
			t.Errorf("chunk %d: FrameSlips = %d / %d dibits, want 0 / 0", chunk, short, missing)
		}
	}
}
