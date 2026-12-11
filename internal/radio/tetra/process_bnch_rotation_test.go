package tetra

import (
	"io"
	"log/slog"
	"math"
	"math/cmplx"
	"testing"
)

// etsiDiffPhase is the π/4-DQPSK phase change for an on-air bit pair
// (b1, b2), ETSI EN 300 392-2 §5.5.2 table: 00 → +π/4, 01 → +3π/4,
// 11 → −3π/4, 10 → −π/4.
func etsiDiffPhase(b1, b2 byte) float64 {
	switch {
	case b1 == 0 && b2 == 0:
		return math.Pi / 4
	case b1 == 0 && b2 == 1:
		return 3 * math.Pi / 4
	case b1 == 1 && b2 == 1:
		return -3 * math.Pi / 4
	default:
		return -math.Pi / 4
	}
}

// turnedDifferentials models a carrier k·f_sym/4 (k × 4500 Hz) off the
// receiver's estimate: every differential symbol gains k·90° of phase. It
// maps the stream's on-air bits to their ETSI phase changes, turns each by
// k·π/2, and returns both the complex differentials (what the receiver's
// SoftSink hands the decoder) and the hard dibits sliced from them by the
// same table (b1 = Im < 0, b2 = Re < 0), packed by TetraBitsToDibits. It
// does not use rotateDibits, the decoder's own rotation helper.
func turnedDifferentials(dibits []uint8, k int) ([]complex64, []uint8) {
	bits := TetraDibitsToBits(dibits)
	turn := cmplx.Rect(1, float64(k)*math.Pi/2)
	diffs := make([]complex64, len(dibits))
	sliced := make([]uint8, len(bits))
	for i := range dibits {
		d := cmplx.Rect(1, etsiDiffPhase(bits[2*i], bits[2*i+1])) * turn
		diffs[i] = complex64(d)
		if imag(d) < 0 {
			sliced[2*i] = 1
		}
		if real(d) < 0 {
			sliced[2*i+1] = 1
		}
	}
	return diffs, TetraBitsToDibits(sliced)
}

// TestSyncBurstBNCHPayloadHeartbeatOnlyAtRotationZero pins what counts as
// payload evidence from a sync burst. decodeSB searches all four rotations for
// both the BSCH and the BNCH, so a burst whose differentials are all turned by
// 90° (the AFC latched one alias bucket off) still decodes both, while the
// SCH/F and SCH/HD of normal bursts, decoded at rotation 0 only, decode
// nothing. Such a BNCH must not stamp the payload heartbeat, or the
// pipeline's payload-drought escape can never fire. The burst is built from
// the ETSI phase table and turned in the complex plane, and fed both hard and
// with the soft differentials, so each decode path is exercised.
func TestSyncBurstBNCHPayloadHeartbeatOnlyAtRotationZero(t *testing.T) {
	clean := buildCleanSBStream(t, 0x2D, 3, 5, cleanSysinfoPDU())
	for k := 0; k < 4; k++ {
		for _, soft := range []bool{false, true} {
			cc, bus := debugCC(t, io.Discard, slog.LevelInfo)
			diffs, dibits := turnedDifferentials(clean, k)
			if soft {
				cc.StashSoft(diffs, 0)
			}
			cc.Process(dibits, 0)

			// The burst must really have decoded, BSCH and BNCH, at every
			// rotation; otherwise the payload assertion below proves nothing.
			if ok, _ := cc.BSCHCounts(); ok == 0 {
				t.Fatalf("k=%d soft=%v: BSCH did not decode", k, soft)
			}
			if la := cc.Topology().LocationArea; la != 64 {
				t.Fatalf("k=%d soft=%v: BNCH SYSINFO did not decode (LocationArea %d, want 64)", k, soft, la)
			}
			if cc.LastActivityNano() == 0 {
				t.Errorf("k=%d soft=%v: a decoded sync burst did not stamp the activity heartbeat", k, soft)
			}
			stamped := cc.LastPayloadNano() != 0
			if want := k == 0; stamped != want {
				t.Errorf("k=%d soft=%v: payload heartbeat stamped=%v, want %v", k, soft, stamped, want)
			}
			bus.Close()
		}
	}
}
