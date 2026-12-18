package framing

import (
	"bytes"
	"math/rand"
	"testing"
)

// bptcOffAirCSBK is a real Tier III CSBK block (tier3 csbk_realvectors_test.go)
// as 96 info bits, MSB first.
func bptcOffAirCSBK() []byte {
	blk := []byte{0x99, 0x00, 0x49, 0x01, 0x16, 0x40, 0x03, 0x00, 0x00, 0x00, 0x05, 0x9f}
	info := make([]byte, 96)
	for i := range info {
		info[i] = (blk[i>>3] >> uint(7-(i&7))) & 1
	}
	return info
}

// Two errors in one column (column 0, rows 1 and 2: on-air bits 152 and
// 123). The column code cannot correct them, the row codes can. The old
// decoder kept the column's failure flag after the rows repaired it and
// returned -1 for this block and 179 others like it.
func TestBPTCTwoErrorsInOneColumnDecode(t *testing.T) {
	info := bptcOffAirCSBK()
	ch := EncodeBPTC196_96(info)
	ch[152] ^= 1
	ch[123] ^= 1
	got, errs := DecodeBPTC196_96(ch)
	if errs != 2 {
		t.Fatalf("corrections = %d, want 2", errs)
	}
	if !bytes.Equal(got, info) {
		t.Fatalf("decoded info differs from the sent block")
	}
}

// Every 1-bit and 2-bit error pattern on one codeword decodes to the sent
// info, and the count is the number of matrix bits that were wrong (the
// reserved R bit, on-air bit 0, is outside the product code and not
// counted).
func TestBPTCAllOneAndTwoBitErrorsDecode(t *testing.T) {
	info := bptcOffAirCSBK()
	ch := EncodeBPTC196_96(info)
	cells := func(bits ...int) int {
		n := 0
		for _, b := range bits {
			if b != 0 {
				n++
			}
		}
		return n
	}
	x := make([]byte, bptcN)
	for i := 0; i < bptcN; i++ {
		copy(x, ch)
		x[i] ^= 1
		got, errs := DecodeBPTC196_96(x)
		if errs != cells(i) || !bytes.Equal(got, info) {
			t.Fatalf("1-bit error at %d: errs=%d, info ok=%v", i, errs, bytes.Equal(got, info))
		}
	}
	bad := 0
	for i := 0; i < bptcN; i++ {
		for j := i + 1; j < bptcN; j++ {
			copy(x, ch)
			x[i] ^= 1
			x[j] ^= 1
			got, errs := DecodeBPTC196_96(x)
			if errs != cells(i, j) || !bytes.Equal(got, info) {
				if bad < 5 {
					t.Errorf("2-bit error at %d,%d: errs=%d, info ok=%v", i, j, errs, bytes.Equal(got, info))
				}
				bad++
			}
		}
	}
	if bad > 0 {
		t.Fatalf("%d of %d 2-bit patterns failed", bad, bptcN*(bptcN-1)/2)
	}
}

// Uniformly random 196-bit words are noise. The old decoder accepted 9.6 %
// of them; the new accept rule accepted none of 2 million when measured.
func TestBPTCRejectsRandomWords(t *testing.T) {
	const n = 50000
	r := rand.New(rand.NewSource(1))
	ch := make([]byte, bptcN)
	accepted := 0
	for k := 0; k < n; k++ {
		for i := range ch {
			ch[i] = byte(r.Intn(2))
		}
		if _, errs := DecodeBPTC196_96(ch); errs >= 0 {
			accepted++
		}
	}
	if accepted > 2 {
		t.Fatalf("accepted %d of %d random words, want at most 2", accepted, n)
	}
}

// At 2 % bit errors the old decoder returned the sent block 93.0 % of the
// time and a wrong one 0.94 %; the new rule measured 98.3 % and 0.31 %.
func TestBPTCYieldAtTwoPercentBitErrors(t *testing.T) {
	const n = 5000
	r := rand.New(rand.NewSource(2))
	info := make([]byte, 96)
	right, wrong := 0, 0
	for k := 0; k < n; k++ {
		for i := range info {
			info[i] = byte(r.Intn(2))
		}
		ch := EncodeBPTC196_96(info)
		for i := range ch {
			if r.Float64() < 0.02 {
				ch[i] ^= 1
			}
		}
		got, errs := DecodeBPTC196_96(ch)
		if errs < 0 {
			continue
		}
		if bytes.Equal(got, info) {
			right++
		} else {
			wrong++
		}
	}
	t.Logf("right %d wrong %d of %d", right, wrong, n)
	if right < n*96/100 {
		t.Errorf("right = %d of %d, want at least 96 %%", right, n)
	}
	if wrong > n/200 {
		t.Errorf("wrong = %d of %d, want at most 0.5 %%", wrong, n)
	}
}

// The three reserved cells R(2)..R(0) (row 0, columns 0..2) are part of
// the product code. The standard sets them to zero, but the decoder takes
// them as decoded: a clean block with any of them set is still a codeword
// and must decode with no corrections.
func TestBPTCReservedBitsSetDecodeClean(t *testing.T) {
	info := bptcOffAirCSBK()
	for rbits := 1; rbits < 8; rbits++ {
		d := InterleaveBPTC(EncodeBPTC196_96(info))
		cell := func(r, c int) *byte { return &d[r*15+c+1] }
		for c := 0; c < 3; c++ {
			*cell(0, c) = byte(rbits>>uint(c)) & 1
		}
		// Rebuild row 0's parity, then every column's.
		var row uint16
		for c := 0; c < 11; c++ {
			row |= uint16(*cell(0, c)) << uint(c)
		}
		cw := HammingEncode15_11(row)
		for k := 0; k < 4; k++ {
			*cell(0, 11+k) = byte(cw>>uint(k)) & 1
		}
		for c := 0; c < 15; c++ {
			var col uint16
			for r := 0; r < 9; r++ {
				col |= uint16(*cell(r, c)) << uint(r)
			}
			cw := HammingEncode13_9(col)
			for k := 0; k < 4; k++ {
				*cell(9+k, c) = byte(cw>>uint(k)) & 1
			}
		}
		got, errs := DecodeBPTC196_96(DeinterleaveBPTC(d))
		if errs != 0 || !bytes.Equal(got, info) {
			t.Errorf("reserved bits %03b: corrections = %d, info ok = %v; want 0, true", rbits, errs, bytes.Equal(got, info))
		}
	}
}
