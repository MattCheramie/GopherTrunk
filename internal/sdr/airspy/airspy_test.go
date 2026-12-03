package airspy

import (
	"context"
	"encoding/binary"
	"math"
	"math/cmplx"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/rtlsdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/rtlsdr/usb"
)

func withDevice(t *testing.T) (*Device, *usb.MockTransport) {
	t.Helper()
	mt := usb.NewMockTransport()
	return &Device{t: mt, info: sdr.Info{Driver: driverName, Serial: "test"}}, mt
}

func TestDriverEnumerateOpenReadsSamplerates(t *testing.T) {
	// On Open the driver reads the samplerate table (count first, then
	// list). SET_SAMPLE_TYPE is deferred until StreamIQ starts.
	openCalled := false
	enum := &usb.MockEnumerator{
		Devices: []usb.Descriptor{
			{Bus: 1, Address: 4, VID: vidAirspy, PID: pidAirspy, Serial: "AS1", Product: "Airspy R2", Path: "mock/1"},
		},
		OpenFunc: func(d usb.Descriptor) (*usb.MockTransport, error) {
			openCalled = true
			mt := usb.NewMockTransport()
			count := make([]byte, 4)
			binary.LittleEndian.PutUint32(count, 2)
			list := make([]byte, 8)
			binary.LittleEndian.PutUint32(list[0:4], 10_000_000)
			binary.LittleEndian.PutUint32(list[4:8], 2_500_000)
			mt.Script = []usb.CtrlExchange{
				{BRequest: reqReceiverMode, WValue: receiverModeOff},
				{In: true, BRequest: reqGetSamplerates, WValue: 0, WIndex: 0, Reply: count, N: 4},
				{In: true, BRequest: reqGetSamplerates, WValue: 0, WIndex: 2, Reply: list, N: 8},
			}
			return mt, nil
		},
	}
	drv := New(enum)
	infos, err := drv.Enumerate()
	if err != nil || len(infos) != 1 || infos[0].Serial != "AS1" {
		t.Fatalf("Enumerate = %+v, err=%v", infos, err)
	}
	if infos[0].TunerName != "R820T (Airspy R2)" {
		t.Errorf("Enumerate TunerName = %q, want R820T (Airspy R2)", infos[0].TunerName)
	}
	dev, err := drv.Open(0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !openCalled {
		t.Fatal("OpenFunc not invoked")
	}
	asDev := dev.(*Device)
	if len(asDev.rates) != 2 || asDev.rates[0] != 10_000_000 {
		t.Fatalf("samplerate table = %v", asDev.rates)
	}
	// The opened device must carry the gain ladder so `sdr list --probe`
	// (which reads dev.Info() post-open) doesn't report an empty list.
	if got := dev.Info().Gains; len(got) == 0 {
		t.Errorf("opened device Info().Gains is empty; want the gain ladder")
	}
	if err := dev.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestDriverOpenRetriesTransientDeviceGoneOnOpen(t *testing.T) {
	prevBackoff := openRetryBackoff
	openRetryBackoff = 0
	t.Cleanup(func() { openRetryBackoff = prevBackoff })

	openCalls := 0
	var second *usb.MockTransport

	enum := &usb.MockEnumerator{
		Devices: []usb.Descriptor{
			{Bus: 1, Address: 4, VID: vidAirspy, PID: pidAirspy, Serial: "AS1", Product: "Airspy R2", Path: "mock/1"},
		},
		OpenFunc: func(d usb.Descriptor) (*usb.MockTransport, error) {
			openCalls++
			switch openCalls {
			case 1:
				// Enumerate's one-off firmware-banner read (#1428).
				mt := usb.NewMockTransport()
				mt.Script = []usb.CtrlExchange{
					{In: true, BRequest: reqVersionStringRead, Reply: []byte("AirSpy NOS v1.0.0-rc10\x00")},
				}
				return mt, nil
			case 2:
				return nil, usb.ErrDeviceGone
			case 3:
				mt := usb.NewMockTransport()
				count := make([]byte, 4)
				binary.LittleEndian.PutUint32(count, 1)
				list := make([]byte, 4)
				binary.LittleEndian.PutUint32(list, 10_000_000)
				mt.Script = []usb.CtrlExchange{
					{BRequest: reqReceiverMode, WValue: receiverModeOff},
					{In: true, BRequest: reqGetSamplerates, WValue: 0, WIndex: 0, Reply: count, N: 4},
					{In: true, BRequest: reqGetSamplerates, WValue: 0, WIndex: 1, Reply: list, N: 4},
				}
				second = mt
				return mt, nil
			default:
				t.Fatalf("unexpected OpenFunc call #%d", openCalls)
			}
			return nil, nil
		},
	}

	drv := New(enum)
	if _, err := drv.Enumerate(); err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	dev, err := drv.Open(0)
	if err != nil {
		t.Fatalf("Open after transient ErrDeviceGone: %v", err)
	}
	defer dev.Close()

	if openCalls != 3 {
		t.Fatalf("OpenFunc calls = %d, want 3 (banner probe, transient failure, retry)", openCalls)
	}
	if second == nil {
		t.Fatalf("second transport not captured")
	}
}

func TestTunerNameDetectsMini(t *testing.T) {
	cases := []struct {
		product string
		want    string
	}{
		{"Airspy R2", "R820T (Airspy R2)"},
		{"Airspy Mini", "R820T (Airspy Mini)"},
		{"AIRSPY MINI", "R820T (Airspy Mini)"},
		{"airspy mini", "R820T (Airspy Mini)"},
		{"", "R820T (Airspy R2)"},
		{"Generic Airspy", "R820T (Airspy R2)"},
	}
	for _, c := range cases {
		if got := tunerNameFor(c.product); got != c.want {
			t.Errorf("tunerNameFor(%q) = %q, want %q", c.product, got, c.want)
		}
	}
}

func TestEnumerateTagsMini(t *testing.T) {
	enum := &usb.MockEnumerator{
		Devices: []usb.Descriptor{
			{Bus: 1, Address: 9, VID: vidAirspy, PID: pidAirspy, Serial: "MINI1", Product: "Airspy Mini"},
		},
	}
	drv := New(enum)
	infos, err := drv.Enumerate()
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if len(infos) != 1 || infos[0].TunerName != "R820T (Airspy Mini)" {
		t.Fatalf("Enumerate = %+v", infos)
	}
}

func TestSetCenterFreqEncoding(t *testing.T) {
	dev, mt := withDevice(t)
	payload := make([]byte, 4)
	binary.LittleEndian.PutUint32(payload, 162_550_000)
	mt.Script = []usb.CtrlExchange{
		{BRequest: reqSetFreq, Data: payload},
	}
	if err := dev.SetCenterFreq(162_550_000); err != nil {
		t.Fatalf("SetCenterFreq: %v", err)
	}
	if mt.Err != nil {
		t.Fatalf("transport: %v", mt.Err)
	}
}

func TestClosestRateIndex(t *testing.T) {
	// The advertised table holds IQ rates; closestRateIndex matches the
	// requested IQ rate against them directly (the firmware streams real at
	// 2× and the host converter decimates by two).
	dev := &Device{rates: []uint32{10_000_000, 2_500_000}}
	cases := []struct {
		iqHz uint32
		want int
	}{
		{10_000_000, 0}, // exact
		{9_000_000, 0},  // nearer 10M than 2.5M
		{4_000_000, 1},  // nearer 2.5M
		{2_500_000, 1},  // exact
	}
	for _, c := range cases {
		if got := dev.closestRateIndex(c.iqHz); got != c.want {
			t.Errorf("closestRateIndex(%d) = %d, want %d", c.iqHz, got, c.want)
		}
	}
	// No table → falls back to index 0.
	if (&Device{}).closestRateIndex(123) != 0 {
		t.Error("empty table should default to index 0")
	}
}

func TestActualSampleRateReportsSnap(t *testing.T) {
	// R2 IQ-rate table {10 MSPS, 2.5 MSPS}. ActualSampleRate reports the IQ
	// rate the firmware actually delivers so the daemon (effectiveStreamRate)
	// can warn on a snap and realign its down-converter.
	cases := []struct {
		name string
		req  uint32 // requested IQ rate
		want uint32 // delivered IQ rate
	}{
		{"exact 10MHz", 10_000_000, 10_000_000},
		{"exact 2.5MHz", 2_500_000, 2_500_000},
		{"6MHz snaps to 2.5MHz", 6_000_000, 2_500_000},
		{"4MHz snaps to 2.5MHz", 4_000_000, 2_500_000},
	}
	for _, c := range cases {
		dev := &Device{rates: []uint32{10_000_000, 2_500_000}, lastReqRate: c.req}
		got, err := dev.ActualSampleRate()
		if err != nil {
			t.Fatalf("%s: ActualSampleRate: %v", c.name, err)
		}
		if got != c.want {
			t.Errorf("%s: ActualSampleRate() = %d, want %d", c.name, got, c.want)
		}
	}

	// Before any SetSampleRate the device reports 0 so the caller falls back
	// to its requested value rather than a fabricated rate.
	if got, _ := (&Device{rates: []uint32{10_000_000}}).ActualSampleRate(); got != 0 {
		t.Errorf("ActualSampleRate() before SetSampleRate = %d, want 0", got)
	}
	// With no advertised table the requested rate passes through unchanged.
	if got, _ := (&Device{lastReqRate: 6_000_000}).ActualSampleRate(); got != 6_000_000 {
		t.Errorf("ActualSampleRate() with no table = %d, want 6000000", got)
	}
}

// TestActualSampleRateMatchesAdvertisedIQRate pins the Discord-reported bug:
// a real Airspy R2 advertises {10 MSPS, 2.5 MSPS} IQ rates (airspy.com), so a
// requested IQ rate of 10 MHz is delivered verbatim — the firmware streams the
// real ADC at 2× internally and the host converter decimates by two. The driver
// must therefore report 10 MHz, not half of it. Reporting 5 MHz made the daemon
// (effectiveStreamRate / issue #402) build the wideband down-converter at half
// the true rate, so every symbol clock ran 2× off and nothing decoded.
func TestActualSampleRateMatchesAdvertisedIQRate(t *testing.T) {
	dev := &Device{rates: []uint32{10_000_000, 2_500_000}}
	mt := usb.NewMockTransport()
	dev.t = mt
	// 10 MHz is the first advertised IQ rate → index 0.
	mt.Script = []usb.CtrlExchange{
		{In: true, BRequest: reqSetSamplerate, WValue: 0, WIndex: 0, Reply: []byte{0}, N: 1},
	}
	if err := dev.SetSampleRate(10_000_000); err != nil {
		t.Fatalf("SetSampleRate(10M): %v", err)
	}
	if mt.Err != nil {
		t.Fatalf("transport: %v", mt.Err)
	}
	got, err := dev.ActualSampleRate()
	if err != nil {
		t.Fatalf("ActualSampleRate: %v", err)
	}
	if got != 10_000_000 {
		t.Fatalf("ActualSampleRate() = %d, want 10000000 (the rate the R2 truly delivers)", got)
	}
}

// TestActualSampleRate_R2_2p5MSPS_Issue851 reproduces the #851 field report end
// to end through the real SetSampleRate path: an Airspy R2 (IQ-rate table
// {10 MSPS, 2.5 MSPS}) configured with sample_rate: 2500000 must select the
// firmware's 2.5 MSPS entry (index 1) AND report a delivered IQ rate of
// 2_500_000 — not half of it.
//
// This is the 2.5-MS/s control-channel sibling of the 10-MS/s wideband #764
// case. The regressed code multiplied the requested IQ rate by two before
// matching the table (2_500_000*2 = 5_000_000 ∉ {10M, 2.5M} → snap → rates[1]/2
// = 1_250_000), so ActualSampleRate reported 1.25 MS/s. The daemon then built
// the control DDC at 1.25 MS/s while the hardware still streamed 2.5 MS/s IQ
// (index 1), so the symbol clock ran 2× off and the P25 control channel lost
// every FSW. Asserting 2_500_000 here fails against that code and passes now.
func TestActualSampleRate_R2_2p5MSPS_Issue851(t *testing.T) {
	dev := &Device{rates: []uint32{10_000_000, 2_500_000}}
	mt := usb.NewMockTransport()
	dev.t = mt
	// 2.5 MHz is the second advertised IQ rate → firmware index 1.
	mt.Script = []usb.CtrlExchange{
		{In: true, BRequest: reqSetSamplerate, WValue: 0, WIndex: 1, Reply: []byte{0}, N: 1},
	}
	if err := dev.SetSampleRate(2_500_000); err != nil {
		t.Fatalf("SetSampleRate(2.5M): %v", err)
	}
	if mt.Err != nil {
		t.Fatalf("transport: %v (wanted IQ index 1)", mt.Err)
	}
	got, err := dev.ActualSampleRate()
	if err != nil {
		t.Fatalf("ActualSampleRate: %v", err)
	}
	if got != 2_500_000 {
		t.Fatalf("ActualSampleRate() = %d, want 2500000 (the rate the R2 truly delivers; 1250000 = the #851 regression)", got)
	}
}

func TestSetSampleRateEncodesByValueWhenNoTable(t *testing.T) {
	// With no rate table the param is a by-value encoding of the IQ rate in
	// kHz: IQ 4 MHz → 4000.
	dev := &Device{rates: nil}
	mt := usb.NewMockTransport()
	dev.t = mt
	mt.Script = []usb.CtrlExchange{
		{In: true, BRequest: reqSetSamplerate, WValue: 0, WIndex: 4000, Reply: []byte{0}, N: 1},
	}
	if err := dev.SetSampleRate(4_000_000); err != nil {
		t.Fatalf("SetSampleRate: %v", err)
	}
	if mt.Err != nil {
		t.Fatalf("transport: %v", mt.Err)
	}
}

func TestSetSampleRateUsesIndexWhenExactMatch(t *testing.T) {
	// IQ-rate table {10 MSPS, 2.5 MSPS}; requesting IQ 2.5 MHz selects index 1.
	dev := &Device{rates: []uint32{10_000_000, 2_500_000}}
	mt := usb.NewMockTransport()
	dev.t = mt
	mt.Script = []usb.CtrlExchange{
		{In: true, BRequest: reqSetSamplerate, WValue: 0, WIndex: 1, Reply: []byte{0}, N: 1},
	}
	if err := dev.SetSampleRate(2_500_000); err != nil {
		t.Fatalf("SetSampleRate exact: %v", err)
	}
	if mt.Err != nil {
		t.Fatalf("transport: %v", mt.Err)
	}
}

// TestSetSampleRateSelectsAdvertisedIQRate is the regression gate for the
// rate-model bug: a requested IQ rate the table advertises must select that
// entry's own index, so the firmware delivers exactly that IQ rate (it streams
// the real ADC at 2× internally; the host converter decimates back down).
func TestSetSampleRateSelectsAdvertisedIQRate(t *testing.T) {
	// An Airspy Mini advertises 6 MSPS and 3 MSPS IQ rates.
	cases := []struct {
		iqHz      uint32
		wantIndex uint16
	}{
		{6_000_000, 0}, // index 0
		{3_000_000, 1}, // index 1
	}
	for _, c := range cases {
		dev := &Device{rates: []uint32{6_000_000, 3_000_000}}
		mt := usb.NewMockTransport()
		dev.t = mt
		mt.Script = []usb.CtrlExchange{
			{In: true, BRequest: reqSetSamplerate, WValue: 0, WIndex: c.wantIndex, Reply: []byte{0}, N: 1},
		}
		if err := dev.SetSampleRate(c.iqHz); err != nil {
			t.Fatalf("SetSampleRate(%d): %v", c.iqHz, err)
		}
		if mt.Err != nil {
			t.Fatalf("SetSampleRate(%d) transport: %v (wanted IQ index %d)", c.iqHz, mt.Err, c.wantIndex)
		}
	}
}

func TestSplitAirspyGain(t *testing.T) {
	cases := []struct {
		tenthDB                   int
		wantLNA, wantMix, wantVGA int
	}{
		{0, 0, 0, 0},
		{30, 1, 0, 0},
		{90, 3, 0, 0},
		{600, 15, 5, 0},    // saturates LNA; remainder rolls to mixer
		{1500, 15, 15, 15}, // fully saturated
		// The values in docs/hardware.md (#1321): 1350 is the real maximum,
		// 1320 is not clamped, and 400 leaves the mixer and VGA at 0.
		{1350, 15, 15, 15},
		{1320, 15, 15, 14},
		{400, 13, 0, 0},
	}
	for _, c := range cases {
		l, m, v := splitAirspyGain(c.tenthDB)
		if l != c.wantLNA || m != c.wantMix || v != c.wantVGA {
			t.Errorf("splitAirspyGain(%d) = (%d,%d,%d), want (%d,%d,%d)",
				c.tenthDB, l, m, v, c.wantLNA, c.wantMix, c.wantVGA)
		}
	}
}

func TestSetGainAutoEnablesAGC(t *testing.T) {
	dev, mt := withDevice(t)
	mt.Script = []usb.CtrlExchange{
		{In: true, BRequest: reqSetLNAAGC, WIndex: 1, Reply: []byte{0}, N: 1},
		{In: true, BRequest: reqSetMixerAGC, WIndex: 1, Reply: []byte{0}, N: 1},
		{In: true, BRequest: reqSetVGAGain, WIndex: defaultVGAGain, Reply: []byte{0}, N: 1},
	}
	if err := dev.SetGain(-1); err != nil {
		t.Fatalf("SetGain(-1): %v", err)
	}
	if mt.Err != nil {
		t.Fatalf("transport: %v", mt.Err)
	}
}

func TestSetGainManualDisablesAGC(t *testing.T) {
	dev, mt := withDevice(t)
	mt.Script = []usb.CtrlExchange{
		{In: true, BRequest: reqSetLNAAGC, WIndex: 0, Reply: []byte{0}, N: 1},
		{In: true, BRequest: reqSetMixerAGC, WIndex: 0, Reply: []byte{0}, N: 1},
		{In: true, BRequest: reqSetLNAGain, WIndex: 3, Reply: []byte{0}, N: 1},
		{In: true, BRequest: reqSetMixerGain, WIndex: 0, Reply: []byte{0}, N: 1},
		{In: true, BRequest: reqSetVGAGain, WIndex: 0, Reply: []byte{0}, N: 1},
	}
	if err := dev.SetGain(90); err != nil { // 9 dB target → LNA=3, others 0
		t.Fatalf("SetGain(90): %v", err)
	}
	if mt.Err != nil {
		t.Fatalf("transport: %v", mt.Err)
	}
}

func TestSetBiasTeeRoundTrips(t *testing.T) {
	dev, mt := withDevice(t)
	portPin := (biasTeeGPIOPort << 5) | biasTeeGPIOPin
	mt.Script = []usb.CtrlExchange{
		{BRequest: reqGPIOWrite, WValue: 1, WIndex: portPin},
		{BRequest: reqGPIOWrite, WValue: 0, WIndex: portPin},
	}
	if err := dev.SetBiasTee(true); err != nil {
		t.Fatalf("SetBiasTee(on): %v", err)
	}
	if err := dev.SetBiasTee(false); err != nil {
		t.Fatalf("SetBiasTee(off): %v", err)
	}
	if mt.Err != nil {
		t.Fatalf("transport: %v", mt.Err)
	}
}

// realToneBuf renders n real ADC samples (unpacked little-endian uint16,
// 12-bit, DC at 2048) of a cosine at fHz given sampleHz, as the device would
// stream them.
func realToneBuf(n int, fHz, sampleHz float64) []byte {
	buf := make([]byte, 2*n)
	for i := 0; i < n; i++ {
		v := math.Cos(2 * math.Pi * fHz * float64(i) / sampleHz)
		s := uint16(2048 + 2000*v) // stay inside the 12-bit range
		binary.LittleEndian.PutUint16(buf[2*i:], s)
	}
	return buf
}

func TestIQConverterDecimatesByTwo(t *testing.T) {
	// 4096 real samples (8192 bytes) → 2048 complex samples.
	buf := realToneBuf(4096, 1_000_000, 5_000_000)
	got := newIQConverter().processRaw(buf)
	if len(got) != 2048 {
		t.Fatalf("processRaw len = %d, want 2048", len(got))
	}
}

// TestIQConverterRejectsImage is the regression gate for issue #454: feeding a
// real tone through the converter must yield a clean analytic (single-sided)
// complex stream. Before the fix the driver read real samples as interleaved
// I/Q, which the reporter saw as ~+78° phase imbalance and ~3.3 dB image
// rejection. We measure the same quantities here and require quadrature.
func TestIQConverterRejectsImage(t *testing.T) {
	const (
		hwRate = 5_000_000 // hardware rate (2× the 2.5 MSPS IQ rate)
		tone   = 1_000_000 // real tone inside the half-band passband
		nReal  = 1 << 18
	)
	out := newIQConverter().processRaw(realToneBuf(nReal, tone, hwRate))

	// Skip the filter warm-up so transient settling doesn't skew the stats.
	out = out[hbTaps:]

	var st rtlsdr.IQImbalanceStats
	st.Observe(out)

	if phase := math.Abs(st.PhaseImbalanceDeg()); phase > 1.0 {
		t.Errorf("phase imbalance = %.3f°, want < 1° (issue #454 saw +78°)", phase)
	}
	if rej := st.ImageRejectionDB(); rej < 40 {
		t.Errorf("image rejection = %.1f dB, want > 40 dB (issue #454 saw 3.3 dB)", rej)
	}
}

// TestIQConverterContinuousAcrossPackets confirms the converter's filter state
// carries across packet boundaries: streaming a tone in many small packets
// must match converting it in one shot.
func TestIQConverterContinuousAcrossPackets(t *testing.T) {
	buf := realToneBuf(1<<16, 700_000, 5_000_000)

	oneShot := newIQConverter().processRaw(buf)

	split := newIQConverter()
	var chunked []complex64
	const step = 1024 // bytes per packet (512 real samples, multiple of 4)
	for off := 0; off < len(buf); off += step {
		end := off + step
		if end > len(buf) {
			end = len(buf)
		}
		chunked = append(chunked, split.processRaw(buf[off:end])...)
	}

	if len(chunked) != len(oneShot) {
		t.Fatalf("chunked len = %d, one-shot len = %d", len(chunked), len(oneShot))
	}
	for i := range oneShot {
		if d := cmplx.Abs(complex128(oneShot[i] - chunked[i])); d > 1e-6 {
			t.Fatalf("sample %d differs by %g: one-shot=%v chunked=%v", i, d, oneShot[i], chunked[i])
		}
	}
}

func TestStreamIQFlipsReceiverAndStops(t *testing.T) {
	dev, mt := withDevice(t)
	mt.Script = []usb.CtrlExchange{
		{BRequest: reqReceiverMode, WValue: receiverModeOn},
		{BRequest: reqReceiverMode, WValue: receiverModeOff},
	}
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := dev.StreamIQ(ctx)
	if err != nil {
		t.Fatalf("StreamIQ: %v", err)
	}
	cancel()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, ok := <-ch; !ok {
			break
		}
	}
	if mt.Err != nil {
		t.Fatalf("transport: %v", mt.Err)
	}
}

// TestStreamIQReopenAfterCancelWaitsForTeardown is the regression for #686.
// In scanner mode a fast retune cancels the stream ctx and immediately
// re-opens. The previous stream's teardown clears `streaming` in a detached
// goroutine, so StreamIQ must wait that teardown out rather than fail with
// "airspy: stream already active". Here we cancel and re-open without
// draining the first channel; the second call must block until cleanup
// completes and then succeed.
func TestStreamIQReopenAfterCancelWaitsForTeardown(t *testing.T) {
	dev, mt := withDevice(t)
	mt.Script = []usb.CtrlExchange{
		{BRequest: reqReceiverMode, WValue: receiverModeOn},
		{BRequest: reqReceiverMode, WValue: receiverModeOff},
		{BRequest: reqReceiverMode, WValue: receiverModeOn},
		{BRequest: reqReceiverMode, WValue: receiverModeOff},
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	if _, err := dev.StreamIQ(ctx1); err != nil {
		t.Fatalf("first StreamIQ: %v", err)
	}
	cancel1()

	// The bounded ctx makes a buggy wait loop fail loudly instead of hanging.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	ch, err := dev.StreamIQ(ctx2)
	if err != nil {
		t.Fatalf("reopen after cancel: %v", err)
	}
	cancel2()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, ok := <-ch; !ok {
			break
		}
	}
	if mt.Err != nil {
		t.Fatalf("transport: %v", mt.Err)
	}
}

// TestSetGainElementsWritesNamedStagesOnly pins the per-stage gain of
// #1431: named stages are written (clamped, names case-insensitive, MIXER an
// alias), unnamed ones and both AGC switches are left alone.
func TestSetGainElementsWritesNamedStagesOnly(t *testing.T) {
	dev, mt := withDevice(t)
	mt.Script = []usb.CtrlExchange{
		{In: true, BRequest: reqSetMixerGain, WIndex: 0, Reply: []byte{0}, N: 1},
		{In: true, BRequest: reqSetVGAGain, WIndex: 15, Reply: []byte{0}, N: 1},
	}
	if err := dev.SetGainElements(map[string]int{"mixer": -3, "Vga": 20}); err != nil {
		t.Fatalf("SetGainElements: %v", err)
	}
	if mt.Err != nil {
		t.Fatalf("transport: %v", mt.Err)
	}

	dev, mt = withDevice(t)
	mt.Script = []usb.CtrlExchange{
		{In: true, BRequest: reqSetLNAGain, WIndex: 15, Reply: []byte{0}, N: 1},
		{In: true, BRequest: reqSetMixerGain, WIndex: 15, Reply: []byte{0}, N: 1},
		{In: true, BRequest: reqSetVGAGain, WIndex: 5, Reply: []byte{0}, N: 1},
	}
	if err := dev.SetGainElements(map[string]int{"LNA": 15, "MIX": 15, "VGA": 5}); err != nil {
		t.Fatalf("SetGainElements: %v", err)
	}
	if mt.Err != nil {
		t.Fatalf("transport: %v", mt.Err)
	}
}

func TestSetGainElementsHydraLNAMax(t *testing.T) {
	dev, mt := withDevice(t)
	dev.hydra = true
	mt.Script = []usb.CtrlExchange{
		{In: true, BRequest: reqSetLNAGain, WIndex: hydraLNAMaxGain, Reply: []byte{0}, N: 1},
	}
	if err := dev.SetGainElements(map[string]int{"LNA": 15}); err != nil {
		t.Fatalf("SetGainElements: %v", err)
	}
	if mt.Err != nil {
		t.Fatalf("transport: %v", mt.Err)
	}
}

// An unknown stage name fails before any USB write (the empty mock script
// would record an unexpected exchange otherwise).
func TestSetGainElementsRejectsUnknownNameFirst(t *testing.T) {
	dev, mt := withDevice(t)
	if err := dev.SetGainElements(map[string]int{"VGA": 5, "AMP": 1}); err == nil {
		t.Fatal("SetGainElements with AMP: nil error, want unknown-element error")
	}
	if mt.Err != nil {
		t.Fatalf("transport: %v", mt.Err)
	}
}

// TestGainWarningOutsideDocumentedRange: the reporter's `gain: "500"`
// (LNA 15 / MIX 1 / VGA 0, never locks) warns with that split; the
// documented 1200-1350 and AGC do not.
func TestGainWarningOutsideDocumentedRange(t *testing.T) {
	dev, _ := withDevice(t)
	msg, ok := dev.GainWarning(500)
	if !ok || !strings.Contains(msg, "LNA 15 / MIX 1 / VGA 0") || !strings.Contains(msg, "1200-1350") {
		t.Errorf("GainWarning(500) = %q, %v", msg, ok)
	}
	for _, g := range []int{-1, 1200, 1320, 1350} {
		if msg, ok := dev.GainWarning(g); ok {
			t.Errorf("GainWarning(%d) = %q, want no warning", g, msg)
		}
	}
	if msg, ok := dev.GainWarning(1500); !ok || !strings.Contains(msg, "clamped to LNA 15 / MIX 15 / VGA 15") {
		t.Errorf("GainWarning(1500) = %q, %v", msg, ok)
	}
}
