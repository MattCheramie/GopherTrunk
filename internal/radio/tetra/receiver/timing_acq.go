package receiver

import (
	"math"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/sync"
)

// Feed-forward symbol-timing acquisition, the P25 Phase 2 receiver's
// (issue #1364) on the TETRA π/4-DQPSK stream. The Gardner loop pulls a bad
// start phase in at gain·error per symbol, and from near half a symbol (its
// unstable equilibrium) that can take most of a capture: on the real
// marginal control-channel capture (tetra_cc_sync_loss_2s_144k.cs16, 2 s of
// a 10 dB channel) started at 400 sample offsets, five decoded under 30 of
// the 36 CRC-clean BSCH the rest reach, and one decoded none. Production
// recovered through the decode-drought resync (1.5 s of signal, then a reset
// to the same blind start). An armed acquisition skips timingAcqSkipSymbols
// symbols (the filters' transient), measures windows of timingAcqSymbols
// symbols of the stream the loop is about to time with
// sync.EstimateSymbolPhaseCM (a constant-modulus eye search: |y| at the
// decision instant of an RRC-matched PSK signal is constant; it depends on
// |y| only, so the AFC's derotation does not matter), and seeds the loop
// (Gardner.SetPhase) once two consecutive windows agree within
// timingAcqAgreeSamples. After timingAcqMaxWindows windows with an eye but no
// agreement it gives up and the loop pulls in on its own, as before; windows
// with no eye at all (receiver noise ahead of a carrier) are bounded
// separately by timingAcqMaxIdleSeconds. Off unless armed (ArmTimingAcquisition
// or Options.TimingAcquisition), and ClockGardner only, so an unarmed
// receiver is byte-identical to one without this.
const (
	timingAcqSkipSymbols    = 10
	timingAcqSymbols        = 96
	timingAcqAgreeSamples   = 1.0
	timingAcqMaxWindows     = 4
	timingAcqMaxIdleSeconds = 3.0
)

// timingAcq is the acquisition's state. sampleBase counts the samples the
// timing loop has been handed since the last Reset (after the AFC, which
// can hold samples back in its blocks), so an estimate's instant is on the
// loop's own sample grid.
type timingAcq struct {
	pending  bool
	skip     int
	buf      []complex64
	start    int
	haveCand bool
	candInst float64
	windows  int
	idle     int

	sampleBase int
	seeds      int
}

// ArmTimingAcquisition schedules a feed-forward symbol-timing acquisition on
// the samples that follow. Call after New and after each Reset when the
// stream may already carry a signal, or set Options.TimingAcquisition, which
// does both. A no-op on ClockNaive, which has no timing loop to seed.
func (r *Receiver) ArmTimingAcquisition() {
	if r.gardner == nil {
		return
	}
	a := &r.acq
	a.pending = true
	a.skip = timingAcqSkipSymbols * r.sps
	a.buf = a.buf[:0]
	a.haveCand = false
	a.windows = 0
	a.idle = 0
}

// TimingSeeds is the number of feed-forward timing seeds applied so far.
func (r *Receiver) TimingSeeds() int { return r.acq.seeds }

// observeTimingAcq fills the armed acquisition window from in, the samples
// the loop is about to be handed. When a window completes and its estimate
// is confirmed it returns the index k at which the loop must be seeded
// (in[:k] are timed as before, in[k:] after the seed) and the seed mu: the
// loop's next symbol instant, in samples past in[k-1], on the estimated
// phase's grid.
func (r *Receiver) observeTimingAcq(in []complex64) (k int, mu float64, seed bool) {
	a := &r.acq
	if !a.pending {
		return 0, 0, false
	}
	sps := float64(r.sps)
	window := timingAcqSymbols * r.sps
	for i := range in {
		if a.skip > 0 {
			a.skip--
			continue
		}
		if len(a.buf) == 0 {
			a.start = a.sampleBase + i
		}
		a.buf = append(a.buf, in[i])
		if len(a.buf) < window {
			continue
		}
		tau, ok := sync.EstimateSymbolPhaseCM(a.buf, sps)
		start := a.start
		a.buf = a.buf[:0]
		if !ok {
			a.idle++
			if float64(a.idle*window) >= timingAcqMaxIdleSeconds*r.fs {
				a.pending, a.haveCand = false, false
				return 0, 0, false
			}
			continue
		}
		a.windows++
		// The symbol instants sit at start + tau + n·sps. Confirm the
		// estimate against the previous window's before touching the loop.
		inst := float64(start) + tau
		if !a.haveCand {
			a.haveCand = true
			a.candInst = inst
			continue
		}
		d := math.Mod(inst-a.candInst, sps)
		if d > sps/2 {
			d -= sps
		} else if d < -sps/2 {
			d += sps
		}
		if math.Abs(d) > timingAcqAgreeSamples {
			a.candInst = inst
			if a.windows >= timingAcqMaxWindows {
				a.pending, a.haveCand = false, false
				return 0, 0, false
			}
			continue
		}
		a.pending, a.haveCand = false, false
		// The loop's next instant must be the first of those past the last
		// sample it will have processed before the seed, in[i].
		last := float64(a.sampleBase + i)
		if inst <= last {
			inst += math.Ceil((last-inst)/sps) * sps
			if inst <= last {
				inst += sps
			}
		}
		a.seeds++
		return i + 1, inst - last, true
	}
	return 0, 0, false
}
