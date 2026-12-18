package framing

import (
	"encoding/hex"
	"math/rand"
	"testing"
)

func TestHamming16_11RoundTrip(t *testing.T) {
	for d := uint16(0); d < 1<<11; d++ {
		cw := HammingEncode16_11(d)
		got, errs := HammingDecode16_11(cw)
		if errs != 0 || got != d {
			t.Fatalf("clean data %#x: got %#x errs %d", d, got, errs)
		}
	}
}

func TestHamming16_11CorrectsSingleBit(t *testing.T) {
	for _, d := range []uint16{0, 1, 0x2AA, 0x555, 0x7FF, 0x123} {
		cw := HammingEncode16_11(d)
		for bit := 0; bit < 16; bit++ {
			got, errs := HammingDecode16_11(cw ^ (1 << uint(bit)))
			if got != d || errs != 1 {
				t.Errorf("data %#x bit %d: got %#x errs %d, want %#x errs 1", d, bit, got, errs, d)
			}
		}
	}
}

func TestHamming16_11DetectsDoubleBit(t *testing.T) {
	// A genuine 2-bit error must never be silently mis-decoded to the
	// wrong 11-bit value reported as clean/corrected.
	d := uint16(0x2C5)
	cw := HammingEncode16_11(d)
	for i := 0; i < 15; i++ {
		for j := i + 1; j < 16; j++ {
			got, errs := HammingDecode16_11(cw ^ (1 << uint(i)) ^ (1 << uint(j)))
			if errs >= 0 && got != d {
				t.Errorf("2-bit error (%d,%d): decoded wrong data %#x as errs=%d", i, j, got, errs)
			}
		}
	}
}

func randomLC(r *rand.Rand) []byte {
	lc := make([]byte, EmbLCBits)
	for i := range lc {
		lc[i] = byte(r.Intn(2))
	}
	return lc
}

func TestEmbeddedLCRoundTrip(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for n := 0; n < 200; n++ {
		lc := randomLC(r)
		ch := EncodeEmbeddedLC(lc)
		if len(ch) != EmbChannelBits {
			t.Fatalf("channel length = %d, want %d", len(ch), EmbChannelBits)
		}
		got, corrected := DecodeEmbeddedLC(ch)
		if corrected != 0 {
			t.Fatalf("clean LC: corrected = %d, want 0", corrected)
		}
		for i := range lc {
			if got[i] != lc[i] {
				t.Fatalf("LC bit %d mismatch on clean round trip", i)
			}
		}
	}
}

func TestEmbeddedLCCorrectsSingleBit(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	lc := randomLC(r)
	clean := EncodeEmbeddedLC(lc)
	for bit := 0; bit < EmbChannelBits; bit++ {
		ch := append([]byte(nil), clean...)
		ch[bit] ^= 1
		// On-air bits a ≡ 7 (mod 8) land in the column-parity row. That row
		// is a Hamming(16,11,4) codeword too, so its single errors are
		// corrected like any other row's (they used to reject the block).
		got, corrected := DecodeEmbeddedLC(ch)
		if corrected != 1 {
			t.Errorf("single bit %d flip: corrected = %d, want 1", bit, corrected)
			continue
		}
		for i := range lc {
			if got[i] != lc[i] {
				t.Errorf("single bit %d flip: LC bit %d corrupted", bit, i)
				break
			}
		}
	}
}

func TestEmbeddedLCRejectsHeavyCorruption(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	lc := randomLC(r)
	ch := EncodeEmbeddedLC(lc)
	// Two errors in each of two rows: one row can be rebuilt from the
	// column parity, two cannot. (Two errors in ONE row used to be the
	// rejection case here; that row is now rebuilt, see the tests below.)
	// On-air bits 0 and 8 deinterleave to row 0 cells 0 and 1; bits 1 and
	// 9 to row 1 cells 0 and 1.
	ch[0] ^= 1
	ch[8] ^= 1
	ch[1] ^= 1
	ch[9] ^= 1
	if _, corrected := DecodeEmbeddedLC(ch); corrected >= 0 {
		t.Errorf("two errors in each of two rows accepted (corrected=%d)", corrected)
	}
}

// realAirEmbeddedLC is the 128 embedded-LC channel bits (bursts B..E in
// order, MSB first) of a superframe from the 446.500 MHz direct-mode keyup
// in cmd/gophertrunk/testdata/dmr-directmode-446500-keyup-48k.cs16, as the
// production receiver and cadence-detecting voice decoder sliced them. It
// decoded with no corrections to Group Voice Channel User, tg 99, src
// 3024109.
const realAirEmbeddedLC = "0c0506030a09060309171e0f120c1e05"

var realAirEmbeddedLCOctets = [9]byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x63, 0x2e, 0x24, 0xed}

