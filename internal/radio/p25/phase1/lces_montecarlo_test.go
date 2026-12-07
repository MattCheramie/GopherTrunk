package phase1

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
)

// oldHamming10_6Cols is the parity table this package used before it was
// checked against TIA-102.BAAA-B Table 4, kept to measure the old decode.
var oldHamming10_6Cols = [6]uint8{0x7, 0xB, 0xD, 0xE, 0x3, 0x5}

func oldHamming10_6Parity(d byte) uint8 {
	var p uint8
	for i := 0; i < 6; i++ {
		if d>>(5-i)&1 != 0 {
			p ^= oldHamming10_6Cols[i]
		}
	}
	return p
}

// oldInnerSymbols is the old inner decode: old table, and an uncorrectable
// word returned as clean.
func oldInnerSymbols(f []byte) [lcesSymbolCount]byte {
	var sym [lcesSymbolCount]byte
	for w := range sym {
		var d, rx byte
		for j := 0; j < 6; j++ {
			d = d<<1 | f[w*10+j]
		}
		for j := 6; j < 10; j++ {
			rx = rx<<1 | f[w*10+j]
		}
		syn := oldHamming10_6Parity(d) ^ rx
		for i := 0; i < 6; i++ {
			if syn != 0 && oldHamming10_6Cols[i] == syn {
				d ^= 1 << (5 - i)
			}
		}
		sym[w] = d
	}
	return sym
}

// oldLCESField codes content octets with the old table (what the old
// encoder produced).
func oldLCESField(oct []byte, k int) []byte {
	std := stdLCESField(oct, k)
	for w := 0; w < 24; w++ {
		var d byte
		for j := 0; j < 6; j++ {
			d = d<<1 | std[w*10+j]
		}
		p := oldHamming10_6Parity(d)
		for j := 0; j < 4; j++ {
			std[w*10+6+j] = p >> (3 - j) & 1
		}
	}
	return std
}

type mcCount struct{ right, wrong, rejected int }

func (c *mcCount) add(ok bool, match bool) {
	switch {
	case !ok:
		c.rejected++
	case match:
		c.right++
	default:
		c.wrong++
	}
}

// TestLCESMonteCarlo measures recovered-right / wrong-accept / rejected
// for the LDU1 LC and LDU2 ES decodes at independent bit error rates on
// the 240 coded bits, plus random fields (rate "rand"). Columns:
//
//	old/std   old decode of standard-coded (on-air) fields
//	old/self  old decode of fields from the old encoder
//	table     Table 4 inner code, errors-only RS
//	new       ParseLinkControl / ParseEncryptionSync (with erasures)
//
// GT_P25_LCES_MC=<trials> runs it (100000 for the PR table).
func TestLCESMonteCarlo(t *testing.T) {
	trials, _ := strconv.Atoi(os.Getenv("GT_P25_LCES_MC"))
	if trials <= 0 {
		t.Skip("set GT_P25_LCES_MC=<trials> to run")
	}
	for _, k := range []int{12, 16} {
		name := "LDU1 LC RS(24,12,13)"
		if k == 16 {
			name = "LDU2 ES RS(24,16,9)"
		}
		fmt.Printf("%s, %d trials per row: right / wrong / rejected\n", name, trials)
		for _, ber := range []float64{-1, 0.04, 0.06, 0.08, 0.10, 0.12} {
			rng := rand.New(rand.NewSource(int64(k)*7919 + int64(ber*1000)))
			var oldStd, oldSelf, table, fix mcCount
			n := trials
			if ber < 0 {
				n = trials * 10
			}
			oct := make([]byte, 12)
			for i := 0; i < n; i++ {
				rng.Read(oct)
				content := oct[:9]
				if k == 16 {
					content = oct
				}
				want := octetsToBits(content)
				std := stdLCESField(content, k)
				self := oldLCESField(content, k)
				for j := range std {
					if ber < 0 {
						v := byte(rng.Intn(2))
						std[j], self[j] = v, v
					} else if rng.Float64() < ber {
						std[j] ^= 1
						self[j] ^= 1
					}
				}
				eo := func(sym [lcesSymbolCount]byte) (bool, bool) {
					if k == 12 {
						info, _, err := framing.DecodeRS24_12(sym[:])
						return err == nil, string(rsSymbolsToBits(info[:])) == string(want)
					}
					info, _, err := framing.DecodeRS24_16(sym[:])
					return err == nil, string(rsSymbolsToBits(info[:])) == string(want)
				}
				oldStd.add(eo(oldInnerSymbols(std)))
				oldSelf.add(eo(oldInnerSymbols(self)))
				table.add(eo(innerSymbols(std)))
				b := fieldToBlocks(std)
				if k == 12 {
					got, _, err := ParseLinkControlContent(b)
					fix.add(err == nil, string(got[:]) == string(content))
				} else {
					es, _, err := ParseEncryptionSync(b)
					got := append(append([]byte(nil), es.MessageIndicator[:]...), es.AlgorithmID, byte(es.KeyID>>8), byte(es.KeyID))
					fix.add(err == nil, string(got) == string(content))
				}
			}
			rate := fmt.Sprintf("%.0f%%", ber*100)
			if ber < 0 {
				rate = fmt.Sprintf("rand x%d", n)
			}
			fmt.Printf("  %-12s old/std %v  old/self %v  table %v  new %v\n", rate, oldStd, oldSelf, table, fix)
		}
	}
}
