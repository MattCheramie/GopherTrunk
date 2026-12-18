package phase1

import (
	"errors"
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
)

// innerSymbols runs the inner decode word by word and returns the 24
// hexbits the RS code sees.
func innerSymbols(f []byte) [lcesSymbolCount]byte {
	var sym [lcesSymbolCount]byte
	for w := range sym {
		d, _ := decodeHamming10_6(f[w*10 : w*10+10])
		for _, b := range d {
			sym[w] = sym[w]<<1 | b
		}
	}
	return sym
}

// TestHamming10_6Exhaustive decodes all 1024 received words. Each is a
// codeword (0 errors), one bit from exactly one codeword (corrected, 1),
// or at least two bits from every codeword, which must be reported
// uncorrectable with the received data bits. Codewords come from Table 4,
// not from the package encoder. 64 + 640 + 320 = 1024.
func TestHamming10_6Exhaustive(t *testing.T) {
	var cws [64][10]byte
	for v := range cws {
		cws[v] = stdHamming10_6(byte(v))
	}
	counts := map[int]int{}
	for w := 0; w < 1024; w++ {
		rx := make([]byte, 10)
		for j := range rx {
			rx[j] = byte(w>>(9-j)) & 1
		}
		best, bestDist, nBest := 0, 11, 0
		for v, cw := range cws {
			d := 0
			for j := range cw {
				d += int(cw[j] ^ rx[j])
			}
			switch {
			case d < bestDist:
				best, bestDist, nBest = v, d, 1
			case d == bestDist:
				nBest++
			}
		}
		got, errs := decodeHamming10_6(rx)
		var want []byte
		wantErrs := -1 // uncorrectable
		switch {
		case bestDist == 0:
			wantErrs = 0
		case bestDist == 1 && nBest == 1:
			wantErrs = 1
		}
		if wantErrs >= 0 {
			want = cws[best][:6]
		} else {
			want = rx[:6]
		}
		counts[wantErrs]++
		if errs != wantErrs || string(got) != string(want) {
			t.Errorf("word %010b: got data %v errs %d, want %v errs %d", w, got, errs, want, wantErrs)
		}
	}
	if counts[0] != 64 || counts[1] != 640 || counts[-1] != 320 {
		t.Errorf("word classes %v, want 64 clean / 640 correctable / 320 uncorrectable", counts)
	}
}

// flagWord puts two bit errors in Hamming word w whose syndrome names no
// single bit: data bit 0 (column 1110) and parity bit 6 (1000) give 0110.
func flagWord(f []byte, w int) {
	f[w*10+0] ^= 1
	f[w*10+6] ^= 1
}

// swapWord replaces Hamming word w with the valid codeword of another
// value, so the inner code passes it and only the RS code sees the error.
func swapWord(f []byte, w int) {
	var v byte
	for j := 0; j < 6; j++ {
		v = v<<1 | f[w*10+j]
	}
	cw := stdHamming10_6(v ^ 0x2A)
	copy(f[w*10:w*10+10], cw[:])
}

// TestLinkControlErasureDecode: four flagged words (erasures) and three
// plain symbol errors are seven bad symbols, past the errors-only t = 6,
// but 2·3 + 4 = 10 is within the erasure bound 11.
func TestLinkControlErasureDecode(t *testing.T) {
	f := unpackBits(t, literalLCField, 240)
	for _, w := range []int{1, 7, 14, 20} {
		flagWord(f, w)
	}
	for _, w := range []int{3, 11, 22} {
		swapWord(f, w)
	}
	sym := innerSymbols(f)
	if _, _, err := framing.DecodeRS24_12(sym[:]); err == nil {
		t.Fatal("errors-only RS decoded the pattern; it no longer tests the erasure path")
	}
	lc, errs, err := ParseLinkControl(fieldToBlocks(f))
	if err != nil {
		t.Fatalf("ParseLinkControl: %v", err)
	}
	if lc != literalLC {
		t.Errorf("LC = %+v, want %+v", lc, literalLC)
	}
	// Four erased symbols, each with a wrong data bit, plus three errors.
	if errs != 7 {
		t.Errorf("error count %d, want 7", errs)
	}
}

