package ccdecoder

import (
	"sort"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/tetra"
	tetrarx "github.com/MattCheramie/GopherTrunk/internal/radio/tetra/receiver"
)

// bschYieldAtRate decodes a 144 kHz TETRA capture as a stream at rateHz
// would be: resampled to that rate (demod.SampledAt, nothing shared with the
// receiver's own resampler) and handed to a receiver built for it, in the
// voice chain's configuration (composer.runTETRAVoiceChain: the CC settings
// plus the DC block). The yield is CRC-clean BSCH, the one decode a
// control-channel capture offers whatever chain hears it.
//
// A rate under 144 kHz is band-limited first, as the tap that produces such a
// stream does: resampling the capture down as it is would fold its noise from
// beyond the new Nyquist onto a 10 dB channel.
func bschYieldAtRate(t *testing.T, iq144k []complex64, rateHz float64) (ok, fail int64) {
	t.Helper()
	iq := iq144k
	if rateHz < 144_000 {
		lp := filter.NewFIR(filter.LowpassKaiser(193, 0.42*rateHz/144_000, 7.0))
		iq = lp.Process(nil, iq)
	}
	if rateHz != 144_000 {
		iq = demod.SampledAt(iq, 144_000, rateHz)
	}
	bus := events.NewBus(8)
	t.Cleanup(bus.Close)
	cc := tetra.New(tetra.Options{SystemName: "offrate", Bus: bus})
	cc.SetChannelCoding(tetra.ChannelCodingOn)
	ch, _ := tetra.ParseChannelType("")
	cc.SetExpectedChannel(ch)
	cc.SetColourCode(0)
	rx := tetrarx.New(tetrarx.Options{
		SampleRateHz:        rateHz,
		DibitSink:           func(dibits []uint8, baseIdx int) { cc.Process(dibits, baseIdx) },
		SoftSink:            func(diffs []complex64, baseIdx int) { cc.StashSoft(diffs, baseIdx) },
		ClockMode:           tetrarx.ClockGardner,
		GardnerGain:         0.005,
		EnableAFC:           true,
		EnableChannelFilter: true,
		EnableEqualizer:     true,
		EnableDCBlock:       true,
		TimingAcquisition:   true,
	})
	chunk := int(rateHz * 65536 / 144_000)
	for pos := 0; pos < len(iq); pos += chunk {
		rx.Process(iq[pos:min(pos+chunk, len(iq))])
	}
	return cc.BSCHCounts()
}

// medianBSCHYield is the middle count of five decodes that start 29 samples
// apart (five different places in the 8-sample symbol). One decode is not a
// measurement on this capture: it is 2 s of a 10 dB channel with no timing
// seed, and about one start in a hundred leaves the timing loop hung for most
// of it at ANY rate (measured over 400 start offsets: 5 under 30 BSCH at
// 144 kHz, 5 at 150 kHz, one of them near zero in each). The median is what
// the receiver does from an ordinary start.
func medianBSCHYield(t *testing.T, iq144k []complex64, rateHz float64) (median int64, all []int64) {
	t.Helper()
	for k := 0; k < 5; k++ {
		ok, _ := bschYieldAtRate(t, iq144k[29*k:], rateHz)
		all = append(all, ok)
	}
	sorted := append([]int64(nil), all...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	return sorted[len(sorted)/2], all
}

// TestTETRARealAirDecodesAtAVoiceChainsRate is the issue #1438 TETRA defect
// on real air. The receiver rounded the channel rate's samples per symbol to
// a whole number, and only the control-channel path hands it 144 kHz: a
// dedicated voice SDR's chain divides the SDR rate by a whole number (2.4 and
// 3 MS/s: 150 kHz; 2.048 MS/s: 146286 Hz; 250 kS/s is passed through), and a
// wideband voice tap is 48 kHz. The real control-channel capture, heard at
// each of those rates, decoded on the old receiver no BSCH at all at 150 kHz,
// 146286 Hz and 48 kHz and 9 at 250 kHz (13.9 samples per symbol, rounded to
// 14: 0.8 % off), against 36 at 144 kHz. It now decodes at every rate what it
// does at 144 kHz.
func TestTETRARealAirDecodesAtAVoiceChainsRate(t *testing.T) {
	iq := loadCS16(t, marginalCCFixture)
	base, all := medianBSCHYield(t, iq, 144_000)
	t.Logf("144000.0 Hz: median %d CRC-clean BSCH of %v", base, all)
	if base < 25 {
		t.Fatalf("the capture decodes only %d BSCH at 144 kHz; the fixture is not what this test expects", base)
	}
	for _, rateHz := range []float64{2_400_000.0 / 16, 2_048_000.0 / 14, 250_000, 48_000} {
		ok, all := medianBSCHYield(t, iq, rateHz)
		t.Logf("%8.1f Hz: median %d CRC-clean BSCH of %v", rateHz, ok, all)
		if ok < base-2 {
			t.Errorf("%.1f Hz: median %d CRC-clean BSCH, want the %d of 144 kHz (within 2)", rateHz, ok, base)
		}
	}
}
