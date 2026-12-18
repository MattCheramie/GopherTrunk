package phase1

import (
	"math/bits"
	"testing"

	dmrvoice "github.com/MattCheramie/GopherTrunk/internal/radio/dmr/voice"
	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
)

// mmdvmGolay24 is the extended Golay code as MMDVMHost's CGolay24128 builds
// it (and as ysf/airframe.go does): the data divided by 0xC75, then an even
// overall parity bit.
func mmdvmGolay24(data uint16) uint32 {
	const gen = 0xC75
	r := uint32(data&0xFFF) << 11
	for i := 22; i >= 11; i-- {
		if r&(1<<uint(i)) != 0 {
			r ^= gen << uint(i-11)
		}
	}
	cw := (uint32(data&0xFFF)<<11 | r) << 1
	if bits.OnesCount32(cw)%2 != 0 {
		cw |= 1
	}
	return cw
}

// mbelibGolay24 is the (23,12) code the DMR voice path uses (mbelib's,
// verified on real DMR air) with an even overall parity bit appended.
func mbelibGolay24(data uint16) uint32 {
	cw := dmrvoice.GolayEncode2312(data) << 1
	if bits.OnesCount32(cw)%2 != 0 {
		cw |= 1
	}
	return cw
}

// TestGolay24MatchesIndependentImplementations settles which (24,12) code
// the TDULC table is. TestGolay24MatchesBAAATable3 compares against rows
// transcribed for this package, which guards against drift, not against a
// transcription error. Here every one of the 4096 codewords equals the
// codeword two other implementations in this repository produce, each of
// which decodes real air elsewhere. framing.GolayEncode24_12, which the
// TDULC decoder used before, is another code: nearly every codeword differs,
// and its minimum weight is 4, not 8.
func TestGolay24MatchesIndependentImplementations(t *testing.T) {
	var diffMbelib, diffMMDVM, diffFraming int
	minFraming := 24
	for d := uint16(0); d < 4096; d++ {
		cw := golay24Encode(d)
		if cw != mbelibGolay24(d) {
			diffMbelib++
		}
		if cw != mmdvmGolay24(d) {
			diffMMDVM++
		}
		f := framing.GolayEncode24_12(d)
		if cw != f {
			diffFraming++
		}
		if d != 0 {
			if w := bits.OnesCount32(f); w < minFraming {
				minFraming = w
			}
		}
	}
	if diffMbelib != 0 || diffMMDVM != 0 {
		t.Fatalf("golay24Encode differs from mbelib's code + parity on %d codewords and from MMDVMHost's on %d; want 0 and 0",
			diffMbelib, diffMMDVM)
	}
	if diffFraming < 4000 || minFraming != 4 {
		t.Errorf("framing.GolayEncode24_12: %d of 4096 codewords differ, minimum weight %d; this test expects it to be the other code (4094 differ, weight 4)",
			diffFraming, minFraming)
	}
}

// TestTDULCRealAirFixtureIsCleanUnderAnIndependentGolay reads the real-air
// TDULC run with mbelib's decoder, which shares nothing with golay24.go.
// Every one of its 96 words is an exact codeword with even overall parity,
// so the fixture names the code by itself: under the code the TDULC decoder
// used before, none of these frames decodes.
func TestTDULCRealAirFixtureIsCleanUnderAnIndependentGolay(t *testing.T) {
	d := loadTDULCRealAir(t)
	const frames = 8
	if len(d) < frames*tdulcDibitCount {
		t.Fatalf("fixture holds %d dibits, want at least %d", len(d), frames*tdulcDibitCount)
	}
	for fr := 0; fr < frames; fr++ {
		buf := make([]uint8, LDUDibitCount)
		copy(buf, d[fr*tdulcDibitCount:(fr+1)*tdulcDibitCount])
		payload, err := StripStatusSymbols(framing.DibitsToBits(buf))
		if err != nil {
			t.Fatal(err)
		}
		region := payload[tdulcLCOffsetBits : tdulcLCOffsetBits+tdulcLCRegionBits]
		for i := 0; i < 12; i++ {
			var cw uint32
			for _, b := range region[i*24 : (i+1)*24] {
				cw = cw<<1 | uint32(b&1)
			}
			data, _ := dmrvoice.GolayDecode2312(cw >> 1)
			if dmrvoice.GolayEncode2312(data) != cw>>1 || bits.OnesCount32(cw)%2 != 0 {
				t.Errorf("frame %d word %d: %06x is not a codeword of mbelib's Golay code with even parity", fr, i, cw)
			}
		}
	}
}
