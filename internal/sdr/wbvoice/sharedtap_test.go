package wbvoice

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
)

// fakeSharedTap is a SharedTap whose blocks the test pushes; push drops (and
// counts) like the engine's pump-side sink does when C is full.
type fakeSharedTap struct {
	c       chan []complex64
	rate    float64
	dropped atomic.Uint64
	missed  atomic.Uint64
	closed  atomic.Bool
	once    sync.Once
	mu      sync.Mutex
}

func (f *fakeSharedTap) C() <-chan []complex64 { return f.c }
func (f *fakeSharedTap) Dropped() uint64       { return f.dropped.Load() }
func (f *fakeSharedTap) Missed() uint64        { return f.missed.Load() }
func (f *fakeSharedTap) RateHz() float64       { return f.rate }
func (f *fakeSharedTap) Close() {
	f.once.Do(func() {
		f.mu.Lock()
		f.closed.Store(true)
		close(f.c)
		f.mu.Unlock()
	})
}

func (f *fakeSharedTap) push(b []complex64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed.Load() {
		return
	}
	select {
	case f.c <- b:
	default:
		f.dropped.Add(1)
	}
}

type fakeProvider struct {
	rate     float64
	rateErr  error
	openErr  error
	tapRate  float64 // 0: same as rate
	mu       sync.Mutex
	offsets  []float64
	outRates []float64
	taps     []*fakeSharedTap
}

func (p *fakeProvider) SharedTapRateHz(outRateHz float64) (float64, error) {
	if p.rateErr != nil {
		return 0, p.rateErr
	}
	return p.rate, nil
}

func (p *fakeProvider) OpenSharedTap(offsetHz, outRateHz float64) (SharedTap, error) {
	if p.openErr != nil {
		return nil, p.openErr
	}
	r := p.tapRate
	if r == 0 {
		r = p.rate
	}
	t := &fakeSharedTap{c: make(chan []complex64, 4), rate: r}
	p.mu.Lock()
	p.offsets = append(p.offsets, offsetHz)
	p.outRates = append(p.outRates, outRateHz)
	p.taps = append(p.taps, t)
	p.mu.Unlock()
	return t, nil
}

func (p *fakeProvider) lastTap() *fakeSharedTap {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.taps) == 0 {
		return nil
	}
	return p.taps[len(p.taps)-1]
}

func newSharedTestTuner(t *testing.T, serial string, p SharedTapProvider, ppm func() (float64, bool)) (*VirtualTuner, *fakeDevice) {
	t.Helper()
	return newSharedTestTunerAt(t, serial, 2_500_000, p, ppm)
}

func newSharedTestTunerAt(t *testing.T, serial string, rate uint32, p SharedTapProvider, ppm func() (float64, bool)) (*VirtualTuner, *fakeDevice) {
	t.Helper()
	fake := newFakeDevice()
	fake.info.Serial = serial
	broker := iqtap.New(fake, 0, slog.New(slog.NewTextHandler(io.Discard, nil)))
	v, err := New(Options{
		Serial: "wb:" + serial + ":tap-0", Broker: broker,
		WidebandCenterHz: 770_000_000, SDRSampleRateHz: rate,
		ClockErrorPPM: ppm, SharedTaps: p,
	})
	if err != nil {
		t.Fatal(err)
	}
	return v, fake
}