func realAirEmbeddedLCBits(t *testing.T) []byte {
	t.Helper()
	raw, err := hex.DecodeString(realAirEmbeddedLC)
	if err != nil {
		t.Fatal(err)
	}
	bits := make([]byte, EmbChannelBits)
	for i := range bits {
		bits[i] = (raw[i/8] >> uint(7-i%8)) & 1
	}
	return bits
}

// embOnAir returns the on-air index of matrix cell row*16+col.
func embOnAir(row, col int) int {
	cell := row*16 + col
	b := 0
	for a := 0; a < EmbChannelBits; a++ {
		if b == cell {
			return a
		}
		b += 16
		if b > 127 {
			b -= 127
		}
	}
	panic("unreachable")
}

// decodeRealAir flips the given matrix cells of the real-air block and
// decodes it. ok reports an accepted decode equal to the LC sent.
func decodeRealAir(t *testing.T, cells ...[2]int) (corrected int, ok bool) {
	t.Helper()
	ch := realAirEmbeddedLCBits(t)
	for _, c := range cells {
		ch[embOnAir(c[0], c[1])] ^= 1
	}
	lc, corrected := DecodeEmbeddedLC(ch)
	if corrected < 0 {
		return corrected, false
	}
	var got [9]byte
	for i := 0; i < EmbLCBits; i++ {
		got[i/8] |= lc[i] << uint(7-i%8)
	}
	if got != realAirEmbeddedLCOctets {
		t.Fatalf("cells %v: accepted %x, want %x", cells, got, realAirEmbeddedLCOctets)
	}
	return corrected, true
}

func TestEmbeddedLCRealAirClean(t *testing.T) {
	if c, ok := decodeRealAir(t); !ok || c != 0 {
		t.Fatalf("clean real-air block: ok=%v corrected=%d, want ok, 0", ok, c)
	}
}

// One error in the parity row (row 7) is corrected by that row's own
// Hamming code. The old decoder only parity-checked the columns and
// rejected the block.
func TestEmbeddedLCRealAirParityRowSingleError(t *testing.T) {
	for col := 0; col < 16; col++ {
		if c, ok := decodeRealAir(t, [2]int{7, col}); !ok || c != 1 {
			t.Errorf("parity row col %d: ok=%v corrected=%d, want ok, 1", col, ok, c)
		}
	}
}

// Two errors in one data row are detected by its Hamming code and the row
// is rebuilt from the column parity; the rebuild counts as 2 corrections.
func TestEmbeddedLCRealAirDataRowRebuilt(t *testing.T) {
	for row := 0; row < 7; row++ {
		for _, pair := range [][2]int{{0, 1}, {3, 10}, {10, 15}, {5, 12}} {
			c, ok := decodeRealAir(t, [2]int{row, pair[0]}, [2]int{row, pair[1]})
			if !ok || c != 2 {
				t.Errorf("row %d cols %v: ok=%v corrected=%d, want ok, 2", row, pair, ok, c)
			}
		}
	}
}

// Two errors in the parity row: that row is rebuilt from the seven data
// rows like any other, which leaves the data untouched.
func TestEmbeddedLCRealAirParityRowRebuilt(t *testing.T) {
	for _, pair := range [][2]int{{0, 1}, {4, 11}, {14, 15}} {
		c, ok := decodeRealAir(t, [2]int{7, pair[0]}, [2]int{7, pair[1]})
		if !ok || c != 2 {
			t.Errorf("parity row cols %v: ok=%v corrected=%d, want ok, 2", pair, ok, c)
		}
	}
}

func TestEmbeddedLCRealAirTwoRowsUncorrectable(t *testing.T) {
	for _, rows := range [][2]int{{0, 1}, {2, 6}, {3, 7}} {
		if c, ok := decodeRealAir(t,
			[2]int{rows[0], 2}, [2]int{rows[0], 9},
			[2]int{rows[1], 4}, [2]int{rows[1], 13}); ok {
			t.Errorf("rows %v with two errors each accepted (corrected=%d)", rows, c)
		}
	}
}

// A rebuild is allowed only while the other seven rows needed at most two
// single-bit corrections.
func TestEmbeddedLCRealAirRebuildCorrectionLimit(t *testing.T) {
	double := [][2]int{{4, 1}, {4, 8}}
	two := append(append([][2]int(nil), double...), [2]int{0, 3}, [2]int{2, 12})
	if c, ok := decodeRealAir(t, two...); !ok || c != 4 {
		t.Errorf("rebuild + 2 single errors: ok=%v corrected=%d, want ok, 4", ok, c)
	}
	three := append(append([][2]int(nil), two...), [2]int{7, 5})
	if c, ok := decodeRealAir(t, three...); ok {
		t.Errorf("rebuild + 3 single errors accepted (corrected=%d), limit is 2", c)
	}
}

