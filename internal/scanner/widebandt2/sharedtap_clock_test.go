package widebandt2

import (
	"context"
	"io"
	"log/slog"
	"math"
	"math/cmplx"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/wbvoice"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// engineTapProvider is the daemon's adapter (cmd/gophertrunk), here so a
// VirtualTuner can open taps on a real engine's bank in this package.
type engineTapProvider struct{ e *Engine }

func (p engineTapProvider) SharedTapRateHz(outRateHz float64) (float64, error) {
	return p.e.SharedTapRateHz(outRateHz)
}

func (p engineTapProvider) OpenSharedTap(offsetHz, outRateHz float64) (wbvoice.SharedTap, error) {
	t, err := p.e.OpenSharedTap(offsetHz, outRateHz)
	if err != nil {
		return nil, err
	}
	return t, nil
}

// toneHz reads the frequency of a single tone from its mean phase step.
func toneHz(x []complex64, rate float64) float64 {
	var acc complex128
	for i := 1; i < len(x); i++ {
		acc += complex128(x[i]) * cmplx.Conj(complex128(x[i-1]))
	}
	return cmplx.Phase(acc) * rate / (2 * math.Pi)
}

// The SDR clock correction (#1438) holds on a shared tap: a VirtualTuner
// whose stream is a tap on the engine's overlap-save bank opens it at the
// nominal offset plus target × ppm, reads the SDR's clock error again at
// each SetCenterFreq, and reports the correction in TapGeometry, which is
// what composer/carrier_offset.go adds back. A carrier 300 Hz above the
// granted frequency, as an SDR whose clock is that many ppm off receives
// it, must come out of the tap at +300 Hz.
func TestSharedTapAppliesTheClockCorrection(t *testing.T) {
	const (
		rate   = 2_400_000
		center = 851_000_000
		target = 851_612_500
		above  = 300.0
	)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus := events.NewBus(256)
	defer bus.Close()
	eng, err := New(Options{
		Device: newMockDevice(nil), Bus: bus, Log: log, SampleRateHz: rate, CenterFreqHz: center,
		TunerStrategy: "ols", Systems: []trunking.System{p25Phase1System("cc", center+100_000)},
		Channels: []ChannelConfig{{FrequencyHz: center + 100_000, SystemName: "cc"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var ppm float64
	vt, err := wbvoice.New(wbvoice.Options{
		Serial: "wb:CLK:tap-0", Broker: iqtap.New(nopDevice{}, 0, log),
		WidebandCenterHz: center, SDRSampleRateHz: rate, Log: log,
		ClockErrorPPM: func() (float64, bool) { return ppm, true },
		SharedTaps:    engineTapProvider{eng},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []float64{6.5, -3.0} {
		ppm = p
		if err := vt.SetCenterFreq(target); err != nil {
			t.Fatal(err)
		}
		corr := math.Round(target * p * 1e-6)
		g := vt.TapGeometry()
		if g.Converter != sdr.ConverterOverlapSave || g.ClockCorrectionHz != corr || g.ClockPPM != p {
			t.Fatalf("ppm %+.1f: geometry %+v, want converter %q and a %.0f Hz correction", p, g, sdr.ConverterOverlapSave, corr)
		}
		ctx, cancel := context.WithCancel(context.Background())
		out, loss, err := vt.StreamIQWithLoss(ctx)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		const seconds = 0.3 // 15 blocks: inside the tap's buffer, so nothing drops
		want := int(seconds*50) * 960
		got := make(chan []complex64, 1)
		go func() {
			var all []complex64
			for c := range out {
				all = append(all, c...)
				if len(all) >= want-960 {
					break
				}
			}
			got <- all
		}()
		for _, c := range toneChunks(rate, float64(target-center)+corr+above, seconds, 16384) {
			eng.bank.Process(c)
		}
		var iq []complex64
		select {
		case iq = <-got:
		case <-time.After(10 * time.Second):
			t.Fatalf("ppm %+.1f: the shared tap delivered too little", p)
		}
		cancel()
		if n := loss(); n != 0 {
			t.Errorf("ppm %+.1f: %d chunks lost", p, n)
		}
		// Past the filter's 2.5 ms delay and the first block.
		if f := toneHz(iq[960:], vt.SampleRateExactHz()); math.Abs(f-above) > 2 {
			t.Errorf("ppm %+.1f: the carrier comes out at %+.1f Hz, want %+.0f (the tap missed the %.0f Hz correction)", p, f, above, corr)
		}
	}
}