// With a provider the reported rates are the shared tap's, before and after
// SetCenterFreq, even where the tuner's own DDC would land off 48 kHz.
func TestSharedTapRatesComeFromTheProvider(t *testing.T) {
	// 390.625 kS/s: the own DDC's rational resampler lands off 48 kHz
	// (TestSampleRateExactHzMatchesDDCBank), so a rate that came from the
	// wrong path would show.
	const sdrRate = 390_625
	const target = 770_100_000
	p := &fakeProvider{rate: 48000}
	v, _ := newSharedTestTunerAt(t, "SHR-RATE", sdrRate, p, nil)
	own, _ := New(Options{Serial: "x", Broker: v.broker, WidebandCenterHz: 770_000_000, SDRSampleRateHz: sdrRate})
	if err := own.SetCenterFreq(target); err != nil {
		t.Fatal(err)
	}
	if own.SampleRateExactHz() == 48000 {
		t.Fatalf("test needs an own-DDC rate off 48 kHz, got exactly 48000")
	}
	if got := v.SampleRateExactHz(); got != 48000 {
		t.Errorf("before SetCenterFreq: SampleRateExactHz %.3f, want the provider's 48000", got)
	}
	if err := v.SetCenterFreq(target); err != nil {
		t.Fatal(err)
	}
	if got := v.SampleRateExactHz(); got != 48000 {
		t.Errorf("SampleRateExactHz %.3f, want the provider's 48000 (own DDC %.3f)", got, own.SampleRateExactHz())
	}
	if got := v.SampleRateHz(); got != 48000 {
		t.Errorf("SampleRateHz %d, want 48000", got)
	}
	if g := v.TapGeometry(); g.OutRateHz != 48000 || g.OffsetHz != 100_000 {
		t.Errorf("TapGeometry out %.3f offset %.0f, want 48000 / 100000", g.OutRateHz, g.OffsetHz)
	}
	if !v.UsesSharedTaps() || own.UsesSharedTaps() {
		t.Error("UsesSharedTaps wrong")
	}

	// SetSharedTaps switches a tuner built without one, and back.
	if err := own.SetSharedTaps(p); err != nil {
		t.Fatal(err)
	}
	if own.SampleRateExactHz() != 48000 {
		t.Errorf("after SetSharedTaps: %.3f, want 48000", own.SampleRateExactHz())
	}
	if err := own.SetSharedTaps(nil); err != nil {
		t.Fatal(err)
	}
	if got := own.SampleRateExactHz(); got == 48000 {
		t.Errorf("after SetSharedTaps(nil) the rate stayed the shared tap's")
	}
	if err := own.SetSharedTaps(&fakeProvider{rateErr: errors.New("no")}); err == nil || own.UsesSharedTaps() {
		t.Errorf("SetSharedTaps accepted a provider that cannot open a tap (err %v)", err)
	}
}

// The shared tap opens at the clock-corrected offset, at 48 kHz, and the
// stream forwards its blocks; cancelling the call's context closes the tap
// and the output channel.
func TestSharedTapStreamOpensAtCorrectedOffsetAndClosesOnCancel(t *testing.T) {
	p := &fakeProvider{rate: 48000}
	const ppm = 6.5
	v, _ := newSharedTestTuner(t, "SHR-OFF", p, func() (float64, bool) { return ppm, true })
	const target = 770_506_250
	if err := v.SetCenterFreq(target); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	out, loss, err := v.StreamIQWithLoss(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantOffset := float64(target-770_000_000) + 5008 // round(770506250·6.5e-6)
	if len(p.offsets) != 1 || p.offsets[0] != wantOffset || p.outRates[0] != NarrowbandRateHz {
		t.Fatalf("opened taps at %v (rates %v), want one at %.0f Hz / 48000", p.offsets, p.outRates, wantOffset)
	}
	tap := p.lastTap()
	blk := make([]complex64, 960)
	blk[0] = 1
	tap.push(blk)
	select {
	case got := <-out:
		if len(got) != 960 || got[0] != 1 {
			t.Errorf("forwarded block len %d first %v", len(got), got[0])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no block forwarded")
	}
	if loss() != 0 {
		t.Errorf("loss %d on a clean stream", loss())
	}
	cancel()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case _, ok := <-out:
			if !ok {
				if !tap.closed.Load() {
					t.Error("output closed but the shared tap was not")
				}
				return
			}
		case <-deadline:
			t.Fatal("output channel not closed after cancel")
		}
	}
}

