package main

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/powersweep"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
)

// narrowTestSDR tunes only through SetCenterFreq and reports a 32-bit range,
// as every driver without sdr.WideTuner does.
type narrowTestSDR struct{}

func (narrowTestSDR) Info() sdr.Info              { return sdr.Info{Driver: "rtlsdr"} }
func (narrowTestSDR) SetCenterFreq(uint32) error  { return nil }
func (narrowTestSDR) SetSampleRate(uint32) error  { return nil }
func (narrowTestSDR) SetGain(int) error           { return nil }
func (narrowTestSDR) SetPPM(int) error            { return nil }
func (narrowTestSDR) SetBiasTee(bool) error       { return nil }
func (narrowTestSDR) Close() error                { return nil }
func (narrowTestSDR) FreqRange() (uint32, uint32) { return 24_000_000, 1_766_000_000 }
func (narrowTestSDR) StreamIQ(context.Context) (<-chan []complex64, error) {
	return nil, nil
}

// wideTestSDR reports a 64-bit range, as a HackRF does.
type wideTestSDR struct{ narrowTestSDR }

func (wideTestSDR) SetCenterFreqHz(uint64) error  { return nil }
func (wideTestSDR) FreqRangeHz() (uint64, uint64) { return 1_000_000, 6_000_000_000 }

func planFor(t *testing.T, spec string) powersweep.Plan {
	t.Helper()
	r, err := powersweep.ParseRange(spec)
	if err != nil {
		t.Fatal(err)
	}
	p, err := powersweep.NewPlan(r, 2_400_000, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestPowerRangeCheck: a 5 GHz sweep is refused before the first tune on a
// driver that tunes only through SetCenterFreq, and on a 64-bit driver only
// past its own range. A 32-bit driver's own FreqRange top is not checked:
// sweeps near an RTL-SDR's top edge worked before and still do.
func TestPowerRangeCheck(t *testing.T) {
	err := powerRangeCheck(narrowTestSDR{}, planFor(t, "5725M:5730M:10k"))
	if err == nil || !strings.Contains(err.Error(), "rtlsdr driver tunes only up to 4294.967295 MHz") {
		t.Errorf("narrow driver at 5.7 GHz: %v", err)
	}
	if err := powerRangeCheck(narrowTestSDR{}, planFor(t, "1760M:1770M:10k")); err != nil {
		t.Errorf("narrow driver at its top edge: %v", err)
	}
	if err := powerRangeCheck(wideTestSDR{}, planFor(t, "5725M:5730M:10k")); err != nil {
		t.Errorf("wide driver at 5.7 GHz: %v", err)
	}
	err = powerRangeCheck(wideTestSDR{}, planFor(t, "6100M:6105M:10k"))
	if err == nil || !strings.Contains(err.Error(), "tunes 1.000000 to 6000.000000 MHz") {
		t.Errorf("wide driver past its range: %v", err)
	}
	if top := powerTuneTop(narrowTestSDR{}); top != sdr.MaxNarrowTuneHz {
		t.Errorf("narrow top %d", top)
	}
	if top := powerTuneTop(wideTestSDR{}); top != 6_000_000_000 {
		t.Errorf("wide top %d", top)
	}
}

// TestListenTunerAboveUint32: `listen` puts the tuner beside a 5.8 GHz
// channel without wrapping the frequency.
func TestListenTunerAboveUint32(t *testing.T) {
	hz, err := listenCmdTunerHz(5_805_000_000, 518_000)
	if err != nil || hz != 5_804_482_000 {
		t.Fatalf("tuner %d Hz (%v), want 5804482000", hz, err)
	}
}

// TestCaptureCentersAboveUint32: -centers takes slice centres above 4.29 GHz.
func TestCaptureCentersAboveUint32(t *testing.T) {
	got, err := parseCaptureCenters("5805000000,5806000000")
	if err != nil || len(got) != 2 || got[1] != 5_806_000_000 {
		t.Fatalf("centres %v (%v)", got, err)
	}
	if p := captureSlicePath("cap.raw", 5_805_000_000); p != "cap-5805.0000MHz.raw" {
		t.Errorf("slice path %q", p)
	}
}

// TestSpectrumReportAboveUint32: a capture centred at 5.8 GHz reports its
// carrier's absolute frequency there, not wrapped to 1.5 GHz.
func TestSpectrumReportAboveUint32(t *testing.T) {
	const rate = 2_000_000.0
	iq := synthTone(1<<15, 250_000, rate, 0.01)
	r := buildSpectrumReport(iq, rate, 5_805_000_000, 4096, 10, 12500)
	if r.CenterHz != 5_805_000_000 || len(r.Carriers) != 1 {
		t.Fatalf("centre %d, carriers %+v", r.CenterHz, r.Carriers)
	}
	if d := math.Abs(float64(r.Carriers[0].FreqHz) - 5_805_250_000); d > rate/4096 {
		t.Fatalf("carrier at %d Hz, want 5805250000", r.Carriers[0].FreqHz)
	}
}