// TestEncryptionSyncErasureDecode: four erasures and one error are five
// bad symbols, past the errors-only t = 4, and 2·1 + 4 = 6 is within the
// ES erasure bound 6.
func TestEncryptionSyncErasureDecode(t *testing.T) {
	f := unpackBits(t, literalESField, 240)
	for _, w := range []int{0, 9, 15, 23} {
		flagWord(f, w)
	}
	swapWord(f, 5)
	sym := innerSymbols(f)
	if _, _, err := framing.DecodeRS24_16(sym[:]); err == nil {
		t.Fatal("errors-only RS decoded the pattern; it no longer tests the erasure path")
	}
	es, errs, err := ParseEncryptionSync(fieldToBlocks(f))
	if err != nil {
		t.Fatalf("ParseEncryptionSync: %v", err)
	}
	if es != literalES {
		t.Errorf("ES = %+v, want %+v", es, literalES)
	}
	if errs != 5 {
		t.Errorf("error count %d, want 5", errs)
	}
}

// TestLCESErasureBounds: one more erasure or error than the bounds allow
// must be rejected, not decoded to something else.
func TestLCESErasureBounds(t *testing.T) {
	// LC: five erasures exceed lcesMaxErasures; with two errors that is
	// seven bad symbols, past errors-only too.
	f := unpackBits(t, literalLCField, 240)
	for _, w := range []int{1, 7, 14, 20, 23} {
		flagWord(f, w)
	}
	for _, w := range []int{3, 11} {
		swapWord(f, w)
	}
	if lc, _, err := ParseLinkControl(fieldToBlocks(f)); !errors.Is(err, ErrLinkControlUncorrectable) {
		t.Errorf("LC with 5 erasures + 2 errors: %+v, err %v; want uncorrectable", lc, err)
	}
	// ES: 4 erasures + 2 errors is 2·2 + 4 = 8 > 6.
	f = unpackBits(t, literalESField, 240)
	for _, w := range []int{0, 9, 15, 23} {
		flagWord(f, w)
	}
	swapWord(f, 5)
	swapWord(f, 12)
	if es, _, err := ParseEncryptionSync(fieldToBlocks(f)); !errors.Is(err, ErrEncryptionSyncUncorrectable) {
		t.Errorf("ES with 4 erasures + 2 errors: %+v, err %v; want uncorrectable", es, err)
	}
}

// TestLCESRandomFieldWrongAccepts decodes fixed-seed random 240-bit
// fields. Any accepted field is a wrong accept. The erasure step must not
// add more than a few accepts over the errors-only decode of the same
// fields. Measured with this seed: LC 0 (errors-only 0), ES 143
// (errors-only 143).
func TestLCESRandomFieldWrongAccepts(t *testing.T) {
	const n = 200000
	rng := rand.New(rand.NewSource(0x1ce5))
	f := make([]byte, 240)
	var lcFix, lcEO, esFix, esEO int
	for i := 0; i < n; i++ {
		for j := range f {
			f[j] = byte(rng.Intn(2))
		}
		b := fieldToBlocks(f)
		sym := innerSymbols(f)
		if _, _, err := ParseLinkControl(b); err == nil {
			lcFix++
		}
		if _, _, err := framing.DecodeRS24_12(sym[:]); err == nil {
			lcEO++
		}
		if _, _, err := ParseEncryptionSync(b); err == nil {
			esFix++
		}
		if _, _, err := framing.DecodeRS24_16(sym[:]); err == nil {
			esEO++
		}
	}
	t.Logf("random fields %d: LC accepted %d (errors-only %d), ES accepted %d (errors-only %d)", n, lcFix, lcEO, esFix, esEO)
	if lcFix > lcEO+2 || esFix > esEO+5 {
		t.Errorf("wrong accepts LC %d (errors-only %d), ES %d (errors-only %d)", lcFix, lcEO, esFix, esEO)
	}
}
