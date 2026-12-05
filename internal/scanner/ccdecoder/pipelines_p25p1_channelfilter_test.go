package ccdecoder

import (
	"encoding/binary"
	"io"
	"log/slog"
	"math"
	"math/rand"
	"os"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// mmrWideCapture is one of the MMR Site 9 grabs: complex float32 I/Q at
// 2.4 MS/s, tuner centre 420.0125 MHz. The P25 Phase 1 control channel of
// site 7 (NAC 0x164) sits at +37.5 kHz; a second, 22 dB weaker control
// channel, site 8 (NAC 0x169), sits 12.5 kHz below it at +25 kHz.
const mmrWideCapture = "../../../samples/mmr/mmr-s9-1.cfile"

func loadMMRWide(t *testing.T) []complex64 {
	t.Helper()
	b, err := os.ReadFile(mmrWideCapture)
	if err != nil {
		t.Skipf("real-air capture not present: %v", err)
	}
	iq := make([]complex64, len(b)/8)
	for j := range iq {
		iq[j] = complex(math.Float32frombits(binary.LittleEndian.Uint32(b[8*j:])),
			math.Float32frombits(binary.LittleEndian.Uint32(b[8*j+4:])))
	}
	return iq
}

// mmrChannel down-converts the capture to the 48 kHz control-channel rate
// with the channel tuned offsetHz from the tuner centre, optionally adding
// white noise noiseDB relative to the channel stream's mean power.
func mmrChannel(raw []complex64, offsetHz, noiseDB float64, seed int64) []complex64 {
	x := NewDownconverterWithOffset(2_400_000, 48_000, offsetHz).Process(nil, raw)
	if math.IsInf(noiseDB, -1) {
		return x
	}
	var p float64
	for _, v := range x {
		p += float64(real(v)*real(v) + imag(v)*imag(v))
	}
	p /= float64(len(x))
	sigma := math.Sqrt(p * math.Pow(10, noiseDB/10) / 2)
	rng := rand.New(rand.NewSource(seed))
	for i, v := range x {
		x[i] = v + complex(float32(rng.NormFloat64()*sigma), float32(rng.NormFloat64()*sigma))
	}
	return x
}

// runP25P1Pipeline feeds iq through the production P25 Phase 1 pipeline in
// 4096-sample chunks.
func runP25P1Pipeline(t *testing.T, iq []complex64) *p25Phase1Pipeline {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus := events.NewBus(64)
	t.Cleanup(bus.Close)
	pp, err := newP25Phase1Pipeline(PipelineOptions{
		Bus: bus, Log: log, SystemName: "mmr", FrequencyHz: 420_050_000,
		SampleRateHz: 48_000,
		System:       trunking.System{Name: "mmr", Protocol: trunking.ProtocolP25},
	})
	if err != nil {
		t.Fatal(err)
	}
	p := pp.(*p25Phase1Pipeline)
	for i := 0; i < len(iq); i += 4096 {
		p.Process(iq[i:min(i+4096, len(iq))])
	}
	return p
}

// TestP25Phase1PipelineChannelFilterWeakSignal: the receiver fed its FM
// discriminator the whole 48 kHz stream, so it demodulated four times the
// noise bandwidth a 12.5 kHz channel needs. With white noise at -3 dB
// relative to the channel stream, this 1.09 s grab decoded 10 TSBKs; with
// the ±6.25 kHz channel filter it decodes 38 (41 clean).
func TestP25Phase1PipelineChannelFilterWeakSignal(t *testing.T) {
	raw := loadMMRWide(t)
	p := runP25P1Pipeline(t, mmrChannel(raw, 37_500, -3, 101))
	got := p.cc.Stats().TSBKDecoded
	t.Logf("TSBKs decoded with noise at -3 dB: %d", got)
	if got < 30 {
		t.Errorf("decoded %d TSBKs with noise at -3 dB, want at least 30", got)
	}
}

// TestP25Phase1PipelineChannelFilterFollowsCarrier: a fixed channel filter
// would cut the carrier off a rig with a few kHz of uncorrected tuner error,
// which the unfiltered receiver tolerated (CoarseAFC removes the offset
// after the discriminator). At 6 kHz a fixed filter decodes nothing; the
// filter must follow the carrier, and AFCOffsetHz must still report the
// whole offset (autotune and the #815 wrong-site WARN read it).
func TestP25Phase1PipelineChannelFilterFollowsCarrier(t *testing.T) {
	raw := loadMMRWide(t)
	centred := runP25P1Pipeline(t, mmrChannel(raw, 37_500, math.Inf(-1), 0)).cc.Stats().TSBKDecoded
	for _, tune := range []float64{6000, -6000} {
		p := runP25P1Pipeline(t, mmrChannel(raw, 37_500+tune, math.Inf(-1), 0))
		got := p.cc.Stats().TSBKDecoded
		// Tuning above the carrier puts it below centre in the stream.
		want := -tune
		t.Logf("tuned %+.0f Hz: %d TSBKs (centred %d), AFCOffsetHz %.0f, NCO %.0f Hz after %d steps",
			tune, got, centred, p.rx.AFCOffsetHz(), p.rx.ChannelFilterOffsetHz(), p.rx.ChannelFilterSteps())
		if got < centred-6 {
			t.Errorf("tuned %+.0f Hz: %d TSBKs, centred %d; the filter did not follow the carrier", tune, got, centred)
		}
		if off := p.rx.AFCOffsetHz(); math.Abs(off-want) > 300 {
			t.Errorf("tuned %+.0f Hz: AFCOffsetHz %.0f, want within 300 Hz of %.0f", tune, off, want)
		}
	}
}

// TestP25Phase1PipelineChannelFilterSelectsTunedSite: the capture holds
// control channels of one system on a 12.5 kHz raster, and site 7 at
// +37.5 kHz is by far the strongest. Without the filter the strongest
// carrier within the 48 kHz stream captured the discriminator, whatever the
// pipeline was tuned to: tuned to +25 kHz it decoded site 7 (NAC 0x164),
// tuned to +12.5 kHz nothing, and tuned to -12.5 kHz a few TSBKs of yet
// another site (NAC 0x167). Filtered, each tuned channel decodes its own site.
func TestP25Phase1PipelineChannelFilterSelectsTunedSite(t *testing.T) {
	raw := loadMMRWide(t)
	for _, c := range []struct {
		tuneHz float64
		nac    uint16
	}{
		{25_000, 0x169},
		{12_500, 0x16b},
		{-12_500, 0x162},
	} {
		p := runP25P1Pipeline(t, mmrChannel(raw, c.tuneHz, math.Inf(-1), 0))
		n := p.cc.Stats().TSBKDecoded
		t.Logf("tuned %+.0f Hz: NAC %03x, %d TSBKs, NCO %.0f Hz", c.tuneHz, p.cc.LastNAC(), n, p.rx.ChannelFilterOffsetHz())
		if nac := uint16(p.cc.LastNAC()); nac != c.nac {
			t.Errorf("tuned %+.0f Hz (NAC %03x): decoded NAC %03x", c.tuneHz, c.nac, nac)
		}
		if n < 30 {
			t.Errorf("tuned %+.0f Hz: %d TSBKs, want at least 30", c.tuneHz, n)
		}
	}
}

// TestP25Phase1PipelineChannelFilterIgnoresStrongNeighbour: tuned to the
// empty channel 12.5 kHz above site 7, the unfiltered receiver decoded
// site 7 (38 TSBKs on this grab), so a hunt would lock an alternate
// control-channel frequency onto the wrong site. Filtered, nothing decodes
// and the carrier follower does not move toward the neighbour.
func TestP25Phase1PipelineChannelFilterIgnoresStrongNeighbour(t *testing.T) {
	raw := loadMMRWide(t)
	p := runP25P1Pipeline(t, mmrChannel(raw, 50_000, math.Inf(-1), 0))
	if n := p.cc.Stats().TSBKDecoded; n != 0 {
		t.Errorf("tuned to an empty channel: decoded %d TSBKs of NAC %03x from the next channel", n, p.cc.LastNAC())
	}
	if steps := p.rx.ChannelFilterSteps(); steps != 0 {
		t.Errorf("carrier follower moved %d times (to %.0f Hz) on an empty channel", steps, p.rx.ChannelFilterOffsetHz())
	}
}
