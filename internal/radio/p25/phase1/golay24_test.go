package phase1

import (
	"math/bits"
	"math/rand"
	"testing"
)

// table3 is TIA-102.BAAA-B 4.7 Table 3, (24,12,8) column, as printed:
// row r is data word table3[r][0], codeword parity table3[r][1], both
// octal. Kept here, apart from golay24.go, so the test pins the code to
// the standard rather than to the implementation.
var table3 = [12][2]uint32{
	{04000, 06165}, {02000, 03073}, {01000, 07550}, {00400, 03664},
	{00200, 01732}, {00100, 06631}, {00040, 03315}, {00020, 01547},
	{00010, 06706}, {00004, 05227}, {00002, 04476}, {00001, 04353},
}

// table3Codeword is the codeword of data as the XOR of the generator rows
// whose data bit is set.
func table3Codeword(data uint32) uint32 {
	var cw uint32
	for _, row := range table3 {
		if data&row[0] != 0 {
			cw ^= row[0]<<12 | row[1]
		}
	}
	return cw
}

func TestGolay24MatchesBAAATable3(t *testing.T) {
	for _, row := range table3 {
		if got, want := golay24Encode(uint16(row[0])), row[0]<<12|row[1]; got != want {
			t.Errorf("row %04o: codeword %08o, want %08o", row[0], got, want)
		}
	}
	bad := 0
	for d := uint32(0); d < 4096; d++ {
		if got, want := golay24Encode(uint16(d)), table3Codeword(d); got != want {
			if bad < 5 {
				t.Errorf("data %04o: codeword %08o, want %08o", d, got, want)
			}
			bad++
		}
	}
	if bad > 0 {
		t.Fatalf("%d of 4096 codewords differ from Table 3", bad)
	}
}

func TestGolay24MinimumDistance(t *testing.T) {
	min := 24
	for d := uint32(1); d < 4096; d++ {
		if w := bits.OnesCount32(table3Codeword(d)); w < min {
			min = w
		}
	}
	if min != 8 {
		t.Fatalf("minimum distance %d, want 8", min)
	}
}

func TestGolay24CorrectsThreeErrors(t *testing.T) {
	rng := rand.New(rand.NewSource(1438))
	for d := uint32(0); d < 4096; d++ {
		cw := table3Codeword(d)
		if got, n := golay24Decode(cw); uint32(got) != d || n != 0 {
			t.Fatalf("clean %04o: got %04o, %d corrections", d, got, n)
		}
		// One random error pattern of each weight 1..3 per data word,
		// plus every single-bit error.
		for w := 1; w <= 3; w++ {
			e := randomPattern(rng, w)
			if got, n := golay24Decode(cw ^ e); uint32(got) != d || n != w {
				t.Fatalf("data %04o error %06x: got %04o, %d corrections, want %d", d, e, got, n, w)
			}
		}
		for b := 0; b < 24; b++ {
			if got, n := golay24Decode(cw ^ 1<<uint(b)); uint32(got) != d || n != 1 {
				t.Fatalf("data %04o bit %d: got %04o, %d corrections", d, b, got, n)
			}
		}
	}
}

func TestGolay24FlagsFourErrors(t *testing.T) {
	rng := rand.New(rand.NewSource(376))
	for i := 0; i < 20000; i++ {
		d := uint32(rng.Intn(4096))
		e := randomPattern(rng, 4)
		if _, n := golay24Decode(table3Codeword(d) ^ e); n != -1 {
			t.Fatalf("data %04o error %06x: %d corrections, want -1", d, e, n)
		}
	}
}

func randomPattern(rng *rand.Rand, weight int) uint32 {
	var e uint32
	for bits.OnesCount32(e) < weight {
		e |= 1 << uint(rng.Intn(24))
	}
	return e
}