// A row holding three errors is moved by its Hamming decode to a codeword
// four cells from the one sent, and a rebuild then copies those four cells
// into the row it rebuilds: every column is even again, and 1 such block in
// about 31 passes the 5-bit checksum as an LC nobody sent. Here the block
// keeps tg 99 and reads the source 3024109 as 5127405. The rebuilt row
// differs from the row as received in four cells, where a double error
// changes two, and that is what rejects it.
func TestEmbeddedLCRealAirRebuildRejectsCopiedMiscorrection(t *testing.T) {
	cells := [][2]int{{4, 7}, {4, 8}, {4, 10}, {5, 0}, {5, 1}}
	if c, ok := decodeRealAir(t, cells...); ok {
		t.Errorf("three errors in row 4 + two in row 5 accepted (corrected=%d)", c)
	}
}

// Every way to put three errors in row 5 and two in row 6 of the real-air
// block (both rows hold source-address bits). None can decode to the LC
// sent. Without the distance test 1920 of the 67,200 decode to another LC;
// with it only the patterns whose two row-6 errors fall inside the four
// columns of row 5's mis-correction survive, 6 of the 120 column pairs.
func TestEmbeddedLCRealAirWrongRebuildsAreRare(t *testing.T) {
	base := realAirEmbeddedLCBits(t)
	ch := make([]byte, EmbChannelBits)
	var patterns, accepted int
	for a := 0; a < 16; a++ {
		for b := a + 1; b < 16; b++ {
			for c := b + 1; c < 16; c++ {
				for d := 0; d < 16; d++ {
					for e := d + 1; e < 16; e++ {
						copy(ch, base)
						for _, cell := range [][2]int{{5, a}, {5, b}, {5, c}, {6, d}, {6, e}} {
							ch[embOnAir(cell[0], cell[1])] ^= 1
						}
						patterns++
						if _, corrected := DecodeEmbeddedLC(ch); corrected >= 0 {
							accepted++
						}
					}
				}
			}
		}
	}
	t.Logf("%d of %d patterns accepted", accepted, patterns)
	if accepted > 96 {
		t.Errorf("%d of %d patterns accepted as an LC that was not sent, want at most 96", accepted, patterns)
	}
}

// The price of the distance test: four errors in one row, which the Hamming
// code also reports as a double error, are no longer rebuilt.
func TestEmbeddedLCRealAirFourErrorsInOneRowRejected(t *testing.T) {
	if c, ok := decodeRealAir(t, [2]int{3, 0}, [2]int{3, 1}, [2]int{3, 2}, [2]int{3, 5}); ok {
		t.Errorf("four errors in one row accepted (corrected=%d)", c)
	}
}

// Uniformly random words must not pass. With the rebuild limit at 2 the
// measured rate was 0 in 3,000,000 (no limit: 1 in 700).
func TestEmbeddedLCRejectsRandomWords(t *testing.T) {
	n := 100000
	if testing.Short() {
		n = 10000
	}
	r := rand.New(rand.NewSource(4))
	ch := make([]byte, EmbChannelBits)
	for i := 0; i < n; i++ {
		w0, w1 := r.Uint64(), r.Uint64()
		for j := 0; j < 64; j++ {
			ch[j] = byte(w0>>uint(j)) & 1
			ch[64+j] = byte(w1>>uint(j)) & 1
		}
		if _, corrected := DecodeEmbeddedLC(ch); corrected >= 0 {
			t.Fatalf("random word %d accepted (corrected=%d): %v", i, corrected, ch)
		}
	}
}

// At 2 % random bit errors the row rebuild lifts right decodes from ~55 %
// (seven rows Hamming-decoded, parity row only checked) to ~89 %, with
// wrong decodes ~4 in 1,000,000 (~120 without the rebuild distance test).
func TestEmbeddedLCYieldAtTwoPercent(t *testing.T) {
	const n = 20000
	r := rand.New(rand.NewSource(5))
	var right, wrong int
	for i := 0; i < n; i++ {
		lc := randomLC(r)
		ch := EncodeEmbeddedLC(lc)
		for j := range ch {
			if r.Float64() < 0.02 {
				ch[j] ^= 1
			}
		}
		got, corrected := DecodeEmbeddedLC(ch)
		if corrected < 0 {
			continue
		}
		same := true
		for j := range lc {
			if got[j] != lc[j] {
				same = false
				break
			}
		}
		if same {
			right++
		} else {
			wrong++
		}
	}
	t.Logf("2 %% bit errors: %d right, %d wrong of %d", right, wrong, n)
	if right < n*85/100 {
		t.Errorf("right decodes %d of %d, want at least 85 %%", right, n)
	}
	if wrong > 1 {
		t.Errorf("wrong decodes %d of %d, want at most 1", wrong, n)
	}
}