// Loss = the shared tap's own drops (a stalled consumer) + the chunks the
// engine skipped while a hunt borrowed the SDR + the physical SDR driver's
// drops since the call began.
func TestSharedTapStreamCountsLoss(t *testing.T) {
	p := &fakeProvider{rate: 48000}
	const serial = "SHR-LOSS"
	v, fake := newSharedTestTuner(t, serial, p, nil)
	if err := v.SetCenterFreq(770_100_000); err != nil {
		t.Fatal(err)
	}
	sdr.NotifyIQDrop(fake.info) // before the call: not this call's loss
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out, loss, err := v.StreamIQWithLoss(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tap := p.lastTap()
	// Nobody reads out: the forwarder fills out (16), holds one, then the
	// tap's own channel (4) fills and the rest drop.
	for i := 0; i < 40; i++ {
		tap.push(make([]complex64, 960))
		time.Sleep(time.Millisecond)
	}
	if tap.Dropped() == 0 {
		t.Fatal("a stalled consumer dropped nothing")
	}
	sdr.NotifyIQDrop(fake.info)
	sdr.NotifyIQDrop(fake.info)
	tap.missed.Add(3)
	if got, want := loss(), tap.Dropped()+3+2; got != want {
		t.Errorf("loss %d, want tap drops %d + 3 skipped while suspended + 2 driver drops", got, tap.Dropped())
	}
	_ = out
}

// A provider that refuses is an error at SetCenterFreq (rate) or StreamIQ
// (open), never a silent switch to the tuner's own DDC at another rate.
func TestSharedTapErrorsDoNotFallBack(t *testing.T) {
	refuse := errors.New("engine refuses")
	p := &fakeProvider{rate: 48000, openErr: refuse}
	v, _ := newSharedTestTuner(t, "SHR-ERR", p, nil)
	if err := v.SetCenterFreq(770_100_000); err != nil {
		t.Fatal(err)
	}
	if _, _, err := v.StreamIQWithLoss(context.Background()); !errors.Is(err, refuse) {
		t.Errorf("StreamIQWithLoss with a refusing provider: %v, want its error", err)
	}
	// A tap at a rate other than the one reported is refused and closed.
	p2 := &fakeProvider{rate: 48000, tapRate: 47999}
	v2, _ := newSharedTestTuner(t, "SHR-ERR2", p2, nil)
	if err := v2.SetCenterFreq(770_100_000); err != nil {
		t.Fatal(err)
	}
	if _, _, err := v2.StreamIQWithLoss(context.Background()); err == nil {
		t.Error("a shared tap at a rate other than the reported one was accepted")
	} else if !p2.lastTap().closed.Load() {
		t.Error("the mismatched tap was not closed")
	}
	// A provider whose rate query fails makes SetCenterFreq fail.
	p3 := &fakeProvider{rate: 48000}
	v3, _ := newSharedTestTuner(t, "SHR-ERR3", p3, nil)
	p3.rateErr = refuse
	if err := v3.SetCenterFreq(770_100_000); !errors.Is(err, refuse) {
		t.Errorf("SetCenterFreq with a failing rate query: %v, want its error", err)
	}
}

// With no provider nothing changes: the stream runs the tuner's own DDC
// (pinned in detail by the existing StreamIQ tests); here only that no
// provider means no shared tap path is taken.
func TestNoProviderKeepsOwnDDC(t *testing.T) {
	v, _ := newSharedTestTuner(t, "SHR-NONE", nil, nil)
	if v.UsesSharedTaps() {
		t.Fatal("a tuner without a provider reports shared taps")
	}
}

// A shared tap's geometry describes the tap the engine's bank opens, not
// the DDC the tuner no longer runs: the offset and clock correction the tap
// is opened at, the provider's output rate, and the overlap-save converter.
// A tuner on its own DDC leaves the converter empty.
func TestSharedTapGeometryDescribesTheSharedTap(t *testing.T) {
	const sdrRate = 390_625 // own DDC lands off 48 kHz (see above)
	const target = 770_100_000
	const ppm = 6.5
	p := &fakeProvider{rate: 48000}
	v, _ := newSharedTestTunerAt(t, "SHR-GEOM", sdrRate, p, func() (float64, bool) { return ppm, true })
	if err := v.SetCenterFreq(target); err != nil {
		t.Fatal(err)
	}
	g := v.TapGeometry()
	if g.Converter != sdr.ConverterOverlapSave {
		t.Errorf("Converter %q, want %q", g.Converter, sdr.ConverterOverlapSave)
	}
	if g.OutRateHz != 48000 || g.InRateHz != sdrRate {
		t.Errorf("rates in %.0f out %.3f, want %d / 48000", g.InRateHz, g.OutRateHz, sdrRate)
	}
	if g.OffsetHz != 100_000 || g.ClockCorrectionHz == 0 || g.ClockPPM != ppm {
		t.Fatalf("offset %.0f correction %.1f ppm %.2f, want 100000 / non-zero / %.2f", g.OffsetHz, g.ClockCorrectionHz, g.ClockPPM, ppm)
	}
	// The stream really opens where the geometry says.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, _, err := v.StreamIQWithLoss(ctx); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	opened, rate := p.offsets[0], p.outRates[0]
	p.mu.Unlock()
	if opened != g.OffsetHz+g.ClockCorrectionHz {
		t.Errorf("tap opened at %.1f Hz, geometry says %.1f + %.1f", opened, g.OffsetHz, g.ClockCorrectionHz)
	}
	if p.taps[0].RateHz() != g.OutRateHz || rate != NarrowbandRateHz {
		t.Errorf("tap rate %.3f (asked %.0f), geometry out %.3f", p.taps[0].RateHz(), rate, g.OutRateHz)
	}

	own, _ := New(Options{Serial: "own", Broker: v.broker, WidebandCenterHz: 770_000_000, SDRSampleRateHz: sdrRate})
	if err := own.SetCenterFreq(target); err != nil {
		t.Fatal(err)
	}
	if c := own.TapGeometry().Converter; c != "" {
		t.Errorf("own-DDC tuner reports converter %q, want empty", c)
	}
}
