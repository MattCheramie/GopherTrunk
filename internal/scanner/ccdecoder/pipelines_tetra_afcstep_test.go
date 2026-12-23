package ccdecoder

import (
	"bytes"
	"io"
	"log/slog"
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/tetra"
	tetrarx "github.com/MattCheramie/GopherTrunk/internal/radio/tetra/receiver"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// The sync-burst AFC step (tetrarx.Receiver.ObserveSyncBurst) on real air.
//
// The fault is synthetic: a CW tone added to the real marginal capture at
// +13.5 kHz, at the signal's own RMS. It sits outside the receiver's ±15 kHz
// channel filter's flat passband but inside its skirt, so it biases only the
// AFC's coarse (spectral-centroid) stage, by just over f_sym/8: every per-block
// raw estimate then lands one f_sym/4 = 4500 Hz bucket HIGH, the fine stage
// cannot tell, and the smoothed estimate follows it into the wrong bucket (a
// fresh track at once; an established one after the 18-block alias-class hold).
// BSCH still decodes, at differential rotation 1, while every SCH block fails:
// the 19 Aug "locked but deaf" shape. A neighbor biasing the coarse stage is
// the inferred field cause; this tone reproduces the mechanism, not the field.

// afcStepToneHz / afcStepToneRel: the tone that puts the raw estimate one
// bucket high on the marginal fixture (true offset ≈ −370 Hz).
const (
	afcStepToneHz  = 13_500.0
	afcStepToneRel = 1.0
)

// afcStepRun is what one replay measured.
type afcStepRun struct {
	bschOK, bschFail int64
	sch              int64     // CRC-clean SCH payload blocks, whole run
	schTimes         []float64 // stream time (s) of each chunk that decoded SCH
	steps            int
	maxAbsOffAfter   float64 // max |AFC offset| at or after afterSec
}

// firstSCHAfter returns the stream time of the first chunk at or after sec
// that decoded SCH, or -1.
func (r afcStepRun) firstSCHAfter(sec float64) float64 {
	for _, t := range r.schTimes {
		if t >= sec {
			return t
		}
	}
	return -1
}

func (r afcStepRun) schChunksAfter(sec float64) int {
	n := 0
	for _, t := range r.schTimes {
		if t >= sec {
			n++
		}
	}
	return n
}

// addTone returns iq with a CW tone of rel × the capture's RMS added from
// fromSec on (to the end).
func addRelTone(iq []complex64, rate, hz, rel, fromSec float64) []complex64 {
	var p float64
	for _, x := range iq {
		p += float64(real(x)*real(x) + imag(x)*imag(x))
	}
	a := rel * math.Sqrt(p/float64(len(iq)))
	out := make([]complex64, len(iq))
	copy(out, iq)
	for i := range out {
		ts := float64(i) / rate
		if ts < fromSec {
			continue
		}
		s, c := math.Sincos(2 * math.Pi * hz * ts)
		out[i] += complex64(complex(a*c, a*s))
	}
	return out
}

func loopTETRAIQ(iq []complex64, n int) []complex64 {
	out := make([]complex64, 0, len(iq)*n)
	for i := 0; i < n; i++ {
		out = append(out, iq...)
	}
	return out
}

// afcStepDebugLog is a debug-level logger to nowhere: the control channel
// accumulates its decode-status counters (DrainStats) only at debug level.
func afcStepDebugLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// replayTETRAPipeline drives the PRODUCTION newTETRAPipeline over iq in 10 ms
// chunks on a sample clock and records decode counts, steps and the AFC offset.
func replayTETRAPipeline(t *testing.T, iq []complex64, rate, afterSec float64) afcStepRun {
	t.Helper()
	bus := events.NewBus(64)
	t.Cleanup(bus.Close)
	pp, err := newTETRAPipeline(PipelineOptions{
		Bus: bus, Log: afcStepDebugLog(), SystemName: "afcstep", FrequencyHz: 467_912_500,
		SampleRateHz: rate,
		System: trunking.System{
			Name: "afcstep", Protocol: trunking.ProtocolTETRA,
			ControlChannels: []uint32{467_912_500},
		},
	})
	if err != nil {
		t.Fatalf("newTETRAPipeline: %v", err)
	}
	p := pp.(*tetraPipeline)
	// The decode-status line drains the same counters this replay reads.
	p.statusInterval = time.Hour
	var sampleIdx int64
	p.now = func() time.Time { return time.Unix(0, 0).Add(time.Duration(float64(sampleIdx) / rate * 1e9)) }
	return replayAFCStep(iq, rate, afterSec, &sampleIdx, p.Process, p.cc, p.rx)
}

// replayUnstepped drives a twin of the production pipeline (same receiver
// options and watchdogs as newTETRAPipeline) with NO sync-rotation wiring:
// today's behavior, the reference the stepped pipeline must match when
// nothing is wrong.
func replayUnstepped(t *testing.T, iq []complex64, rate float64) afcStepRun {
	t.Helper()
	bus := events.NewBus(64)
	t.Cleanup(bus.Close)
	cc := tetra.New(tetra.Options{Bus: bus, Log: afcStepDebugLog(), SystemName: "twin", FrequencyHz: 467_912_500})
	cc.SetChannelCoding(tetra.ChannelCodingOn)
	ch, _ := tetra.ParseChannelType("")
	cc.SetExpectedChannel(ch)
	cc.SetColourCode(0)
	clk, _ := tetrarx.ParseClockMode("")
	rx := tetrarx.New(tetrarx.Options{
		SampleRateHz:        rate,
		DibitSink:           func(d []uint8, b int) { cc.Process(d, b) },
		SoftSink:            func(d []complex64, b int) { cc.StashSoft(d, b) },
		ClockMode:           clk,
		GardnerGain:         0.005,
		EnableAFC:           true,
		EnableChannelFilter: true,
		EnableEqualizer:     true,
		TimingAcquisition:   true,
	})
	tw := &tetraPipeline{rx: rx, cc: cc, rateHz: rate, statusInterval: tetraStatusInterval}
	var sampleIdx int64
	tw.now = func() time.Time { return time.Unix(0, 0).Add(time.Duration(float64(sampleIdx) / rate * 1e9)) }
	return replayAFCStep(iq, rate, 0, &sampleIdx, tw.Process, cc, rx)
}

func replayAFCStep(iq []complex64, rate, afterSec float64, sampleIdx *int64, process func([]complex64), cc *tetra.ControlChannel, rx *tetrarx.Receiver) afcStepRun {
	var r afcStepRun
	chunk := int(rate / 100)
	for pos := 0; pos < len(iq); pos += chunk {
		end := pos + chunk
		if end > len(iq) {
			end = len(iq)
		}
		*sampleIdx = int64(end)
		process(iq[pos:end])
		ts := float64(end) / rate
		if st := cc.DrainStats(); st.SCHPDUs > 0 {
			r.sch += st.SCHPDUs
			r.schTimes = append(r.schTimes, ts)
		}
		if ts >= afterSec {
			if o := math.Abs(rx.CarrierOffsetHz()); o > r.maxAbsOffAfter {
				r.maxAbsOffAfter = o
			}
		}
	}
	r.bschOK, r.bschFail = cc.BSCHCounts()
	r.steps = rx.CarrierBucketSteps()
	return r
}

// TestTETRAPipelineStepsAFCOutOfWrongBucket: the AFC acquires with the bias
// already present (a cold start or a resync next to the interferer — the
// 19 Aug field shape, where a reset re-seeded the estimate from one block into
// the wrong bucket), so the very first estimate is one bucket high. Without
// the step the receiver never decodes a single SCH block (BSCH at rotation 1
// for the whole run); with it, one step lands on the second rotation-1 sync
// burst and SCH decodes from then on.
func TestTETRAPipelineStepsAFCOutOfWrongBucket(t *testing.T) {
	const rate = 144_000.0
	clean := loopTETRAIQ(loadCS16(t, marginalCCFixture), 3) // ~6 s
	ref := replayUnstepped(t, clean, rate)

	got := replayTETRAPipeline(t, addRelTone(clean, rate, afcStepToneHz, afcStepToneRel, 0), rate, 1)
	first := got.firstSCHAfter(0)
	t.Logf("no fault (unstepped): bsch %d/%d sch %d | tone from 0 s (production): bsch %d/%d sch %d first SCH at %.2f s, steps %d, max |offset| after 1 s %.0f Hz",
		ref.bschOK, ref.bschFail, ref.sch, got.bschOK, got.bschFail, got.sch, first, got.steps, got.maxAbsOffAfter)

	if got.steps != 1 {
		t.Errorf("AFC bucket steps = %d, want exactly 1", got.steps)
	}
	if first < 0 || first > 0.5 {
		t.Errorf("first SCH payload at %.2f s, want within 0.5 s of the stream start (main: never)", first)
	}
	if float64(got.sch) < 0.9*float64(ref.sch) {
		t.Errorf("SCH payloads %d, want >= 90%% of the fault-free run's %d", got.sch, ref.sch)
	}
	if got.maxAbsOffAfter > 1500 {
		t.Errorf("AFC offset reached %.0f Hz after 1 s, want the true ~−370 Hz carrier (< 1500 Hz)", got.maxAbsOffAfter)
	}
}

// TestTETRAPipelineHoldsProvenBucketThroughCoarseBias: the bias appears on an
// ESTABLISHED track (tone from 2.5 s). Today the alias-class reject cluster
// re-primes the estimate into the wrong bucket after the 18-block hold
// (~3.5 s) and SCH never resumes. With rotation-0 sync bursts proving the
// bucket, the AFC folds the biased estimates back into it: no latch, no step,
// SCH keeps decoding.
func TestTETRAPipelineHoldsProvenBucketThroughCoarseBias(t *testing.T) {
	const rate = 144_000.0
	const toneAt = 2.5
	iq := addRelTone(loopTETRAIQ(loadCS16(t, marginalCCFixture), 3), rate, afcStepToneHz, afcStepToneRel, toneAt)
	got := replayTETRAPipeline(t, iq, rate, toneAt)
	t.Logf("tone from %.1f s: bsch %d/%d sch %d (SCH chunks after 3.6 s: %d), steps %d, max |offset| after the tone %.0f Hz",
		toneAt, got.bschOK, got.bschFail, got.sch, got.schChunksAfter(3.6), got.steps, got.maxAbsOffAfter)

	// Main: the estimate latches one bucket high at ~3.53 s and no SCH block
	// decodes after it (74 SCH, all before the latch).
	if n := got.schChunksAfter(3.6); n < 20 {
		t.Errorf("only %d chunks decoded SCH after 3.6 s, want SCH to keep decoding (main: 0)", n)
	}
	if got.steps != 0 {
		t.Errorf("AFC bucket steps = %d, want 0 (the bucket never left)", got.steps)
	}
	if got.maxAbsOffAfter > 1500 {
		t.Errorf("AFC offset reached %.0f Hz under the tone, want it held at the true ~−370 Hz carrier", got.maxAbsOffAfter)
	}
}

// TestTETRAPipelineAFCStepNoHarm: on both real-air fixtures with no fault the
// production pipeline takes no step and decodes exactly what the unstepped
// twin does.
func TestTETRAPipelineAFCStepNoHarm(t *testing.T) {
	const rate = 144_000.0
	scbsRaw := loadCS16(t, "../../../cmd/gophertrunk/testdata/tetra-scbs-cc.cs16")
	scbs := dsp.NewResampler(72, 25, 16, 9.0).Process(nil, scbsRaw) // 50 → 144 kS/s
	for _, c := range []struct {
		name string
		iq   []complex64
	}{
		{"marginal", loopTETRAIQ(loadCS16(t, marginalCCFixture), 3)},
		{"scbs", loopTETRAIQ(scbs, 3)},
	} {
		ref := replayUnstepped(t, c.iq, rate)
		got := replayTETRAPipeline(t, c.iq, rate, 0)
		t.Logf("%s: unstepped bsch %d/%d sch %d | production bsch %d/%d sch %d steps %d",
			c.name, ref.bschOK, ref.bschFail, ref.sch, got.bschOK, got.bschFail, got.sch, got.steps)
		if got.steps != 0 {
			t.Errorf("%s: %d AFC bucket steps on a fault-free capture, want 0", c.name, got.steps)
		}
		if got.bschOK != ref.bschOK || got.bschFail != ref.bschFail || got.sch != ref.sch {
			t.Errorf("%s: counts differ from the unstepped chain: bsch %d/%d sch %d, want %d/%d %d",
				c.name, got.bschOK, got.bschFail, got.sch, ref.bschOK, ref.bschFail, ref.sch)
		}
	}
}

// TestTETRAPipelineAFCStepIgnoresNoise: white and band-limited noise take no
// step. (The sync correlator raises almost no candidates on noise — 6 in
// 600 s of random dibits, none CRC-valid — so this mainly pins that nothing
// else moves the AFC; the false-candidate floor is pinned at the stepper,
// TestSyncStepperHoldsAtFalseCandidateFloor.)
func TestTETRAPipelineAFCStepIgnoresNoise(t *testing.T) {
	const rate = 144_000.0
	const secs = 20
	rng := rand.New(rand.NewSource(1))
	white := make([]complex64, secs*int(rate))
	for i := range white {
		white[i] = complex(float32(rng.NormFloat64()*0.01), float32(rng.NormFloat64()*0.01))
	}
	// ±12 kHz band-limited: decimate by 6 and interpolate back.
	band := dsp.NewResampler(6, 1, 16, 9.0).Process(nil, dsp.NewResampler(1, 6, 16, 9.0).Process(nil, white))
	for _, c := range []struct {
		name string
		iq   []complex64
	}{{"white", white}, {"band-limited", band}} {
		got := replayTETRAPipeline(t, c.iq, rate, 0)
		t.Logf("%s noise %d s: bsch %d/%d steps %d", c.name, secs, got.bschOK, got.bschFail, got.steps)
		if got.steps != 0 {
			t.Errorf("%s noise: %d AFC bucket steps, want 0", c.name, got.steps)
		}
	}
}

// fakeSteppedAFCPipeline reports an offset and a sync-burst step count.
type fakeSteppedAFCPipeline struct {
	fakeAFCPipeline
	steps int
}

func (f *fakeSteppedAFCPipeline) AFCBucketSteps() int { return f.steps }

// TestCarrierOffsetWarnCarriesBucketSteps: the #815 WARN names the step count
// when the pipeline reports one, so a field log shows whether the offset it
// quotes follows a sync-burst step; a pipeline without steps is unchanged.
func TestCarrierOffsetWarnCarriesBucketSteps(t *testing.T) {
	var buf bytes.Buffer
	d := newOffsetTestDecoder(t, &buf)
	d.active = &fakeSteppedAFCPipeline{fakeAFCPipeline: fakeAFCPipeline{offsetHz: 12500}, steps: 2}
	d.locked.Store(true)
	d.checkCarrierOffsetLocked()
	if !strings.Contains(buf.String(), "afc_bucket_steps=2") {
		t.Errorf("WARN missing afc_bucket_steps=2; log: %q", buf.String())
	}

	buf.Reset()
	d2 := newOffsetTestDecoder(t, &buf)
	d2.active = &fakeAFCPipeline{offsetHz: 12500}
	d2.locked.Store(true)
	d2.checkCarrierOffsetLocked()
	if strings.Contains(buf.String(), "afc_bucket_steps") {
		t.Errorf("WARN from a pipeline without steps names afc_bucket_steps; log: %q", buf.String())
	}
}
